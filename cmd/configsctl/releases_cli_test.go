package main_test

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"

	"goodkind.io/configsctl/internal/providerreleases"
)

const (
	providerFixtureVariable = "CONFIGSCTL_PROVIDER_RELEASE_FIXTURE"
	providerFixtureAPI      = "releases.json"
	providerFixtureThird    = "tofu.example.test/vendor/other"
	providerFixtureVersionA = "0.1767225600.31"
	providerFixtureVersionB = "0.1767312000.32"
	providerFixtureSettings = `  provider_mirror: tmp/mirror
  provider_releases:
    tofu.example.test/agoodkind/pveguest: agoodkind/terraform-provider-pveguest
    tofu.example.test/agoodkind/unused: agoodkind/unused
`
	providerFixtureThirdRequirements = `terraform {
  required_providers {
    other = {
      source  = "tofu.example.test/vendor/other"
      version = ">= 1.0.0"
    }
  }
}
`
)

func runProviderReleaseFixture() int {
	args := os.Args[1:]
	dir := os.Getenv(providerFixtureVariable)
	endpoint := "repos/" + pveguestRepo + "/releases?per_page=100"
	if slices.Equal(args, []string{"api", "--paginate", "--slurp", endpoint}) {
		if err := printProviderFixture(filepath.Join(dir, providerFixtureAPI)); err != nil {
			fmt.Fprintln(os.Stderr, err)

			return 1
		}

		return 0
	}

	const downloadArguments = 9
	if len(args) == downloadArguments && args[0] == "release" && args[1] == "download" &&
		args[3] == "--repo" && args[4] == pveguestRepo && args[5] == "--pattern" && args[7] == "--dir" {
		data, err := os.ReadFile(filepath.Join(dir, args[2], args[6]))
		if err == nil {
			err = os.WriteFile(filepath.Join(args[8], args[6]), data, 0o600)
		}

		if err != nil {
			fmt.Fprintln(os.Stderr, err)

			return 1
		}

		return 0
	}

	fmt.Fprintln(os.Stderr, "unexpected gh arguments", args)

	return 1
}

func printProviderFixture(path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}

	_, err = os.Stdout.Write(data)

	return err
}

func runProviderTofuFixture() int {
	if err := providerTofuFixture(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)

		return 1
	}

	return 0
}

func providerTofuFixture(args []string) error {
	const runtimeLock = ".terraform.lock.hcl"
	switch args[0] {
	case "plan":
		lock, err := os.ReadFile(runtimeLock)
		if err != nil {
			return err
		}

		for _, argument := range args {
			if path, ok := strings.CutPrefix(argument, "-out="); ok {
				return os.WriteFile(path, lock, 0o600)
			}
		}

		return nil
	case "apply", "show":
		lock, err := os.ReadFile(runtimeLock)
		if err != nil {
			return err
		}

		plan, err := os.ReadFile(args[len(args)-1])
		if err != nil {
			return err
		}

		if !bytes.Equal(plan, lock) {
			return errors.New("the fixture plan does not match the runtime lock")
		}

		if args[0] == "show" {
			fmt.Println(`{"format_version":"1.2","resource_changes":[]}`)

			return nil
		}

		return os.WriteFile(filepath.Join(".terraform", "applied.lock"), lock, 0o600)
	default:
		command := exec.Command(filepath.Join(filepath.Dir(os.Args[0]), "tofu-native"), args...)
		command.Stdin, command.Stdout, command.Stderr = os.Stdin, os.Stdout, os.Stderr

		return command.Run()
	}
}

type releaseCommandFixture struct {
	tree      configsTree
	directory string
	path      string
	root      string
	seed      string
}

func newReleaseCommandFixture(t *testing.T, withSeed bool) releaseCommandFixture {
	t.Helper()
	requireTofu(t)
	tree := newConfigsTree(t)
	directory := t.TempDir()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	if err := os.Symlink(binary, filepath.Join(directory, "gh")); err != nil {
		t.Fatal(err)
	}

	if err := os.Symlink(binary, filepath.Join(directory, "tofu")); err != nil {
		t.Fatal(err)
	}

	nativeTofu, err := exec.LookPath("tofu")
	if err != nil {
		t.Fatal(err)
	}

	if err := os.Symlink(nativeTofu, filepath.Join(directory, "tofu-native")); err != nil {
		t.Fatal(err)
	}

	root := filepath.Join(tree.workspaces, "alpha")
	mirror := filepath.Join(tree.root, "tmp", "mirror")
	third := filepath.Join(
		mirror,
		filepath.FromSlash(providerFixtureThird),
		"1.2.3",
		hostPlatformName(),
		"terraform-provider-other_v1.2.3",
	)
	writeFixtureFile(t, third, "unexecuted third-party provider fixture")
	writeFixtureFile(t, filepath.Join(root, "third-party.tf"), providerFixtureThirdRequirements)
	tofuCommand(
		t,
		root,
		"providers",
		"lock",
		"-fs-mirror="+mirror,
		"-platform="+hostPlatformName(),
		providerFixtureThird,
	)
	tofuCommand(t, root, "init", "-input=false", "-plugin-dir="+mirror)
	lock := filepath.Join(root, ".terraform.lock.hcl")
	seed := readReleaseFixture(t, lock)
	if withSeed {
		if err := os.Rename(lock, filepath.Join(root, ".terraform.providers.hcl")); err != nil {
			t.Fatal(err)
		}
	}

	settings := filepath.Join(tree.root, "configsctl.yml")
	writeFixtureFile(
		t,
		settings,
		strings.Replace(
			readReleaseFixture(t, settings),
			"  lock_targets:",
			providerFixtureSettings+"  lock_targets:",
			1,
		),
	)
	writeFixtureFile(
		t,
		filepath.Join(root, "module.tf"),
		`module "release" { source = "../shared" }`+"\n",
	)
	writeFixtureFile(
		t,
		filepath.Join(tree.workspaces, "shared", "provider.tofu"),
		lockRootProviders,
	)
	publishConfigsTree(t, tree)

	return releaseCommandFixture{
		tree:      tree,
		directory: directory,
		path:      directory + string(os.PathListSeparator) + os.Getenv("PATH"),
		root:      root,
		seed:      seed,
	}
}

func readReleaseFixture(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	return string(data)
}

func (fixture releaseCommandFixture) command(t *testing.T, args ...string) commandResult {
	t.Helper()

	return runConfigsctlWithEnv(
		t,
		fixture.tree,
		fixture.path,
		[]string{providerFixtureVariable + "=" + fixture.directory},
		tofuArgs("alpha", args...)...,
	)
}

func (fixture releaseCommandFixture) metadata(t *testing.T, pages string) {
	t.Helper()
	writeFixtureFile(t, filepath.Join(fixture.directory, providerFixtureAPI), pages)
}

func (fixture releaseCommandFixture) release(
	t *testing.T,
	tag string,
	time string,
	id int,
	prerelease bool,
) string {
	t.Helper()
	release := newRelease(t, tag, "unused", "unexecuted provider fixture "+tag)
	asset := release.asset(hostPlatformName())
	writeFixtureFile(t, filepath.Join(fixture.directory, tag, asset), string(release.archive))

	return providerFixtureRelease(
		tag,
		time,
		id,
		prerelease,
		asset,
		"sha256:"+digestOf(release.archive),
	)
}

func providerFixtureRelease(
	tag string,
	time string,
	id int,
	prerelease bool,
	asset string,
	digest string,
) string {
	return fmt.Sprintf(
		`{"tag_name":%q,"id":%d,"published_at":%q,"prerelease":%t,"assets":[{"name":%q,"digest":%q}]}`,
		tag,
		id,
		time,
		prerelease,
		asset,
		digest,
	)
}

func (fixture releaseCommandFixture) requireLock(t *testing.T, version string) {
	t.Helper()
	lock := readReleaseFixture(t, filepath.Join(fixture.root, ".terraform.lock.hcl"))
	versionLine := regexp.MustCompile(`version\s*=\s*"` + regexp.QuoteMeta(version) + `"`)
	if !strings.Contains(lock, "provider \""+pveguestSource+"\" {") ||
		!versionLine.MatchString(lock) {
		t.Fatalf("runtime lock did not select %s:\n%s", version, lock)
	}

	third := strings.Index(fixture.seed, "provider ")
	if third < 0 || !strings.Contains(lock, strings.TrimSpace(fixture.seed[third:])) {
		t.Fatalf("third-party lock changed from:\n%s\nto:\n%s", fixture.seed, lock)
	}

	if status := sourceGit(t, fixture.tree, "status", "--porcelain"); status != "" {
		t.Fatalf("provider command modified Git status: %s", status)
	}
}

func TestTofuProviderReleasesRestoreTheSelectionOfASavedPlan(t *testing.T) {
	fixture := newReleaseCommandFixture(t, true)
	a := fixture.release(t, "v0.1.0", "2026-01-01T00:00:00Z", 31, false)
	b := fixture.release(t, "v0.2.0-rc1", "2026-01-02T00:00:00Z", 32, true)
	fixture.metadata(t, "[["+a+"]]")
	planA := filepath.Join(fixture.directory, "a.tfplan")
	requireSuccess(t, fixture.command(t, "plan", "-input=false", "-out="+planA), "plan A")
	fixture.requireLock(t, providerFixtureVersionA)
	older := providerFixtureRelease(
		"v0.3.0",
		"2025-12-01T00:00:00Z",
		33,
		false,
		"missing.tar.gz",
		"",
	)
	fixture.metadata(
		t,
		"[[{"+`"draft":true,"published_at":"2026-02-01T00:00:00Z"},`+older+","+a+"],["+b+"]]",
	)
	planB := filepath.Join(fixture.directory, "b.tfplan")
	requireSuccess(t, fixture.command(t, "plan", "-input=false", "-out="+planB), "plan B")
	fixture.requireLock(t, providerFixtureVersionB)
	if err := os.Remove(filepath.Join(fixture.directory, providerFixtureAPI)); err != nil {
		t.Fatal(err)
	}

	requireSuccess(t, fixture.command(t, "show", planB), "show B")
	fixture.requireLock(t, providerFixtureVersionB)
	requireSuccess(t, fixture.command(t, "apply", "-input=false", planA), "apply A")
	fixture.requireLock(t, providerFixtureVersionA)
	if applied := readReleaseFixture(
		t,
		filepath.Join(fixture.root, ".terraform", "applied.lock"),
	); applied != readReleaseFixture(t, planA) {
		t.Fatalf("apply used different provider selections:\n%s", applied)
	}
}

func TestTofuProviderReleasesRequiresTheSavedPlanProviderRecord(t *testing.T) {
	fixture := newReleaseCommandFixture(t, true)
	release := fixture.release(t, "v0.1.0", "2026-01-01T00:00:00Z", 31, false)
	fixture.metadata(t, "[["+release+"]]")
	plan := filepath.Join(fixture.directory, "saved.tfplan")
	requireSuccess(t, fixture.command(t, "plan", "-input=false", "-out="+plan), "save plan")
	record := fixture.recordPath(t, plan)
	valid := readReleaseFixture(t, record)
	if err := os.Remove(record); err != nil {
		t.Fatal(err)
	}

	requireFailure(
		t,
		fixture.command(t, "apply", "-input=false", plan),
		"provider record is unavailable or invalid",
	)
	writeFixtureFile(t, record, strings.Replace(valid, "sha256:", "md5:", 1))
	requireFailure(
		t,
		fixture.command(t, "apply", "-input=false", plan),
		"provider record is invalid",
	)
	newer := fixture.release(t, "v0.2.0", "2026-01-02T00:00:00Z", 32, false)
	fixture.metadata(t, "[["+newer+"]]")
	planB := filepath.Join(fixture.directory, "b.tfplan")
	requireSuccess(t, fixture.command(t, "plan", "-input=false", "-out="+planB), "save newer plan")
	writeFixtureFile(t, record, readReleaseFixture(t, fixture.recordPath(t, planB)))
	requireFailure(
		t,
		fixture.command(t, "apply", "-input=false", plan),
		"provider record belongs to a different saved plan",
	)
	requireNoFile(t, filepath.Join(fixture.root, ".terraform", "applied.lock"))
	fixture.requireLock(t, providerFixtureVersionB)
}

func (fixture releaseCommandFixture) recordPath(t *testing.T, plan string) string {
	t.Helper()
	cache := filepath.Join(fixture.tree.home, ".cache")
	if runtime.GOOS == "darwin" {
		cache = filepath.Join(fixture.tree.home, "Library", "Caches")
	}

	digest := digestOf([]byte(readReleaseFixture(t, plan)))

	return filepath.Join(cache, "configsctl", "plan-source", digest+".providers.json")
}

func TestTofuProviderReleasesPreservesRuntimeEntriesOutsideTheSeed(t *testing.T) {
	fixture := newReleaseCommandFixture(t, false)
	writeFixtureFile(
		t,
		filepath.Join(fixture.root, ".terraform.providers.hcl"),
		"# Seed has no provider entries\n",
	)
	publishConfigsTree(t, fixture.tree)
	release := fixture.release(t, "v0.1.0", "2026-01-01T00:00:00Z", 31, false)
	fixture.metadata(t, "[["+release+"]]")
	requireSuccess(t, fixture.command(t, "init", "-input=false"), "init with an incomplete seed")
	fixture.requireLock(t, providerFixtureVersionA)
}

func TestTofuProviderReleasesKeepsReadonlyInitFromWritingTheLock(t *testing.T) {
	fixture := newReleaseCommandFixture(t, false)
	release := fixture.release(t, "v0.1.0", "2026-01-01T00:00:00Z", 31, false)
	fixture.metadata(t, "[["+release+"]]")
	args := []string{"init", "-input=false", "-lockfile=readonly"}
	lockPath := filepath.Join(fixture.root, ".terraform.lock.hcl")
	requireFailure(t, fixture.command(t, args...), "init would change the runtime provider lock")
	if got := readReleaseFixture(t, lockPath); got != fixture.seed {
		t.Fatalf("refused readonly init changed the lock:\n%s", got)
	}

	requireSuccess(t, fixture.command(t, "init", "-input=false"), "init")
	before := readReleaseFixture(t, lockPath)
	requireSuccess(t, fixture.command(t, args...), args...)
	if after := readReleaseFixture(t, lockPath); after != before {
		t.Fatalf("readonly init changed the lock:\n%s", after)
	}
}

func TestTofuProviderReleasesReconfiguresTheBackendWithAReadonlyLock(t *testing.T) {
	fixture := newReleaseCommandFixture(t, true)
	release := fixture.release(t, "v0.1.0", "2026-01-01T00:00:00Z", 31, false)
	fixture.metadata(t, "[["+release+"]]")
	requireSuccess(t, fixture.command(t, "init", "-input=false"), "init")
	lockPath := filepath.Join(fixture.root, ".terraform.lock.hcl")
	before := readReleaseFixture(t, lockPath)
	writeFixtureFile(
		t,
		filepath.Join(fixture.root, "backend.tf"),
		fmt.Sprintf(localBackend, "new.tfstate"),
	)
	publishConfigsTree(t, fixture.tree)
	args := []string{"init", "-input=false", "-lockfile=readonly", "-reconfigure"}
	requireSuccess(t, fixture.command(t, args...), args...)
	if after := readReleaseFixture(t, lockPath); after != before {
		t.Fatalf("readonly reconfiguration changed the lock:\n%s", after)
	}

	newer := fixture.release(t, "v0.2.0", "2026-01-02T00:00:00Z", 32, false)
	fixture.metadata(t, "[["+newer+"]]")
	requireFailure(t, fixture.command(t, args...), "init would change the runtime provider lock")
	if after := readReleaseFixture(t, lockPath); after != before {
		t.Fatalf("refused readonly reconfiguration changed the lock:\n%s", after)
	}
}

func TestTofuProviderReleasesReadsStateRequirements(t *testing.T) {
	fixture := newReleaseCommandFixture(t, true)
	if err := os.Remove(
		filepath.Join(fixture.tree.workspaces, "shared", "provider.tofu"),
	); err != nil {
		t.Fatal(err)
	}

	publishConfigsTree(t, fixture.tree)
	state := fmt.Sprintf(
		`{"version":4,"terraform_version":"1.12.6","serial":1,"lineage":"state-only","outputs":{},"resources":[{"mode":"managed","type":"pveguest_guest","name":"orphan","provider":%q,"instances":[{"schema_version":0,"attributes":{"id":"orphan"}}]}]}`,
		`provider["`+pveguestSource+`"]`,
	)
	writeFixtureFile(t, filepath.Join(fixture.root, "alpha.tfstate"), state)
	release := fixture.release(t, "v0.1.0", "2026-01-01T00:00:00Z", 31, false)
	fixture.metadata(t, "[["+release+"]]")
	requireSuccess(t, fixture.command(t, "init", "-input=false"), "init with a state-only provider")
	fixture.requireLock(t, providerFixtureVersionA)
}

func TestTofuProviderReleasesRespectsOverridesWithoutLoadingTheBackend(t *testing.T) {
	fixture := newReleaseCommandFixture(t, true)
	writeFixtureFile(
		t,
		filepath.Join(fixture.tree.workspaces, "shared", "provider_override.tofu"),
		`terraform {
  required_providers {
    pveguest = { source = "tofu.example.test/vendor/other" }
  }
}
`,
	)
	publishConfigsTree(t, fixture.tree)
	args := []string{"init", "-backend=false", "-input=false"}
	requireSuccess(t, fixture.command(t, args...), args...)
	lock := readReleaseFixture(t, filepath.Join(fixture.root, ".terraform.lock.hcl"))
	if strings.Contains(lock, pveguestSource) || !strings.Contains(lock, providerFixtureThird) {
		t.Fatalf("backend-disabled init ignored the override:\n%s", lock)
	}
}

func TestTofuProviderReleasesKeepsInstalledSourceFilesUnchanged(t *testing.T) {
	fixture := newReleaseCommandFixture(t, true)
	release := fixture.release(t, "v0.1.0", "2026-01-01T00:00:00Z", 31, false)
	fixture.metadata(t, "[["+release+"]]")
	t.Setenv("HOME", fixture.tree.home)
	t.Setenv("XDG_CACHE_HOME", filepath.Join(fixture.tree.home, ".cache"))
	t.Setenv("PATH", fixture.path)
	t.Setenv(providerFixtureVariable, fixture.directory)
	t.Chdir(fixture.tree.root)
	originalMirror := filepath.Join(fixture.tree.root, "tmp", "mirror")

	for attempt := range 2 {
		root := t.TempDir()
		requirements := strings.Replace(
			lockRootProviders,
			"  required_providers {",
			`  required_providers {
    other = { source = "tofu.example.test/vendor/other", version = ">= 1.0.0" }`,
			1,
		)
		writeFixtureFile(t, filepath.Join(root, "main.tf"), requirements)
		writeFixtureFile(t, filepath.Join(root, ".terraform.providers.hcl"), fixture.seed)
		run := func(ctx context.Context, args, environment []string) error {
			command := exec.CommandContext(ctx, "tofu", args...)
			command.Dir, command.Env = root, environment
			output, err := command.CombinedOutput()
			if err != nil {
				t.Logf("tofu %v: %s", args, output)
			}

			return err
		}
		args := []string{"init", "-backend=false", "-input=false"}
		if attempt == 1 {
			args = append(args, "-lockfile=readonly")
		}

		_, prepared, err := providerreleases.Prepare(
			t.Context(),
			providerreleases.Request{
				Releases:  map[string]string{pveguestSource: pveguestRepo},
				Mirror:    &originalMirror,
				Workspace: fixture.root,
				Root:      root,
				Args:      args,
				Environment: append(
					os.Environ(),
					"TF_DATA_DIR="+filepath.Join(fixture.root, ".terraform"),
				),
				SavedPlan: "",
				Installed: true,
				Run:       run,
			},
		)
		if err != nil {
			t.Fatal(err)
		}

		prepared.Release()
		if !prepared.Initialized {
			t.Fatal("installed source did not initialize providers")
		}

		requireNoFile(t, filepath.Join(originalMirror, filepath.FromSlash(pveguestSource)))
		requireNoFile(t, filepath.Join(fixture.root, ".terraform.lock.hcl"))
	}

	if got := readReleaseFixture(
		t,
		filepath.Join(fixture.root, ".terraform.providers.hcl"),
	); got != fixture.seed {
		t.Fatalf("installed seed changed:\n%s", got)
	}
}

func TestTofuProviderReleasesHonorsInitModuleOptionsAndJSON(t *testing.T) {
	fixture := newReleaseCommandFixture(t, true)
	release := fixture.release(t, "v0.1.0", "2026-01-01T00:00:00Z", 31, false)
	fixture.metadata(t, "[["+release+"]]")
	args := []string{"init", "-get=false", "-input=false"}
	requireFailure(t, fixture.command(t, args...), "run init without -get=false")
	result := fixture.command(t, "init", "-input=false", "-json")
	requireSuccess(t, result, "init -json")

	for _, line := range strings.Split(strings.TrimSpace(result.stdout), "\n") {
		if !json.Valid([]byte(line)) {
			t.Fatalf("init -json emitted non-JSON output: %q", line)
		}
	}

	requireSuccess(t, fixture.command(t, args...), args...)
}

func TestTofuProviderReleasesHonorsExplicitBackendReconfiguration(t *testing.T) {
	for _, option := range []string{"-reconfigure", "-force-copy"} {
		t.Run(option, func(t *testing.T) { checkReleaseBackendTransition(t, option) })
	}
}

func checkReleaseBackendTransition(t *testing.T, option string) {
	t.Helper()
	fixture := newReleaseCommandFixture(t, true)
	settings := filepath.Join(fixture.tree.root, "configsctl.yml")
	writeFixtureFile(
		t,
		settings,
		strings.Replace(
			readReleaseFixture(t, settings),
			"    tofu.example.test/agoodkind/unused: agoodkind/unused\n",
			"",
			1,
		),
	)
	writeFixtureFile(
		t,
		filepath.Join(fixture.root, "backend.tf"),
		fmt.Sprintf(localBackend, "new.tfstate"),
	)
	publishConfigsTree(t, fixture.tree)
	requireFailure(t, fixture.command(t, "init", "-input=false"), "Backend initialization required")
	release := fixture.release(t, "v0.1.0", "2026-01-01T00:00:00Z", 31, false)
	fixture.metadata(t, "[["+release+"]]")
	args := []string{"init", option, "-input=false"}
	result := fixture.command(t, args...)
	requireSuccess(t, result, args...)
	if !strings.Contains(result.stderr, "providers.bootstrap") {
		t.Fatal("reconfiguration did not prepare provider packages before init")
	}

	fixture.requireLock(t, providerFixtureVersionA)
}

func TestTofuProviderReleasesRefusesATrackedRuntimeLock(t *testing.T) {
	fixture := newReleaseCommandFixture(t, false)
	sourceGit(t, fixture.tree, "add", "-f", "workspaces/alpha/.terraform.lock.hcl")
	publishConfigsTree(t, fixture.tree)
	result := fixture.command(t, "init", "-input=false")
	requireFailure(t, result, "remove the tracked .terraform.lock.hcl")
	if lock := readReleaseFixture(
		t,
		filepath.Join(fixture.root, ".terraform.lock.hcl"),
	); lock != fixture.seed {
		t.Fatalf("refused init changed the tracked lock: %s", lock)
	}
}

func TestTofuProviderReleasesRejectsAnIncompleteNewRelease(t *testing.T) {
	fixture := newReleaseCommandFixture(t, false)
	a := fixture.release(t, "v0.1.0", "2026-01-01T00:00:00Z", 31, false)
	b := fixture.release(t, "v0.2.0", "2026-01-02T00:00:00Z", 32, true)
	asset := pveguestBinary + "_" + hostPlatformName() + ".tar.gz"

	cases := []struct {
		name, release, error string
	}{
		{
			"absent archive",
			providerFixtureRelease(
				"v0.2.0",
				"2026-01-02T00:00:00Z",
				32,
				true,
				"another-platform.tar.gz",
				"",
			),
			"has no archive",
		},
		{
			"absent digest",
			providerFixtureRelease("v0.2.0", "2026-01-02T00:00:00Z", 32, true, asset, ""),
			"requires a valid GitHub SHA-256 digest",
		},
		{
			"malformed digest",
			providerFixtureRelease(
				"v0.2.0",
				"2026-01-02T00:00:00Z",
				32,
				true,
				asset,
				"sha256:invalid",
			),
			"requires a valid GitHub SHA-256 digest",
		},
		{
			"wrong digest",
			providerFixtureRelease(
				"v0.2.0",
				"2026-01-02T00:00:00Z",
				32,
				true,
				asset,
				"sha256:"+zeroDigest,
			),
			"archive SHA-256 differs from pinned value",
		},
	}
	for _, test := range cases {
		t.Run(
			test.name,
			func(t *testing.T) {
				fixture.metadata(t, "[["+a+","+test.release+"]]")
				requireFailure(t, fixture.command(t, "init", "-input=false"), test.error)
				if lock := readReleaseFixture(
					t,
					filepath.Join(fixture.root, ".terraform.lock.hcl"),
				); lock != fixture.seed {
					t.Fatalf("refused init changed the previous lock: %s", lock)
				}
			},
		)
	}

	fixture.metadata(t, "[["+a+","+b+"]]")
	requireSuccess(t, fixture.command(t, "apply", "-auto-approve"), "direct apply")
	fixture.requireLock(t, providerFixtureVersionB)
}

func TestTofuProviderReleasesInstallsAVersionedZip(t *testing.T) {
	fixture := newReleaseCommandFixture(t, false)
	const tag = "v0.2.0"
	var buffer bytes.Buffer
	archive := zip.NewWriter(&buffer)
	member, err := archive.Create(pveguestBinary + "_v0.2.0")
	if err != nil {
		t.Fatal(err)
	}

	if _, err := member.Write([]byte("unexecuted provider fixture")); err != nil {
		t.Fatal(err)
	}

	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}

	asset := pveguestBinary + "_0.2.0_" + hostPlatformName() + ".zip"
	writeFixtureFile(t, filepath.Join(fixture.directory, tag, asset), buffer.String())
	metadata := providerFixtureRelease(
		tag,
		"2026-01-02T00:00:00Z",
		32,
		false,
		asset,
		"sha256:"+digestOf(buffer.Bytes()),
	)
	fixture.metadata(t, "[["+metadata+"]]")
	requireSuccess(t, fixture.command(t, "init", "-input=false"), "init zip")
	fixture.requireLock(t, providerFixtureVersionB)
}
