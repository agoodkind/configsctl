# configsctl

configsctl runs OpenTofu with declared infrastructure locks and reads or updates 1Password secrets through the official Go SDK.

## Run it from a configuration root

Run configsctl from the root of a configuration checkout or installed artifact. Set `OP_SERVICE_ACCOUNT_TOKEN` in the process environment. The selected workspace supplies its OpenTofu variables, and configsctl resolves matching keys from the root secret manifest.

```sh
go run goodkind.io/configsctl/cmd/configsctl@latest tofu <workspace> plan
```

Run `configsctl fmt` to format native configuration recursively without reading the vault. Run `configsctl lint` to check formatting and active OpenTofu source under `tofu.workspaces_dir`, including shared modules. TFLint checks unused declarations, variable types, naming conventions, and required provider declarations. configsctl uses private source copies and applies OpenTofu source precedence before invoking TFLint. Roots with resource, data, or module blocks also require nonsecret ownership metadata. The formatter still checks retained backend-only roots, and every mutation still requires ownership metadata. Explicit file arguments retain the generic template linter. `version` prints the build commit, checkout state, and binary hash.

Run `configsctl lint --base origin/main --release-owner example` to compare
Terraform hygiene findings in two committed revisions. This check compares
`origin/main` with `HEAD` and reports new findings with their source locations.
Pass a publisher with `--release-owner` to check release selection for its
providers, images, and GitHub release assets. Run `configsctl lint` separately
to check working files and validate workspace configuration.

Native `lint` also rejects `for` expressions that iterate over `sort(keys(...))`; `keys` already returns lexical order. It warns about repeated hostname, path, URL, and service identifier literals within each module. Each warning includes the category and the first source location for its duplicate group without printing the value. Undotted service identifiers participate only in explicit service fields. It skips labels, object keys, comments, and fields that require literal syntax. It also warns about file installation loops in inline provisioners and statically resolved local `script` and `scripts` files. It scans inline array members as one script and reports the source location of the loop header. These shell warnings identify candidates for review; replacing a loop requires proof that the declared files preserve its behavior. Polling loops and file readability checks do not trigger this warning. Warnings alone do not fail `lint`, and TFLint failures do not hide these custom findings.

## Configure secret references

Create `secrets.json` at the configuration root with nonsecret references:

```json
{
  "version": 1,
  "secrets": {
    "provider_api_token": {
      "reference": "op://<vaultID>/<itemID>/<fieldID>",
      "scope": {
        "host": "shared",
        "environment": "production",
        "concern": "provider"
      }
    }
  }
}
```

Use vault and item IDs rather than titles. Each key requires a distinct field reference and all three scope fields. Scope metadata classifies secrets; the service account controls access. Keep shared provider credentials in separate provider items. Configure the shell or service to supply `OP_SERVICE_ACCOUNT_TOKEN`; configsctl does not read a token file or request desktop authorization.

Secret commands use the logical manifest keys:

| Command | Behavior |
| --- | --- |
| `keys` | Lists keys in sorted order. |
| `keys --fingerprint` | Prints lengths and HMAC fingerprints. Comparisons require the same service account token. |
| `secret <key>` | Writes the resolved value into a private temporary file. |
| `set-secrets` | Reads a YAML mapping from standard input and updates existing referenced fields. New keys require manifest entries first. |
| `rename-secret <old> <new>` | Renames the manifest key and preserves its reference and scope. |
| `delete-secrets <key>...` | Deletes remote fields, then removes their manifest entries. |

Updates validate all requested keys before writing. A failure after an earlier item update reports the completed keys. Deletion removes completed keys from the manifest even if a later item update fails. Retry the remaining keys. If the manifest write fails, the error identifies the deleted fields that require manifest cleanup. SDK errors do not expose remote diagnostic bodies. Gate child services inherit the token through the process environment without including its value in command arguments.

## Select an OpenTofu workspace

A workspace is a directory with a `backend` block inside a `terraform` block in an active OpenTofu source file. configsctl applies OpenTofu's preference for `.tofu` over matching `.tf` files and `.tofu.json` over matching `.tf.json` files. The workspace selector is the complete relative path below `tofu.workspaces_dir`, such as `suburban/tack-qa`. Workspace roots can have any nesting depth. A directory without a backend is not a workspace.

configsctl checks the selected root without parsing unrelated roots. Workspace discovery skips hidden directories, provider caches, and reusable `modules` directories. Selectors must use clean relative paths without parent traversal or directory symlinks.

`configsctl.yml` at the root of the configs checkout has two required keys:

```yaml
tofu:
  workspaces_dir: opentofu
  env_key_prefix: tofu_env_
```

- `workspaces_dir` is the path of the directory with the workspaces, relative to the root of the checkout.
- `env_key_prefix` selects the vault keys that configsctl exports as plain environment variables. A vault key `<env_key_prefix><NAME>` exports as `<NAME>`.

The optional `tofu.provider_mirror` setting selects a shared filesystem mirror.
An absolute path selects that directory directly. A relative path resolves
from the settings file directory. A missing directory refuses the command.
configsctl discovers provider source addresses from directory metadata and
writes a credential-free CLI configuration in the standard user cache
directory. OpenTofu installs those sources from the mirror and uses the public
registries for other sources. The generated configuration uses private
directories and files and takes precedence over `TF_CLI_CONFIG_FILE` when this
setting is present. For every `configsctl tofu` command except an `apply` on
the explicit lock path, configsctl passes the process environment and the
vault values to OpenTofu with these changes:

- configsctl expands `TF_CLI_ARGS` and every `TF_CLI_ARGS_*` variable into
  OpenTofu arguments and removes those variables from the environment.
- When a command uses a `tofu.credentials` entry, configsctl removes the
  `TF_VAR_` entries for these items:
  - The username variable
  - The password variable
  - The rotator password key

For commands that use a `tofu.credentials` entry, configsctl then adds the
generated username and password. When the configuration does not set
`tofu.provider_mirror`, these commands keep `TF_CLI_CONFIG_FILE` and the other
native CLI configuration variables from the process. The explicit lock path
passes only the variables listed in the Declare lock endpoints section.

### Select providers from GitHub releases

Map each provider source to its GitHub repository in `tofu.provider_releases`.
Use the full `hostname/namespace/type` address and the GitHub `owner/repository`
name.

```yaml
tofu:
  provider_releases:
    tofu.home.arpa/agoodkind/pveguest: agoodkind/terraform-provider-pveguest
    registry.opentofu.org/agoodkind/opadmin: agoodkind/onepassword-admin
```

`init`, `plan`, and direct `apply` select the most recently published release
for each mapped provider that the workspace or its modules require. This
includes published prereleases. The selected release must provide a host
archive and a GitHub SHA-256 digest. configsctl uses authenticated `gh` to read
release metadata and download missing archives. It installs each verified
archive with the mirror version `0.<publication Unix seconds>.<release ID>`.
Provider version constraints must accept that version.

When the backend needs its first initialization, configsctl prepares all
mapped archives. OpenTofu then selects the providers that the configuration
and the backend state require. `init -backend=false` reads the configuration
for provider requirements. Installed source uses the user cache for new
archives and packages.

Commit a workspace's third-party provider lock entries in
`.terraform.providers.hcl`. Remove `.terraform.lock.hcl` from Git and add it to
`.gitignore`. configsctl reads the committed seed when preparing a runtime
lock. When a workspace lacks a seed, configsctl keeps third-party selections
from the existing runtime lock. When both files exist, the seed takes
precedence for entries it lists. OpenTofu initializes with those selections
before planning or applying. An explicit `init` accepts its usual backend
options. The provider installer continues to support exact pins in workspaces
that omit `tofu.provider_releases`.

A saved-plan apply restores the selected archives and runtime lock from the
local user cache. It uses the plan's exact bytes to find that record.
Regenerate the plan if its provider record is missing or invalid. Plain `show`
uses the available installation without requesting release metadata.

To run OpenTofu in a nested workspace, pass its selector as the first argument:

```sh
configsctl tofu suburban/tack-qa plan
```

To run OpenTofu in `workspaces_dir` itself, omit the workspace name:

```sh
configsctl tofu plan
```

configsctl passes the remaining arguments to OpenTofu. Existing immediate-child selectors still work. A command without a workspace selector uses the backend in `workspaces_dir`; if that backend is absent, the command fails and lists the available selectors. Nested roots with the same final directory name require their complete selectors.

configsctl exports a vault key as `TF_VAR_<key>` only when the selected workspace declares a variable with that name.

## Verify OpenTofu source

Without `tofu.installed_source`, commands that write deployment state or rotate provider credentials require a clean configuration checkout at a commit contained in `origin/main`. configsctl fetches `origin` and rejects unmerged commits, uncommitted files, and unavailable remotes before acquiring deployment locks or starting OpenTofu. Select the workspace through configsctl rather than the OpenTofu `-chdir` option. Preview plans that do not rotate credentials and other read-only commands remain available from unmerged checkouts.

When a plan writes an `-out` file, configsctl records its source commit, workspace, and committed or preview status in the local user cache, using the plan's SHA-256 digest as the key. A saved-plan apply requires those exact bytes and the same clean, merged configuration commit. Plans from dirty checkouts remain previews. Source inspection failures or configuration changes during planning refuse the saved plan. Regenerate plans that lack a source record, including older plans and plans copied to a machine without the matching cache entry.

The optional `tofu.installed_source` setting selects configuration that the attested host-artifact API installed. All fields are required:

```yaml
tofu:
  installed_source:
    root: /opt/configs/service
    workspace: node/service
    node: node
    environment: production
  workspaces_dir: workspace
  configuration_root: native
  env_key_prefix: vault_tofu_env_
```

`root` is the canonical working directory. `workspace` is the original artifact selector and does not change when a command selects a relative OpenTofu workspace. Every command that uses installed source, including `init`, queries the existing local `pvesh` host-artifact endpoint before evaluating OpenTofu configuration. The current and saved installation identities must match the settings. Incomplete settings, interrupted installations, missing saved identity, and changed installed files refuse execution.

Installed mode requires native configuration or local static lock endpoints. Static remote lock endpoints retain the Git source mode.

Installed mode verifies complete nonsecret workspace and native configuration trees, including provider locks and local modules. The installed file set must include every source file argument and any explicit `TF_CLI_CONFIG_FILE`. File-based targeting and exclusion use verified copies of `-target-file` and `-exclude-file` inputs. Unlisted inputs and symbolic links refuse execution. Module sources must resolve to relative local paths inside the verified trees. Native module sources may use `var.workspace` from the validated workspace selection. The `-chdir`, `-from-module`, and `-config` options cannot select another source.

OpenTofu executes copies of verified input trees and exact installed operational files in private directories. Installed source verification includes the nonsecret manifest, and secret resolution reads its verified copy. OpenTofu data remains outside the source copy in the validated `TF_DATA_DIR`, or in the original workspace's private `.terraform` directory. A local backend requires an absolute state path outside the source copy. Named OpenTofu workspaces also require an absolute local `workspace_dir`. Workspace creation and selection check the destination's persistent storage before execution. Remote backends retain their existing configuration.

Before execution, configsctl compares persistent module cache entries with a fresh private OpenTofu module resolution. configsctl refuses entries that redirect a local module to another directory. Module resolution does not rewrite the persistent backend, selected workspace, or state.

Plans from installed source record the selected installation identity and manifest digest in the same cache keyed by plan bytes. Planning checks the installation before and after execution. Apply checks it again under the mutation locks and refuses a plan after another installed artifact replaces its source. Existing Git plan records remain readable.

## Scope infrastructure locks

An ordinary native `apply` or `destroy` prepares a saved plan before selecting locks. configsctl preserves the confirmation prompt unless the effective arguments include `-auto-approve`. It applies that exact plan after acquiring its declared locks. Unknown ownership refuses the mutation.

Guest-local changes use the enrolled guest's existing SSH lock. A known node and numeric VMID without deployment enrollment use a guest-specific lock directory through the declared hypervisor's SSH connection. Explicit resource ownership selects the host lock for guest creation, shared host changes, and firmware. `lock_free_types` can define a root that does not need Proxmox locks.

configsctl expands `TF_CLI_ARGS` and command-specific arguments once, using OpenTofu's argument order. Explicit arguments take precedence over environment arguments.

## Validate guest references

Set `tofu.validate_guest_references: true` to check managed guests across workspaces during `configsctl lint`. Every operational workspace must export `guest_references` from its provider-free configuration. A retained backend without operational resources or modules does not need a projection.

| Field | Value |
|---|---|
| `source` | Configuration file that supplies the workspace metadata. |
| `declared` | Service keys mapped to the guests configured by this workspace. Each identity contains `node`, a positive integer `vmid`, and `hostname`. |
| `services` | Guest identities from the service mapping, indexed by service key. |
| `locks` | Service keys that require entries in `lock_targets.guest_hosts`. |
| `static_locks` | Resource or module addresses mapped to the expected guest service keys in `lock_targets.module_hosts`. Omit this field when the workspace uses only node hosts for these addresses. |
| `keyed_locks` | Module addresses mapped to instance keys and their expected guest service keys. |

Use empty collections for the fields that do not apply to a workspace. Derive declarations from the configuration that manages the guest. Derive references from the service mapping and the guest sets used by lock consumers. Lint compares service keys, node and VMID pairs, hostnames, and guest lock mappings across all operational workspaces. Each address in `module_hosts` without a guest reference must identify a node host declared by an operational workspace. A keyed lock without a guest reference must identify a host in the workspace’s `node_hosts` mapping. For generated keys, lint reports the configuration line that computes the mapping.

## Declare lock endpoints

Set `tofu.configuration_root` to the provider-free OpenTofu root that accepts a constant `workspace` variable and exports `lock_targets`. The selector matches the selected workspace below `tofu.workspaces_dir`.

```yaml
tofu:
  workspaces_dir: opentofu
  configuration_root: opentofu/render/configuration
  env_key_prefix: vault_tofu_env_
```

The native root selects only the requested feature module. Initialization, planning, and saved-plan reading receive the same selector. Evaluation uses a private module data directory and does not require state, providers, Vault values, or host access. Diagnostics use standard error and preserve OpenTofu JSON output on standard output. Missing native inputs refuse the command.

`configuration_root` and `lock_targets` cannot both appear in the settings. Native output uses the same ownership and endpoint fields as the static settings below. Native configuration workspaces preserve ordinary apply, destroy, variable arguments, refresh-only planning, diagnostic options, and recorded saved-plan applies. A scoped command accepts `-lock=true` and refuses `-lock=false`. The existing static remote-endpoint path retains its explicit argument restrictions.

Native saved-plan applies forward explicit ephemeral `-var` and `-var-file` inputs to OpenTofu. The public runner continues to reject registered secret values in command arguments.

JSON diagnostic files contain redacted output after the command ends. The runner creates each file with mode `0600` and refuses symbolic links. It replaces an existing owned regular file after successful redaction.

Native manual execution preserves the operator's canonical HOME and optional SSH agent socket. The effective user must own HOME, and group or other users cannot have write access. Only inherited `TF_VAR_` inputs declared by the selected root enter the child environment. Sensitive and ephemeral inputs use the existing redactors. Nonsecret declared inputs may contain an empty value. CI and metadata evaluation retain private HOME directories and their existing environment allowlists.

The `tofu.lock_targets.<workspace>.lock_endpoints` setting maps each lock host name to an object with connection fields. The workspace can declare these keys beside `lock_endpoints`:

- `module_hosts`
- `module_key_hosts`
- `node_hosts`
- `guest_hosts`
- `lock_free_types`

```yaml
tofu:
  lock_targets:
    <workspace>:
      node_hosts:
        site: hv_alpha
      guest_hosts:
        site/101: guest-alpha
      lock_endpoints:
        hv_alpha:
          address: hv-alpha.example
        guest-alpha:
          user: deploy
          address: guest-alpha.example
```

Each endpoint provides the SSH connection for a lock host.

Endpoint fields:

| Field | Rule |
| --- | --- |
| `user` | configsctl uses this optional field as the SSH user. configsctl defaults to `root`. |
| `address` | A remote endpoint requires a nonempty SSH address. |
| `local` | Set this field to `true` to run the existing lock script on the controller. A local endpoint cannot also set an address. |

configsctl uses `ssh` as `user@address` for a remote endpoint. An explicitly local endpoint runs the same lock script on the controller. configsctl uses these lock directories:

| Lock | Host | Directory |
|---|---|---|
| Host lock | The lock host | `/var/lib/configs` |
| Guest lock | The declared hypervisor | `/var/lib/configs/guests/<vmid>` |

The plan decision selects a guest lock for a node and VMID without deployment enrollment. The guest lock uses the host name `guest:<node>/<vmid>`.

configsctl checks these rules when it reads the settings and refuses invalid settings before it starts OpenTofu:

- A declared `lock_endpoints` map must contain at least one endpoint.
- Each lock host name must contain at least one character.
- Each lock host name must match a host value in `module_hosts`, `module_key_hosts`, `node_hosts`, or `guest_hosts` in the same workspace.
- When the workspace declares any endpoint, every host value in those four mappings must have an endpoint. configsctl checks host names in sorted order and reports the first host without an endpoint, together with the first mapping entry that uses that host.

Static settings with remote `lock_endpoints` use the existing explicit lock path for supported `apply` commands. Except for the help requests below, configsctl refuses an `apply` or `destroy` command instead of using the inventory lock path when any condition in the table applies.

Refusal reasons:

| Condition | Reason |
| --- | --- |
| The command is `destroy`. | The explicit lock path does not support `destroy`. |
| The workspace does not set `tofu.guest_modules`. | The explicit lock path requires `tofu.guest_modules`. |
| The command line does not start with `apply`. | The explicit lock path requires a command line that starts with `apply`. |
| The command line includes a saved plan. | The explicit lock path does not accept saved plans. |

configsctl logs each refusal. Each error identifies the workspace and its declared `lock_endpoints` and states the reason. A mutation without native endpoint metadata or declared lock-free resource types refuses the command.

A credential entry requires an endpoint for its `lock_host`. configsctl acquires and renews the credential workspace locks before preparing the deployment credential. After planning, the same lock set acquires any additional selected guest locks. A fresh scope covers the complete selected host and guest set through apply. The original credential lock remains active throughout preparation, planning, and apply.

In a workspace that declares `lock_endpoints`, configsctl runs OpenTofu help directly when an `apply` or `destroy` command includes `-help` or `-h`. For these requests, configsctl does not take a lock, read Ansible inventory, or run an Ansible program. The workspace does not need `tofu.guest_modules`. OpenTofu itself rejects `-help` combined with another positional argument, such as a saved plan, with exit status 1 and a message stating that the help topic does not exist.

The explicit lock path accepts only the following apply options. Each option with a value must use the `-name=value` form.

Accepted options:

| Option | Accepted form |
| --- | --- |
| `-auto-approve` | On the explicit lock path, configsctl accepts the bare option as true or accepts any of these values: `1`, `t`, `T`, `true`, `True`, `TRUE`, `0`, `f`, `F`, `false`, `False`, `FALSE`. configsctl rejects any other value with an invalid value error. A false value requires the same operator confirmation as an absent option. |
| `-no-color` | On the explicit lock path, configsctl accepts the bare option as true or accepts any of these values: `1`, `t`, `T`, `true`, `True`, `TRUE`, `0`, `f`, `F`, `false`, `False`, `FALSE`. configsctl rejects any other value with an invalid value error. The accepted value does not change command behavior. The plan command and the apply command always run with `-no-color`, even when the value is false. |
| `-input=false` | On the explicit lock path, configsctl accepts `-input` only with one of these false values: `0`, `f`, `F`, `false`, `False`, `FALSE`. configsctl rejects a bare `-input` and all other values with an error stating that the explicit lock path requires `-input=false`. |
| `-parallelism=N` | configsctl accepts a positive integer for `N` and defaults to `10`. |
| `-lock-timeout=DURATION` | configsctl accepts the value in the `-lock-timeout=DURATION` form. |

configsctl refuses every other option before OpenTofu starts, including these options:

- `-target`
- `-var`
- `-var-file`
- `-refresh=false`
- `-input=true`

The explicit lock path resolves secret references through the 1Password SDK.

The explicit lock path runs these steps:

1. OpenTofu creates a plan with `-detailed-exitcode` in a private file. configsctl records the SHA-256 digest of the plan file immediately after planning.
2. OpenTofu shows the plan as JSON.
3. configsctl selects the hosts to lock from the declared `lock_targets` and endpoints. configsctl refuses a plan with unknown lock ownership before it takes any lock.
4. When the plan has changes and the effective arguments do not enable `-auto-approve`, configsctl requires confirmation. An argument `-auto-approve=false` does not enable automatic approval. configsctl treats input as disabled when either condition applies:

   1. The arguments include `-input` with an accepted false value.
   2. The arguments do not include an `-input` option, and `TF_INPUT` has the value `false` or `0`.

   When input is disabled and confirmation is required, configsctl refuses the apply before taking any lock and before OpenTofu applies. The error states that OpenTofu requires `-auto-approve` for a noninteractive apply with pending changes. When confirmation is required and input is enabled, configsctl asks the operator to enter `yes` on standard input. configsctl cancels the apply with the error "OpenTofu apply canceled" for any other answer.
5. configsctl acquires locks on all selected hosts.
6. configsctl compares the current SHA-256 digest of the plan file with the recorded digest and refuses to apply a changed file.
7. OpenTofu applies that exact plan.
8. configsctl releases the locks.

The explicit lock path passes only the following environment variables to OpenTofu. Each row states the source or condition for inclusion.

Environment variables:

| Variable | Value and condition |
| --- | --- |
| `PATH` | configsctl copies the value from its process environment. |
| `HOME` | configsctl sets the value to a new private directory and removes the directory after the command. |
| `TMPDIR` | configsctl sets the value to a new private directory for the plan file and plan JSON. configsctl removes the directory after the command. |
| `TF_IN_AUTOMATION` | configsctl sets the value to `1`. |
| `LANG` | configsctl passes the value only when its process environment sets it. |
| `TF_CLI_CONFIG_FILE` | configsctl passes this variable only when the configuration sets `tofu.provider_mirror`. configsctl sets its value to the generated provider mirror configuration path. |
| `TF_VAR_<name>` | configsctl passes a vault value when the vault key matches a variable that the workspace declares. configsctl redacts the value. |
| `<NAME>` | configsctl passes a vault value when the vault key uses `<env_key_prefix><NAME>`. configsctl redacts the value. |

To supply workspace secrets from the process environment, set `CONFIGSCTL_TOFU_SECRET_ENVIRONMENT` to a comma-separated list of their variable names and set each listed value. For example, list `AWS_ACCESS_KEY_ID,AWS_SECRET_ACCESS_KEY,TF_VAR_vault_tofu_state_passphrase` when the runner provides those inputs. List every value that needs redaction. Each listed value must contain at least 16 bytes. Set the same list for init, plan, and apply. Configsctl redacts these values and uses the existing source, saved plan, and lock checks without reading the 1Password manifest or requiring a service account token.

When the configuration does not set `tofu.provider_mirror`, the explicit lock path does not pass `TF_CLI_CONFIG_FILE` or any native CLI configuration variable from the process environment.

The explicit lock path uses the saved workspace selection in the OpenTofu root, or `default` when the root does not store a workspace selection. The explicit lock path does not pass `TF_WORKSPACE` to OpenTofu. When the configsctl process sets `TF_WORKSPACE` to a value that differs from the selected workspace, configsctl refuses the apply before OpenTofu starts. configsctl logs the refusal and returns an error that states both values. The apply proceeds when the process does not set `TF_WORKSPACE` or sets it to the selected workspace.

The explicit apply fails when the vault stores an empty value for a key that the explicit lock path would pass. This rule covers keys that match declared workspace variable names or use the form `<env_key_prefix><NAME>`. The runner rejects empty secret values, and the error states that the environment does not set the secret. The other `configsctl tofu` commands export an empty value without an error.

The explicit lock path sets `HOME` to a private directory and passes only the environment variables in the table above. A provider that needs the real `HOME` or `SSH_AUTH_SOCK` does not work on the explicit lock path.

The automated controller tests for the explicit lock path run the real lock script and real OpenTofu but replace the ssh program with a local stand-in. The stand-in discards the ssh destination and runs the lock script on the test machine with one fixed lock directory for every lock host; the tests do not start an SSH server or open an SSH connection. These tests do not prove that the declared endpoint owns the lock or that the remote host uses the lock path and releases the lock. Acceptance with a real SSH endpoint must confirm endpoint ownership, lock path ownership, and release before adoption of the explicit lock path.

## Transfer existing OpenTofu state

Keep separate clean checkouts for the original configuration and the reviewed cutover configuration. Initialize cutover roots before inspection and keep original roots initialized for recovery. Retain every source and destination backend in the cutover checkout after removing transferred source resource declarations and adding destination declarations. Keep that checkout available throughout transfer and recovery.

Use absolute private-directory paths outside both checkouts, with existing parent directories. Each inspection requires a new directory; the transfer requires a separate directory. Do not force-push state or reset Git history to recover.

Migration commands that plan a workspace with a configured Dell credential adapter change the deployment account password. They generate one password per account, acquire an exclusive writer lease and the declared host locks, and activate that password for the command's provider checks. The password remains in memory. Supply required input values through `TF_VAR_` variables, protected vault bindings, or automatic variable files in the reviewed configuration commit.

1. From the cutover checkout root, inspect each source and destination:

   ```sh
   configsctl migrate-state inspect <selector> <inspection-directory>
   ```

   Inspection inventories contain backend identity and hashes of instance records rather than state values. Inspection retains encrypted snapshots for existing state and removes transient decrypted state.

   To diagnose an original root's native plan independently, run from the original checkout:

   ```sh
   configsctl migrate-state inspect-plan <selector> <inspection-directory>
   ```

   Plan inspection retains safe metadata reports and refuses pending managed changes or native errors. It does not require a manifest, create a journal or pause, write backend state, or rotate credentials.

2. Create a reviewed JSON manifest from those inspection inventories. The required fields are:

   | Field | Value |
   | --- | --- |
   | `version` | `1`. |
   | `commit` | Full Git commit SHA of the clean cutover configuration. |
   | `restore_commit` | Full Git commit SHA of the original configuration. |
   | `configuration_directory` | Absolute root of the retained cutover checkout, with clean HEAD equal to `commit`. |
   | `restore_configuration_directory` | Absolute root of the retained original checkout, with clean HEAD equal to `restore_commit`. |
   | `workspaces` | Inspected `selector`, `backend`, and `before` entries for every source and destination. |
   | `moves` | One entry per existing instance, including unchanged ownership, with `source`, `address`, `destination`, and `new_address`. |

   Duplicate ownership and incomplete mappings refuse preparation.

3. From the cutover checkout root, prepare encrypted before and after snapshots without writing deployment backends or pausing ordinary writes:

   ```sh
   configsctl migrate-state prepare <manifest> <private-directory>
   ```

4. Check prepared states before coordinating the transfer:

   ```sh
   configsctl migrate-state preflight <manifest> <private-directory>
   ```

   Add `--parallelism=N` with a positive integer to limit concurrent native plan operations. The option applies to every original and cutover plan in `preflight`, `transfer`, `execute`, `resume`, `verify`, and `verify-restored`. Omit it to use the OpenTofu default. Other migration commands reject the option.

   Preflight plans before snapshots against the original commit and after snapshots against the cutover commit in private local backends. Original plans use the original configuration's protected variables. Both configurations use the reviewed cutover provider mirror. Preflight compares complete managed changes after applying the reviewed address mapping. Existing pending actions may remain, but added, removed, or changed actions refuse the transfer. Unmapped creates and native validation errors also refuse the transfer. Output updates and data-source caches do not define managed changes.

   Preflight checks independent workspaces after a failure and retains private metadata reports with resource addresses, actions, changed attribute paths, and complete change hashes. Failed comparisons identify added, removed, or changed entries and their old and new hashes. Native error reports contain fixed diagnostic categories and configuration locations, with recognized HTTP statuses, numeric API error codes, or transport categories when available. Reports exclude values and diagnostic details. Preflight does not write deployment backends or create the durable pause.

5. Execute and verify the prepared transfer in one process:

   ```sh
   configsctl migrate-state transfer <manifest> <private-directory>
   ```

   `transfer` retains one executor, exclusive controller writer lease, and generated credential set across execution and verification. It compares the original and prepared plans before writing backend states, then checks every final backend and its plan before releasing the pause. Active writers prevent execution. The durable pause blocks new infrastructure mutations, service deployments, and credential refreshes until verification succeeds.

   After an interruption, retain the manifest and private directory. Run `transfer` again to resume execution and verification together, or use `resume` for execution followed by separate verification. Each command generates and activates a fresh deployment password for configured adapters.

6. After separate `execute` or `resume` stages, verify every final backend and compare its native plan to the recorded original plan before releasing the pause:

   ```sh
   configsctl migrate-state verify <manifest> <private-directory>
   ```

7. To reverse an unverified transfer instead, run recovery from the original clean checkout at `restore_commit`:

   ```sh
   configsctl migrate-state restore <manifest> <private-directory>
   configsctl migrate-state verify-restored <manifest> <private-directory>
   ```

   `restore` restores original ownership and retains the pause. `verify-restored` checks all retained backend states, including empty new destinations, and compares native plans from the original roots to the original baseline before releasing the pause. If forward preflight never succeeded, restoration verification derives the original baseline from the immutable before snapshots. Unexpected state or a changed original plan refuses verification.

## Rotate a Dell provider credential

A workspace can use an existing iDRAC rotator account to set a fresh password
for a separate deployment account. Store only the rotator password in the
Configs vault. The rotator needs Login and Configure Users. Configure Users
allows changes to every iDRAC account; iDRAC does not restrict it to the selected
deployment account.

```yaml
tofu:
  credentials:
    opentofu/firmware:
      lock_host: poweredge
      username_variable: poweredge_idrac_user
      password_variable: poweredge_idrac_password
      dell:
        endpoint: https://[<iDRAC IPv6 address>]
        ca_file: certificates/idrac.pem
        server_name: idrac.example.net
        rotator_user: tofu-rotator
        rotator_password_key: vault_idrac_rotator_password
        account_id: "3"
        username: tofu-firmware
        read_paths:
          - /redfish/v1/Systems/System.Embedded.1
```

Declare both selected OpenTofu variables with `sensitive = true` and
`ephemeral = true`. configsctl rejects other declarations. Each entry in
`read_paths` must accept authenticated GET requests needed by the provider.
The adapter verifies those reads with the rotator before changing the account,
then verifies them with the generated deployment credential.

The `plan`, `refresh`, `import`, `apply`, and `destroy` commands acquire
the selected host lock before rotating the deployment password. An apply also
uses the existing resource-based host selection. The lock remains active until
OpenTofu exits. The rotator password stays inside configsctl. Only the deployment
credential enters the OpenTofu child environment. configsctl redacts that
password from terminal output and run logs and refuses `TF_LOG_PATH`, which
would bypass its output redaction.

A native saved-plan apply generates a fresh password. The ephemeral username and
password do not persist in the saved plan or state. A failed password request or
failed login stops execution before OpenTofu starts. A later command can recover
with another rotation through the rotator account. The generated password stays
valid on iDRAC until the next rotation; command completion does not revoke it.
The `fmt`, `validate`, and `show` commands do not rotate credentials.

The live integration test requires an approved Configs checkout with the
`opentofu/firmware` credential entry and the existing PowerEdge lock target.
It changes that deployment account password and applies only a private local
`terraform_data` resource. It also reads the real NIC through the pinned REST
provider. Run it only during an available host lock window:

```sh
CONFIGSCTL_DELL_INTEGRATION_ROOT=/path/to/configs go test ./cmd/configsctl -run '^TestDellCredentialSavedPlanLifecycle$' -count=1 -v
```

## Install pinned OpenTofu providers

Install and authenticate `gh` before downloading an archive that is absent from the cache. The command does not resolve secrets.

Run the command with either zero arguments or all three paths:

```text
configsctl providers install [<pin_file> <mirror_dir> <archive_dir>]
```

Without arguments, the command uses these paths relative to the root of a configs checkout:

| Argument | Default path |
|---|---|
| `<pin_file>` | `opentofu/guest/providers.pin` |
| `<mirror_dir>` | `opentofu/terraform.d/plugins` |
| `<archive_dir>` | `.make/releases` |

Each pin file row contains six required fields separated by whitespace. An optional archive asset name precedes the final digest:

| Order | Field |
|---|---|
| 1 | Provider source address |
| 2 | GitHub repository |
| 3 | Release tag |
| 4 | Version |
| 5 | Platform |
| 6, optional | Archive asset name ending in `.tar.gz` or `.zip`, without directory components |
| Last | SHA-256 digest of the release archive |

Without an explicit asset name, configsctl downloads `terraform-provider-<name>_<platform>.tar.gz`.

The command ignores blank lines and lines that start with `#`. It validates every row before installing anything and fails if any row is invalid. Each provider source needs a row for the host platform. The command installs only rows for the host platform: `darwin` or `linux`, with `arm64` or `amd64`.

When the archive cache lacks an archive, the command downloads it into a private temporary directory:

```text
gh release download <tag> --repo <repository> --pattern <asset>
```

The command compares the archive's SHA-256 digest with the pin before moving the archive into the cache. It also checks the digest of each cached archive on every run.

configsctl installs providers in pin file order. TAR archives must contain `terraform-provider-<name>`; ZIP archives must contain `terraform-provider-<name>_v<version>`. Either member name may start with `./`. configsctl rejects duplicate matching members, symbolic links, and binaries larger than 1 GiB. It checks the complete TAR archive's gzip checksum or the selected ZIP member's CRC before publishing the binary with mode `0755`. If a read fails, configsctl does not publish that binary. Providers installed earlier in the run remain installed.

The command publishes the binary with a hard link at:

```text
<mirror_dir>/<source address>/<version>/<platform>/terraform-provider-<name>_v<version>
```

The hard link fails if the path exists. If the existing binary is identical, the command does not change it and reports `reused`. If the binary differs, the command fails without replacing it. Give the release a new version in the pin file, or delete the file if it is damaged.

The command also fails if the package directory contains any other entry. OpenTofu includes every entry in a package directory in its lockfile checksum.

The command stores temporary files outside the mirror and published archive paths. It uses `.<mirror directory name>.staging` beside the mirror directory and `.staging` inside the archive directory. Each run creates a separate `run.<pid>.*` subdirectory in each staging directory and removes it on exit, including after `SIGINT` or `SIGTERM`. A run removes leftover `run.<pid>.*` directories from exited processes and keeps those from running processes. Two processes can install at the same time.

## Run OpenTofu in CI

Run `configsctl ci tofu` from the configuration checkout root. The OpenTofu root must be inside that checkout. The command finds `tofu` in `PATH` and uses the explicit CI secret configuration.

```sh
configsctl ci tofu --config <file> --root <root> --workspace <workspace> -- plan -input=false -no-color -detailed-exitcode -parallelism=<n> -out=<private-plan>
```

Set `TF_IN_AUTOMATION=1` and use private directories for `HOME` and `TMPDIR`. `plan` accepts `-input`, `-no-color`, `-detailed-exitcode`, `-parallelism`, `-out`, `-var`, `-var-file`, `-target`, `-replace`, `-destroy`, `-refresh`, `-lock`, and `-lock-timeout` and requires `-input=false`, `-no-color`, `-detailed-exitcode`, a positive `-parallelism`, and an `-out` path for a new file in a private directory below `TMPDIR`; `apply` accepts only `-input`, `-parallelism`, `-no-color`, and `-lock-timeout` and requires `-input=false` and a positive `-parallelism`. The command accepts `init`, `workspace select`, `plan`, `show`, `validate`, and `fmt -check`. It refuses `apply` because the CI command does not acquire host locks. Select the declared workspace before running `plan` or `show` without a saved plan. Use `-name=value` for flags with values. The command returns the OpenTofu exit status.

The configuration is a JSON object with these keys:

| Key | Value |
| --- | --- |
| `version` | `1`. |
| `required_environment` | Array of required environment variable names. |
| `secret_environment` | Array of environment variable names. `Run` redacts their values from console output and the private run log. Each value must contain at least 16 bytes. |
| `secret_files` | Object mapping environment variable names to absolute paths of private files. Each variable must contain its mapped path. |
| `output_mode` | `redacted_progress` or `private_json`. |
| `json_path` | Path to a new file in a private directory below `TMPDIR`. The configuration requires this key for `private_json` and forbids it for `redacted_progress`. |

The command rejects configurations with unknown or duplicate keys, missing required keys, null values, or trailing data. Keep secret values out of command arguments. `private_json` accepts only `show -json` with one saved plan and writes unredacted JSON to `json_path` with mode `0600`.

Go callers can use `goodkind.io/configsctl/tofurun` and call `Run(ctx, request, scope)` with a `tofurun.Request`. `Run` returns a `tofurun.Result` and an error. A saved-plan `apply` requires a `*hostlock.Scope` from `(*hostlock.Set).Scope`; the scope must cover every host in `Request.RequiredHosts`. `Scope.Check` verifies the scope and its required hosts.

## Verify retired OpenTofu addresses

Run the verifier from a trusted configuration checkout that contains both Git commits. Supply their full commit IDs.

```sh
configsctl ci retirement --base <sha> --head <sha>
```

When a proposed commit removes a `removed.from` address, the verifier checks the default and named workspaces for each base backend that used that address. It includes indexed instances and resources inside removed modules. The check fails if OpenTofu cannot list the workspaces, read or decrypt a state, or prove that every retired address is absent.

The verifier initializes a private directory with the backend and encryption configuration from the base commit. It supports local and S3 backends. For R2, supply bucket-scoped, read-only credentials in `AWS_ACCESS_KEY_ID` and `AWS_SECRET_ACCESS_KEY`. Temporary credentials also require `AWS_SESSION_TOKEN`. Supply the state passphrase in `TF_VAR_vault_tofu_state_passphrase`. A change that retains all retirement instructions on the same backends does not require state credentials.

## Prerequisites

- Go at the version in `go.mod`.
- A `python3` that can import `jinja2` in isolated mode for explicit template lint requests. On macOS,
  `/opt/homebrew/bin/python3` or `/usr/local/bin/python3` can provide it when
  the shell's `python3` cannot.
- OpenTofu for native validation and infrastructure commands.
- TFLint v0.66.0 in `PATH` for native `lint`. CI installs the pinned release and verifies its archive SHA-256 digest.
- Git and access to `origin` for OpenTofu commands that write deployment state from Git source.
- The existing local `pvesh` host-artifact API for OpenTofu commands that use installed source.
- `OP_SERVICE_ACCOUNT_TOKEN` for commands that resolve or update 1Password secrets.

## Develop

Lint, build, test, and release come from the shared go-makefile pipeline, so use the make targets rather than calling the Go tools directly.

1. Run `make build` to run the build and its required checks.
2. Run `make test` to run the tests.
3. Run `make help` to list every other target.
