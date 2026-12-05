// Review fixtures pair examples CI should reject with similar examples it
// should accept. A temporary Git repository checks that an unchanged finding
// produces no diagnostic even when its line moves, while a new file can fail.

package sourcelint

import (
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
)

const (
	hygieneMainFile = "infra/main.tf"
	hygieneOwner    = "example"
	hygieneHeader   = "# Infrastructure uses these inputs to configure its guest.\n"
)

func TestHygieneRecognizesGenericSourcePatterns(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		file string
		text string
		want []string
	}{
		{
			name: "map override",
			text: `locals {
  original = { instance_id = 42 }
  guest = merge(local.original, { instance_id = 99 })
}`,
			want: []string{hygieneMerge},
		},
		{
			name: "separate named fields and disjoint maps",
			text: `locals {
  shared = { access_key = var.key }
  first = merge(local.shared, { client = var.client })
  second = merge(local.shared, { issuer = var.issuer })
  guest = { instance_id = module.machine.id }
}`,
		},
		{
			name: "inline YAML",
			text: `locals {
  manifest = <<-YAML
    apiVersion: apps/v1
    kind: Deployment
    metadata:
      name: example
  YAML
}`,
			want: []string{hygienePayload},
		},
		{
			name: "literal manifest encoded in Terraform",
			text: `locals {
  manifest = yamlencode({apiVersion = "v1", kind = "Namespace", metadata = {name = "example"}})
}`,
			want: []string{hygienePayload},
		},
		{
			name: "inline JSON",
			text: `locals {
  manifest = <<-JSON
    {
      "name": "example",
      "endpoint": "value"
    }
  JSON
}`,
			want: []string{hygienePayload},
		},
		{
			name: "inline server configuration",
			text: `locals {
  config = <<-CONF
    server {
      listen 80;
    }
  CONF
}`,
			want: []string{hygienePayload},
		},
		{
			name: "inline shell",
			text: `locals {
  entry = {script = "exec /opt/deploy ${var.workspace}"}
}`,
			want: []string{hygienePayload},
		},
		{
			name: "external template and generated credentials",
			text: `locals {
  external = templatefile("${path.module}/files/app.yaml.tftpl", { port = var.port })
  generated_manifest = yamlencode({apiVersion = "v1", kind = "Secret", stringData = var.secrets})
  quote = jsonencode(var.string)
  note = "The deployment reads this string."
}`,
		},
		{
			name: "missing header",
			text: `locals { value = 1 }`,
			file: "infra/missing.tf",
			want: []string{hygieneComment},
		},
		{
			name: "wording",
			text: "# Start the service.\nlocals { value = 1 }",
			file: "infra/wording.tf",
			want: []string{hygieneWording},
		},
		{
			name: "plain JSON does not support comments",
			text: `{"name":"example"}`,
			file: "infra/settings.json",
		},
		{
			name: "published image tag",
			text: `locals { image = "ghcr.io/example/tool:latest" }`,
		},
		{
			name: "current official release URL",
			text: `locals { binary = "https://github.com/example/tool/releases/latest/download/linux-amd64" }`,
		},
		{
			name: "fixed image tag",
			text: `locals { image = "ghcr.io/example/tool:1.2.3" }`,
			want: []string{hygieneRelease},
		},
		{
			name: "fixed GitHub release",
			text: `locals { binary = "https://github.com/example/tool/releases/download/v1.2.3/linux-amd64" }`,
			want: []string{hygieneRelease},
		},
		{
			name: "fixed annotated version",
			text: `terraform {
  required_providers {
    tool = { source = "registry.opentofu.org/example/tool", version = "= 1.2.3" }
  }
}`,
			want: []string{hygieneRelease},
		},
		{
			name: "third party image and release",
			file: "infra/deployment.yaml.tftpl",
			text: "# Kubernetes starts a database.\nimage: ghcr.io/upstream/database:1.2.3",
		},
		{
			name: "fixed owner image in YAML",
			file: "infra/deployment.yaml.tftpl",
			text: "# Kubernetes starts a database.\nimage: ghcr.io/example/database:1.2.3",
			want: []string{hygieneRelease},
		},
		{
			name: "literal repeats are advisory",
			text: `locals {
  first = "/var/lib/example"
  second = "/var/lib/example"
}`,
			want: []string{hygieneLiteral},
		},
	}
	for _, tc := range tests {
		t.Run(
			tc.name,
			func(t *testing.T) {
				file, source := tc.file, tc.text
				if file == "" {
					file, source = hygieneMainFile, hygieneHeader+source
				}

				findings, err := compareHygiene(
					nil,
					map[string][]byte{file: []byte(source)},
					nil,
					hygieneOwner,
				)
				if err != nil {
					t.Fatal(err)
				}

				var rules []string

				for _, finding := range findings {
					if finding.Blocking == (finding.Rule == hygieneLiteral) {
						t.Fatalf("incorrect severity for %s", finding.Rule)
					}

					rules = append(rules, finding.Rule)
				}

				if !slices.Equal(rules, tc.want) {
					t.Fatalf("got %v, want %v", rules, tc.want)
				}
			},
		)
	}
}

func TestHygieneReportsAnOverrideOfALocalModuleOutput(t *testing.T) {
	t.Parallel()
	files := map[string][]byte{
		"infrastructure/main.tf": []byte(
			hygieneHeader + `module "configuration" { source = "./configuration" }
locals {
  network = merge(module.configuration.network, { vmid = module.vm.vmid })
}`,
		),
		"infrastructure/configuration/main.tf": []byte(
			hygieneHeader + `module "inventory" { source = "./inventory" }
locals {
  guest = module.inventory.guests.example
}
output "network" { value = merge(local.guest, { parent = "example" }) }
`,
		),
		"infrastructure/configuration/inventory/main.tf": []byte(
			hygieneHeader + `output "guests" {
  value = { example = { vmid = 126, kind = "qemu" } }
}`,
		),
	}
	findings, err := scanHygiene(files, hygieneOwner)
	if err != nil {
		t.Fatal(err)
	}

	if len(findings) != 1 || findings[0].Rule != hygieneMerge ||
		findings[0].Location.Filename != "infrastructure/main.tf" {
		t.Fatalf("unexpected findings: %v", findings)
	}

	renamed := maps.Clone(files)
	renamed["infrastructure/renamed.tf"] = append(
		[]byte("\n"),
		renamed["infrastructure/main.tf"]...,
	)
	delete(renamed, "infrastructure/main.tf")
	findings, err = compareHygiene(
		files,
		renamed,
		map[string]string{"infrastructure/main.tf": "infrastructure/renamed.tf"},
		hygieneOwner,
	)
	if err != nil || len(findings) != 0 {
		t.Fatalf("moving existing findings should pass: %v, %v", findings, err)
	}
}

func TestHygieneComparesCommittedSnapshots(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	git := func(args ...string) {
		t.Helper()
		command := exec.CommandContext(t.Context(), "git", args...)
		command.Env = append(
			os.Environ(),
			"GIT_AUTHOR_NAME=Example",
			"GIT_AUTHOR_EMAIL=example@example.invalid",
			"GIT_COMMITTER_NAME=Example",
			"GIT_COMMITTER_EMAIL=example@example.invalid",
		)
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s: %s", args, output, err)
		}
	}
	write := func(name, value string) {
		t.Helper()
		if err := os.WriteFile(name, []byte(value), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "--quiet")
	if err := os.MkdirAll(filepath.Dir(hygieneMainFile), 0o700); err != nil {
		t.Fatal(err)
	}

	write(hygieneMainFile, "locals { value = 1 }\n")
	git("add", ".")
	git("-c", "commit.gpgsign=false", "commit", "--quiet", "-m", "Declare initial setting")
	git("-c", "tag.gpgsign=false", "tag", "review-base")
	write(hygieneMainFile, "\nlocals { value = 2 }\n")
	git("add", ".")
	git("-c", "commit.gpgsign=false", "commit", "--quiet", "-m", "Update existing setting")
	write("infra/ignored.tf", "locals { ignored = 1 }\n")
	if findings, err := Hygiene(t.Context(), "infra", "review-base", hygieneOwner); err != nil ||
		len(findings) != 0 {
		t.Fatalf("existing finding should pass: %v, %v", findings, err)
	}

	git("add", "infra/ignored.tf")
	git("-c", "commit.gpgsign=false", "commit", "--quiet", "-m", "Add another setting")
	findings, err := Hygiene(t.Context(), "infra", "review-base", hygieneOwner)
	if err != nil || len(findings) != 1 || findings[0].Rule != hygieneComment ||
		findings[0].Location.Filename != "infra/ignored.tf" {
		t.Fatalf("only new findings should fail: %v, %v", findings, err)
	}

	if _, err := Hygiene(t.Context(), "infra", "missing-base", hygieneOwner); err == nil {
		t.Fatal("missing base revision should produce an error")
	}
}
