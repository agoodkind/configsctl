package gate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"goodkind.io/configsctl/hostlock"
	"goodkind.io/configsctl/internal/clock"
	"goodkind.io/configsctl/internal/redact"
	"goodkind.io/configsctl/internal/runid"
)

// requestCommand is the only SSH command a requester may send.
const requestCommand = "request"

// ControllerEnvVar defines the environment key for the controller name.
// configsctl writes the controller name into each host-lock record.
const ControllerEnvVar = "CONFIGS_CONTROLLER"

var requesterPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)

// Server answers one request on a controller.
type Server struct {
	Repo       Repo
	Runs       Runs
	Requester  string
	Controller string
	// Self is the path of the configsctl binary that runs gate-finish.
	Self                string
	Out                 io.Writer
	ServiceAccountToken string
	LoadSecretPatterns  func(string, string) ([]redact.Pattern, error)
	ResolveLockTarget   func(context.Context, string, string, string) (hostlock.Host, error)
}

type outcome struct {
	stored Request
	run    string
	err    error
}

// Serve reads the request on in and writes the answer to s.Out.
// Serve can return a journal error after starting a unit and writing its answer.
func (s Server) Serve(ctx context.Context, sshCommand string, in io.Reader) error {
	requests, err := s.Runs.openJournal()
	if err != nil {
		return err
	}

	result := s.handle(ctx, sshCommand, in)
	if err := requests.record(s.journalEntry(result)); err != nil {
		slog.Error(
			"gate.request.journal_failed",
			"requester",
			s.Requester,
			"run",
			result.run,
			"err",
			err,
		)

		return fmt.Errorf("journal the request: %w", errors.Join(result.err, err))
	}

	return result.err
}

func refused(err error) outcome {
	var unread Request
	return outcome{stored: unread, run: "", err: err}
}

func (s Server) handle(ctx context.Context, sshCommand string, in io.Reader) outcome {
	if !requesterPattern.MatchString(s.Requester) {
		return refused(fmt.Errorf("requester %q is not a requester name", s.Requester))
	}

	if strings.TrimSpace(sshCommand) != requestCommand {
		return refused(
			fmt.Errorf("this key runs only %q with a JSON request on stdin", requestCommand),
		)
	}

	req, err := DecodeRequest(in)
	if err != nil {
		return refused(err)
	}

	secrets, err := s.secretPatterns()
	if err != nil {
		return s.withheld(req, err)
	}

	stored, err := maskedRequest(req, secrets)
	if err != nil {
		return refused(err)
	}

	if err := req.Validate(); err != nil {
		return outcome{stored: stored, run: "", err: err}
	}

	slog.Info(
		"gate.request.accepted",
		"requester",
		s.Requester,
		"kind",
		string(req.Kind),
		"session",
		req.Session,
	)

	return s.answer(ctx, req, stored, secrets)
}

func (s Server) dispatch(ctx context.Context, req, stored Request) (string, error) {
	switch req.Kind {
	case KindDeploy, KindTofu:
		return s.start(ctx, req, stored)
	case KindStatus:
		return req.Run, s.status(ctx, req.Run)
	case KindLogs:
		return req.Run, s.logs(ctx, req.Run, req.Follow)
	case KindUnlock:
		return req.Run, s.unlock(ctx, req)
	case KindRuns:
		return "", s.list()
	default:
		return "", fmt.Errorf("unknown request kind %q", req.Kind)
	}
}

func (s Server) start(ctx context.Context, req, stored Request) (string, error) {
	if err := s.Repo.Fetch(ctx); err != nil {
		return "", err
	}

	if err := s.Repo.RequireOnMain(ctx, req.Commit); err != nil {
		return "", err
	}

	run, err := runid.New()
	if err != nil {
		slog.Error("gate.run.id_failed", "err", err)
		return "", fmt.Errorf("create run id: %w", err)
	}

	if err := s.Runs.Create(run); err != nil {
		return run, err
	}

	rec := Record{
		Run:           run,
		Controller:    s.Controller,
		Requester:     s.Requester,
		Request:       stored,
		Started:       clock.Stamp(),
		Ended:         "",
		ExitStatus:    nil,
		ServiceResult: "",
		Error:         "",
	}
	if err := s.Runs.Write(rec); err != nil {
		return run, err
	}

	return run, s.launch(ctx, rec, req)
}

func (s Server) launch(ctx context.Context, rec Record, req Request) error {
	worktree := s.Runs.worktree(rec.Run)
	if err := s.Repo.AddWorktree(ctx, worktree, req.Commit); err != nil {
		return s.fail(rec, err)
	}

	if req.Kind == KindDeploy {
		playbook := filepath.Join(worktree, "ansible", "playbooks", req.Playbook+".yml")
		if _, err := os.Stat(playbook); err != nil {
			return s.fail(
				rec,
				fmt.Errorf("playbook %s does not exist at commit %s", req.Playbook, req.Commit),
			)
		}
	}

	if err := s.startUnit(ctx, rec.Run, worktree, runCommand(worktree, req)); err != nil {
		return s.fail(rec, err)
	}

	return writeJSON(s.Out, startAnswer{Run: rec.Run, Controller: s.Controller})
}

type startAnswer struct {
	Run        string `json:"run"`
	Controller string `json:"controller"`
}

type statusAnswer struct {
	Record Record `json:"record"`
	State  string `json:"state"`
}

type unlockAnswer struct {
	Unlocked string `json:"unlocked"`
	Run      string `json:"run"`
}

func runCommand(worktree string, req Request) []string {
	wrapper := filepath.Join(worktree, "configsctl")
	if req.Kind == KindDeploy {
		args := []string{wrapper, "deploy", req.Playbook}
		if req.Limit != "" {
			args = append(args, "--limit", req.Limit)
		}

		if len(req.ExtraVars) > 0 {
			args = append(args, "--extra-var", string(req.ExtraVars))
		}

		return args
	}

	args := []string{wrapper, "tofu", req.Workspace, string(req.Action), "-input=false"}
	if req.Action == TofuApply {
		args = append(args, "-auto-approve")
	}

	for _, target := range req.Targets {
		args = append(args, "-target="+target)
	}

	return args
}

func (s Server) startUnit(ctx context.Context, run, worktree string, command []string) error {
	args := []string{
		"--unit=" + unitPrefix + run,
		"--collect",
		"--service-type=exec",
		"--working-directory=" + worktree,
		"--setenv=HOME=/root",
		"--setenv=OP_SERVICE_ACCOUNT_TOKEN",
		"--setenv=TMPDIR=" + s.Runs.tempDir(run),
		"--setenv=" + runid.EnvVar + "=" + run,
		"--setenv=" + ControllerEnvVar + "=" + s.Controller,
		"--property=ExecStopPost=" + s.Self + " " + finishCommand + " " + run,
		"--",
	}
	safe, err := checkedArgs(append(args, command...))
	if err != nil {
		return err
	}

	cmd := exec.CommandContext(ctx, "systemd-run", safe...)
	cmd.Env = append(os.Environ(), "OP_SERVICE_ACCOUNT_TOKEN="+s.ServiceAccountToken)
	output, err := cmd.CombinedOutput()
	output = []byte(
		strings.ReplaceAll(
			string(output),
			s.ServiceAccountToken,
			"[REDACTED:OP_SERVICE_ACCOUNT_TOKEN]",
		),
	)
	if err != nil {
		slog.Error(
			"gate.run.start_failed",
			"run",
			run,
			"output",
			strings.TrimSpace(string(output)),
			"err",
			err,
		)

		return fmt.Errorf("start run unit %s: %w: %s", run, err, strings.TrimSpace(string(output)))
	}

	slog.Info("gate.run.started", "run", run, "requester", s.Requester)

	return nil
}

func (s Server) fail(rec Record, cause error) error {
	rec.Ended = clock.Stamp()
	rec.Error = cause.Error()
	if err := s.Runs.Write(rec); err != nil {
		slog.Error("gate.run.failure_record_failed", "run", rec.Run, "err", err)
		return errors.Join(cause, err)
	}

	return cause
}

func (s Server) status(ctx context.Context, run string) error {
	rec, err := s.Runs.Read(run)
	if err != nil {
		return err
	}

	state := "finished"
	if rec.Ended == "" {
		state = unitState(ctx, run)
	}

	return writeJSON(s.Out, statusAnswer{Record: rec, State: state})
}

func unitState(ctx context.Context, run string) string {
	safe, err := checkedArgs([]string{
		"show",
		unitPrefix + run,
		"--property=ActiveState",
		"--value",
	})
	if err != nil {
		return "unknown"
	}

	out, err := exec.CommandContext(ctx, "systemctl", safe...).Output()
	if err != nil {
		slog.Warn("gate.run.state_unavailable", "run", run, "err", err)
		return "unknown"
	}

	return strings.TrimSpace(string(out))
}

func (s Server) unlock(ctx context.Context, req Request) error {
	if s.ResolveLockTarget == nil {
		return errors.New("unlock requires a native lock endpoint resolver")
	}

	record, err := s.Runs.Read(req.Run)
	if err != nil {
		return err
	}

	target, err := s.ResolveLockTarget(ctx, s.Repo.Dir, record.Request.Workspace, req.Host)
	if err != nil {
		return err
	}

	if err := hostlock.Do(ctx, target, hostlock.Unlock, req.Run, s.Controller); err != nil {
		slog.Error("gate.unlock.failed", "host", req.Host, "run", req.Run, "err", err)
		return fmt.Errorf("unlock %s: %w", req.Host, err)
	}

	slog.Info(
		"gate.unlock.done",
		"host",
		req.Host,
		"run",
		req.Run,
		"requester",
		s.Requester,
		"reason",
		req.Reason,
	)

	return writeJSON(s.Out, unlockAnswer{Unlocked: req.Host, Run: req.Run})
}

type answer interface {
	startAnswer | statusAnswer | unlockAnswer | []Record
}

func (s Server) list() error {
	records, err := s.Runs.List()
	if err != nil {
		return err
	}

	return writeJSON(s.Out, records)
}

func writeJSON[T answer](w io.Writer, value T) error {
	encoder := json.NewEncoder(w)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(value); err != nil {
		slog.Error("gate.answer.write_failed", "err", err)
		return fmt.Errorf("write answer: %w", err)
	}

	return nil
}
