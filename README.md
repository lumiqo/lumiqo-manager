# Lumiqo Manager

Lumiqo Updater installs and updates Manager. Manager provisions the Ubuntu
environment and is the sole installer for the Lumiqot Linux distribution. The
package's `lumiqot` CLI manages its services. Manager calls only the versioned
lifecycle interface and dispatches every call as the `lumiqo` service account.

## Clean installation

Use Ubuntu 24.04 with systemd and an existing `lumiqo` account.
The Linux package starts Worker by default. A fresh installation creates
`~lumiqo/.config/lumiqot/worker.json` with no execution profiles. Managed Gitea
setup requires Docker and can finish after Worker starts. Check its status with
`lumiqot service status gitea`. Configure AI credentials before adding profiles.
Keep a custom `state_dir` outside the package tree and use an absolute path.

```sh
lumiqo-manager reconcile --plan
sudo lumiqo-manager install lumiqot-linux
lumiqo-manager services
```

The package is optional until selected. Subsequent `reconcile --apply` runs
repair required host dependencies and update installed packages. `--restore`
also restores previously installed recommended environment components.
`reconcile --plan` reports the installed package version, integrity,
journaled recovery, and planned actions without changing persistent state.
Reconcile apply performs distribution release discovery and live health checks.
Use `status` or `services` for live lifecycle state. Reconciliation converges a temporarily drained or stopped service to
its saved preference. Run `lumiqot profile list` in the `lumiqo`
user session to inspect the running Worker. Automatic updates and explicit
reconciliation work with the Worker disabled.

Manager provisions `gh` from the signed GitHub CLI apt repository at
`cli.github.com`. Existing installations that lack `gh api --slurp` are
upgraded during reconciliation. GitHub CLI sign-in data stays in the user's
home directory.

Manager installs Google Cloud CLI (`gcloud`) from Google's signed
`cloud-sdk` APT repository at `packages.cloud.google.com`. Every
`setup --apply` or `reconcile --apply` refreshes the package index and
installs the latest available `google-cloud-cli` package.

Manager installs Git 2.54 or newer from the Git maintainers' signed PPA
(`ppa:git-core/ppa`), because Ubuntu 24.04 ships 2.43 and Lumiqot defines hooks in
the Git configuration. The PPA's signing key is built into Manager. Unattended
upgrades do not cover the PPA, so every `setup --apply` or `reconcile --apply`
installs its latest `git`. If that update fails while the installed Git is new
enough, Manager prints a warning and continues.

Manager installs shared Node.js and Go from their upstream archives, checking
the hashes in `versions.lock.json`. It also provisions mise for project use.
The environment exposes `node`, `npm`, `npx`, `go`, and `gofmt` in
`/usr/local/bin`, preserving any existing commands at those paths. The shared
Node.js runtime's `lib/node` global module folder links to the managed
[Playwright](#playwright) release. Payloads
retain `runtime-policy.json` for older Lumiqot Linux documentation renderers.

`reconcile --plan` uses the embedded lock and checks local health without
resolving versions or changing the installed payload. Apply reuses a healthy
matching payload. To update or repair it, Manager stages the locked versions,
runs smoke checks, and then switches `current` atomically. A download or smoke
failure preserves the previous payload. A repair or first installation can
require network access even with a complete lock.

`reconcile --plan --environment-only` and `reconcile --apply --environment-only`
inspect or provision host components, including Docker, without inspecting or
updating the Lumiqot distribution. Test deployment uses this mode before installing
its local archive so a published release cannot replace the test package.

For local archive installs only, add `--ignore-active-mismatch` before
`lumiqot-linux` to replace the outgoing installation whatever its state:
modified, missing or extra files, unhealthy services, and an interrupted
package transaction do not block the installation. Manager still runs the
outgoing CLI to drain and stop services. A modified installation cannot become
the next rollback target. The incoming archive's SHA-256 and the readiness of
its services remain mandatory.

The Linux distribution renders `ENVIRONMENT.md`; Manager supplies runtime
policy metadata and installs tools, without generating user documentation.

## NATS Event Bus

Manager provisions the official `nats-server` and `nats` CLI for Ubuntu 24.04
on amd64 and arm64. Both use the exact releases and SHA-256 digests in
`versions.lock.json`. The tool update workflow verifies eligible stable releases
under the existing release-age policy. Manager installs the reviewed lock during
reconciliation.

```sh
sudo lumiqo-manager reconcile --apply --environment-only
lumiqo-manager service status nats
sudo lumiqo-manager service disable nats
sudo lumiqo-manager service enable nats
```

`sudo lumiqo-manager install nats` applies or verifies just the Event Bus.
A fresh host needs systemd, `curl`, `tar` and `unzip`. On WSL2, enable
`systemd=true` under `[boot]` in `/etc/wsl.conf`, then shut down and restart
WSL from Windows to apply that setting. Check that port 4222 is free. The
single-node service listens at `nats://127.0.0.1:4222`. Keep Windows port
proxies, LAN listeners and Gateway routes out of the setup. WSL's own localhost
forwarding can make the port reachable from the Windows host.

The system unit `lumiqo-nats.service` runs as the dedicated `lumiqo-nats`
account. It starts by default and preserves the systemd enable/disable preference
on subsequent reconciles. A temporary `systemctl stop lumiqo-nats` lasts until
the next apply or boot when enabled. Manager reports NATS in `services` alongside
distribution lifecycle state. The distribution lifecycle controls its own units
independently. Use `journalctl -u lumiqo-nats.service` to diagnose startup.

### Settings and persistent data

| Location | Purpose |
| --- | --- |
| `/opt/lumiqo/nats/current` | Active binaries, linked from `/usr/local/bin` |
| `/etc/lumiqo/nats/nats.conf` | Manager-generated listener and token authentication configuration |
| `/etc/lumiqo/nats/token.env` | Root-owned token source, mode `0600`. systemd injects the token into the NATS service |
| `/etc/lumiqo/nats/clients/<uid>.env` | Mode `0600` connection file owned by the managed `lumiqo` runtime user. The parent directory belongs to root |
| `/etc/lumiqo/nats/limits.conf` | Server-wide JetStream limits, initially 2 GiB file and 128 MiB memory |
| `/etc/lumiqo/nats/streams.json` | Initial stream age and byte limits |
| `/var/lib/lumiqo-nats` | JetStream files and Consumer state on the Linux filesystem |

`LUMIQO_EVENTS` uses `lumiqo.events.>`, file storage and LimitsPolicy, initially
30 days and 1 GiB. Manager creates missing settings files and preserves edits.
Set `max_age` (a Go duration such as `"720h"`) and `max_bytes` in
`streams.json` before creation. Manager checks an existing stream against these
settings and reports drift. To change retention deliberately, back up the
store, edit the stream using an authenticated client, then set matching values
in `streams.json`. Disabled services defer stream checks until enabled.
Back up the store and configuration with the service stopped, protecting the
token files. If Manager detects a legacy installation, it stops provisioning
and leaves its configuration and data intact. Use a fresh configuration and
data directory for the shared-token setup.

### Connecting clients

Manager generates a 256-bit random token on the first apply and retains it
across reconcile, updates and restarts. Every authenticated client in the
default account has full publish, subscribe, stream and Consumer permissions.
Manager automatically provisions the connection file for the `lumiqo` user.
Worker reads it when using the standard `~/.config/lumiqot/worker.json`.
Workflow setup commands and services receive `NATS_URL` and `NATS_TOKEN` as
environment variables. Workflows manage their own Consumers.

Run the pinned NATS CLI as `lumiqo`. Load the Manager-generated connection
file in a subshell with shell tracing off so the token stays out of the
command line, history and traces.

```sh
(
    set +x
    set -a
    . "/etc/lumiqo/nats/clients/$(id -u).env" || exit 1
    set +a
    nats --no-context stream info LUMIQO_EVENTS
)
```

Processes with the same OS identity, and root, can access the connection
information or process environment. This matches the trusted Workflow and AI
execution model. Keep the listener on loopback. Token authentication is one
layer of protection against unauthorized access to internal services.

### Isolated tests

```sh
LUMIQO_NATS_SERVER_TEST="$(command -v nats-server)" \
LUMIQO_NATS_CLI_TEST="$(command -v nats)" \
  go test -run '^TestNATSInstall$' -count=1
```

The test uses a temporary store and a random loopback port. It checks token
authentication, stream retention across reapply and restart, and Consumer ACK
persistence. The candidate update workflow uses the previous and candidate
server releases against the same isolated store to check binary upgrades.

## Automatic update timing

When installed and enabled, the bundled Updater timer runs daily with up to
30 minutes of randomized delay and catches up missed runs after the host/WSL
starts. Local systemd timer overrides may change that schedule. It updates
Manager when needed and runs `reconcile --apply` even when Manager itself
did not change. Worker can remain disabled. Inspect the active timer with
`systemctl status lumiqo-updater.timer`.

### Policy and managed tools

Edit `update-policy.json` to change selection. Schema 1 uses the stable
channel and defaults to seven UTC days of release age. An automatic entry
may override `minimum_age_days`, pin `major`, or set inclusive
`minimum_version` and `maximum_version` bounds. Version numbers are compared
as numeric triples. Day-only dates are treated as the end of the reported UTC
day. Prereleases, GitHub drafts, yanked PyPI wheels, and deprecated npm
versions are excluded. The npm `latest` tag also caps eligible versions.

| Tool | Selection | Provenance and verification |
| --- | --- | --- |
| Node.js, bundled npm and npx | Stable 24.x, 7 days. Keeps Pi's existing runtime contract. | Node.js release index and official SHA-256 manifest verified against a pinned Node.js release keyring |
| Go and gofmt | Stable 1.x, 7 days. Allows minor updates. | Go release history and official download SHA-256 metadata |
| uv and mise | Stable, 7 days | GitHub Releases publication time and SHA-256 asset digests for both architectures |
| DuckDB | Stable 1.x, 14 days. Major changes need explicit review. | GitHub Releases publication time and SHA-256 asset digests |
| hf | Stable, 7 days | PyPI universal wheel upload time and hash, checked against `hf/uv.lock` |
| Pi | Stable, 14 days. Gives CLI and RPC changes extra time before adoption. | npm publication time and tarball integrity, checked against `pi/package-lock.json` |
| Playwright | Stable, 7 days | npm publication time and tarball integrity, checked against `playwright/package-lock.json`. The locked package pins the Chromium build, which Playwright downloads from its CDN over HTTPS without a separate digest. |
| Managed Python | Fixed patch version for the hf venv | The pinned uv release's managed Python catalog supplies the build, hashes and download URLs. uv checks the selected build. |
| Docker Engine, Compose and Buildx | Manual upgrades through Manager's existing Docker command | Signed Docker APT repository. Host APT policy can still install updates. |
| Claude Code | Manual. The lock is only the initial release; Claude Code updates itself afterwards. | Official release `manifest.json` SHA-256 for both architectures, checked on download |
| Codex | Manual. The lock is only the initial release; Codex updates itself afterwards. | GitHub Releases SHA-256 asset digests of the standalone package for both architectures, checked on download |

The bootstrap lock preserves the previously adopted versions, including Pi
1.8.0 from #7. Waiting periods govern future selections. System APT packages,
`gh`, Git, Google Cloud CLI and the Lumiqot Linux distribution keep their existing
repository or release mechanisms. User-installed tools and per-project runtimes
keep their own versions.

Use `manual` to suspend resolution or `fixed` with an exact version to pin a
tool. For tools other than managed Python, setting a different fixed version
requires a reviewed lock entry with upstream evidence and any corresponding
dependency locks. For managed Python, changing its fixed patch makes the
resolver look up the artifacts in the pinned uv catalog. The resolver refreshes
that catalog evidence when uv changes.

For an urgent security release, add an exact version and a reason or advisory
reference under `security_exceptions.<tool>`, for example
`"24.22.4": "CVE-… upstream advisory URL"`. The exception waives only the
waiting period. The resolver records the reason in the adopted lock entry.
Remove the policy exception after adoption. To change an existing major pin to
an older major, use an explicitly reviewed recovery procedure. Automatic
selection refuses downgrades.

### Candidate verification and delivery

The **Verify tool versions** workflow runs daily and can be dispatched
manually. It reads public upstream metadata, generates a candidate in its
checkout, uses the candidate npm and uv to synchronize dependency locks,
installs the environment and CLIs on a disposable runner, and runs the
resolver tests and `go test ./...`. Playwright smoke launches headless
Chromium and resolves `require("playwright")` from an unrelated directory. Pi smoke covers `--version`, `--help`,
and the local RPC `get_state` handshake with an isolated home and no model
requests. The RPC probe follows the
[Pi RPC contract](https://github.com/earendil-works/pi/blob/v1.8.0/packages/coding-agent/docs/rpc.md).
The candidate workflow uses amd64. Relevant PRs run the installation checks on
amd64 and arm64.

Successful runs with changes attach `verified-tool-versions` with a patch and
its base commit. The workflow has read-only repository permissions and leaves
PR creation and merging to maintainers. Apply the patch in a normal review
branch based on that commit, or rerun against current main if the base has
changed. Check that an equivalent PR is absent before opening another one.
The workflow uploads no patch when there is no change or any verification
step fails. Inspect the failed step for the tool and failure reason. If Node.js rotates
release signers, review the upstream keyring and update its pinned commit and
SHA-256 in the policy before retrying. Temporary
network or rate-limit failures can be retried with a manual dispatch.
To inspect selection locally without editing the committed lock, run:

```sh
candidate=$(mktemp -d)
python3 scripts/update_versions.py --output "$candidate/versions.lock.json"
diff -u versions.lock.json "$candidate/versions.lock.json"
```

After review and merge, publish a new stable `vMAJOR.MINOR.PATCH` Manager tag
through the existing release process. A merge into main builds artifacts for
review. The tagged release is what Updater consumes.

An existing installation moves off live mise resolution when Updater installs
the new Manager release. If its previous Manager selected a Node.js or Go
version ahead of the embedded lock, reconcile reports the mismatch and leaves
the existing environment in place. Publish a Manager release with an eligible
lock at least as recent, then retry apply. The existing legacy version marker
allows this check without querying upstream. User projects and credential
stores stay outside the staged payloads.

## Hugging Face CLI

Hugging Face CLI (`hf`) is a required component. `reconcile --apply` installs
it when absent and restores it after removal. `tools list` includes `hf`.

Manager downloads checksum-pinned uv and uses managed Python 3.13.18 to build
a dedicated venv from `hf/pyproject.toml` and `hf/uv.lock`. The lock fixes
`huggingface-hub` and its dependencies for Linux amd64 and arm64. Updating the
recipe or lock causes the next reconciliation to build and validate a new
payload before atomically switching `/opt/lumiqo/hf/current`; a failed build
preserves the previous payload. Normal reconciliation reuses a healthy payload
with the current recipe rather than fetching new PyPI versions.

`/usr/local/bin/hf` points to `/opt/lumiqo/hf/current/bin/hf`. The wrapper runs
the dedicated venv's Python, so no activation is needed:

```sh
hf auth login
hf download gpt2 config.json
```

The Python runtime and venv live under `/opt/lumiqo/hf/versions/`.
Credentials and model caches use the invoking user's normal Hugging Face
configuration and remain outside this managed payload. Manager does not log in
automatically. An existing unmanaged `/usr/local/bin/hf` is reported as a
conflict and is not overwritten.

## Claude Code, Codex and `~/.local/bin`

`local-bin-path`, `claude` and `codex` are required components installed by both
`reconcile --apply` and `reconcile --apply --environment-only`, before the
distribution so that Worker can start Claude and Codex profiles.

`local-bin-path` creates `~lumiqo/.local/bin` and puts it on PATH. Ubuntu's
default `~/.profile` adds the directory only when it exists at login, and
non-login shells, such as agent shells, never read that file. Manager inserts
a marked block at the top of `~lumiqo/.bashrc` and `~lumiqo/.profile`, ahead
of the interactive guard, and leaves the rest of the files unchanged. The
block adds the directory once. Remove the block to opt out; the next apply
adds it again. Manager also writes
`~/.config/environment.d/99-lumiqo-manager.conf` after Ubuntu's
`99-environment.conf` in load order and reloads the running user manager
when its bus is available. Newly started user services inherit this PATH
unless they set their own. Running services keep their existing environment
until restarted.

`claude` installs Claude Code in the official native layout: the release in
`~lumiqo/.local/share/claude/versions/VERSION` and `~lumiqo/.local/bin/claude`
linked to it. When the command is missing or does not start, Manager downloads
the locked release for the host architecture, checks its SHA-256 from the lock,
runs `--version` as `lumiqo`, and switches the link as that user. Any working
installation is ready: Claude Code updates itself, so the plan reports the
current version next to the locked one. A broken `claude` that is not a link
into the versions directory blocks the component; move it aside.

Sign in as the user who will run Claude Code. Worker Claude profiles on the
host use this login. Docker profiles need a long-lived token: run
`claude setup-token` and save the token alone in
`~/.config/lumiqot/claude-oauth-token` with mode 0600.

```sh
lumiqo-manager auth --login claude
lumiqo-manager auth
```

The auth report shows `claude` as `signed_in` or `signed_out` from
`claude auth status`, which does not refresh the login.

`codex` installs Codex in the layout of the official standalone installer:
the release unpacked in
`~lumiqo/.codex/packages/standalone/releases/VERSION-TARGET`, a `current` link
to it, and `~lumiqo/.local/bin/codex` linked to `current/bin/codex`. When the
command is missing or does not start, Manager downloads the locked package for
the host architecture, checks its SHA-256 from the lock, and, as `lumiqo` and
under the installer's `install.lock`, unpacks it, checks `--version` and
switches the links. Any working installation is ready: Codex updates itself
through its official installer, so the plan reports the current version next
to the locked one. A broken `codex` that is not a link into the standalone
directory blocks the component; move it aside.

```sh
lumiqo-manager auth --login codex
```

## Pi coding agent

Pi is a required component. Both `reconcile --apply` and
`reconcile --apply --environment-only` install or repair it. The managed
`environment` is also required because it supplies Node.js 24 and npm.
Reconciliation repairs a missing environment and checks Pi against the
runtime selected by that apply. `tools list` includes Pi on the caller's PATH.
`status`, `doctor`, and the reconcile plan show the managed release, pinned
version, health, and conflicts. `doctor` and reconciliation always run the Pi
smoke check. `status` reuses the caller's last successful check for up to 24
hours, kept in `lumiqo-manager/pi-smoke.json` under the user cache directory,
while the release, recipe, launcher and Node.js runtime stay unchanged. It never
reuses a failed check.

Manager synchronizes the `@earendil-works/pi-coding-agent` version in
`versions.lock.json` with `pi/package.json` and `pi/package-lock.json`.
Manager runs Pi with the shared Node.js 24 runtime and builds from the
committed npm lockfile using
`npm ci --ignore-scripts`. The bundled CLI passes `--version` and
`--help` without dependency install scripts. The recipe and lockfile determine
the release revision. A healthy matching revision is reused, and a missing
public symlink can be restored without rebuilding.

Manager tests each candidate as the `lumiqo` service user in a temporary
home and working directory. After the tests pass, Manager atomically switches
`/opt/lumiqo/pi/current`. The public entry point is `/usr/local/bin/pi`.
The wrapper uses the managed Node executable and preserves the caller's
home, working directory, and arguments. Previous releases under
`/opt/lumiqo/pi/versions/` are retained for running sessions. A failed Pi
apply preserves the previous payload and stops the reconcile before the
distribution update, following the required-component failure contract.

An unmanaged `/usr/local/bin/pi` blocks Pi publication. Move it aside
manually before running reconcile again. Other Pi executables can coexist.
If a manual Pi shadows the managed one, use `/usr/local/bin/pi` explicitly
or adjust PATH to choose which version runs.

Run sign-in as the user who will use Pi:

```sh
lumiqo-manager auth --login pi --provider openai
lumiqo-manager auth --provider openai
```

Without a provider, login opens Pi on PATH so you can enter `/login` and
choose one. With a provider, Manager invokes upstream `pi auth login`.
The default auth report shows `unverified` for Pi on PATH. A provider-specific
report uses the managed Pi on PATH and checks for resolvable credentials
without refreshing OAuth or printing credentials. `ready` describes local
credential resolution. Manager preserves the invoking user's
`~/.pi/agent/` (or `PI_CODING_AGENT_DIR`), including credentials, settings,
sessions, and extensions, during install, update, and repair.
When that directory has no `models.json`, install, update, and repair place
the default catalog from `pi/models.json` (Ollama `qwen4-pi:latest`). An
existing `models.json` is never replaced. Root installs target the `lumiqo`
user's `~/.pi/agent/`.

### Managed Pi extensions

Manager installs [pi-web-access](https://github.com/nicobailon/pi-web-access)
and [pi-subagents](https://github.com/nicobailon/pi-subagents) from npm at
the exact versions in `pi/package.json`. Both use the same npm lock and
release as Pi so a failed extension update leaves the previous release
selected. Reconcile uses Pi's local package registration in an isolated
home and checks that `web_search`, `fetch_content`, and `subagent` load.

The packages are installed on every managed Pi release. To enable them
for your account, register the stable paths as the user who runs Pi:

```sh
/usr/local/bin/pi install /opt/lumiqo/pi/current/node_modules/pi-web-access
/usr/local/bin/pi install /opt/lumiqo/pi/current/node_modules/pi-subagents
```

The paths continue to work across Manager updates. For a single session,
pass either path to `--extension`. To skip configured extensions for a
session, use `--no-extensions`. Web Access uses configured providers,
including supported existing Pi logins, and offers keyless Exa MCP search.
Manager adds no credentials or provider configuration.

The managed launcher caps delegation at one child level and sets a spawn
budget of four per run and four per session. Subagents run under the
invoking account and use Pi's and the extension's tool and trust controls.

## Playwright

Playwright is a required component installed by `reconcile --apply` and
`reconcile --apply --environment-only`. Manager installs the `playwright` npm
package from the committed `playwright/package-lock.json` with
`npm ci --ignore-scripts`, then installs the Chromium and Chromium headless
shell builds that the package pins, together with missing Chromium system
libraries from apt. A release needs about 720 MB.

With the shared Node.js runtime, CommonJS code can load Playwright from any
directory without a project install:

```js
const { chromium } = require("playwright");
const browser = await chromium.launch();
```

Node.js searches the runtime's `lib/node` global folder after `node_modules`
and `NODE_PATH`. Manager links that folder to
`/opt/lumiqo/playwright/current/lib/node`, which holds a small `playwright`
module that selects the bundled browsers and loads the managed package. A
project's own `playwright` or `@playwright/test` dependency takes precedence
and keeps using its own browsers. ES module `import` statements do not search
global folders; use `createRequire` or add Playwright to the project. Node.js
selected through mise does not see the managed module.

The `playwright` CLI is published at `/usr/local/bin/playwright` and uses the
same browsers, for example `playwright screenshot URL file.png`. An unmanaged
entry at that path blocks publication. Both the module and the CLI respect an
existing `PLAYWRIGHT_BROWSERS_PATH`.

Manager tests each release as the `lumiqo` service user in a temporary home
by launching headless Chromium and rendering a page, then atomically switches
`/opt/lumiqo/playwright/current`. Previous releases under
`/opt/lumiqo/playwright/versions/` are retained for running processes. Status
and plan checks verify the CLI version, module resolution, and browser files
without launching Chromium. Firefox and WebKit are not installed.

## Docker Engine

Docker is a required environment component on Ubuntu 24.04 (amd64 or arm64).
Normal reconciliation installs it when absent, including after removal:

```sh
lumiqo-manager reconcile --plan
sudo lumiqo-manager reconcile --apply
```

Manager uses Docker's signed stable APT repository at
`https://download.docker.com/linux/ubuntu`, with a dedicated keyring and
`Signed-By`. It installs `docker-ce`, `docker-ce-cli`, `containerd.io`,
`docker-buildx-plugin`, and `docker-compose-plugin`, enables the system Docker
service, and adds `lumiqo` to the `docker` group. Reconciliation provisions Docker
before installing or starting the distribution, so the first user manager and
Worker start can inherit that membership. This group grants root-equivalent
access. Existing login sessions and user services need to be restarted to pick up
new group membership; Manager does not interrupt them automatically.

Normal `reconcile --apply` installs missing Docker components and repairs its repository,
service and user access while preserving installed package versions. To explicitly
upgrade to the latest stable packages, run `sudo lumiqo-manager install docker`
again. Updating and package reinstallation during repair may restart Docker and
affect running containers. Removing Docker packages causes the next reconciliation
to reinstall them. APT updates
outside Manager follow the host's own package update policy.

Windows having Docker Desktop installed does not block installation. Manager checks
only this Ubuntu distribution for Desktop-injected executables, sockets and mounts.
Desktop integration, Docker Snap, Ubuntu's Docker packages, unmanaged Docker
executables, and conflicting `containerd`/`runc` packages are reported as `blocked`
with reasons in the Docker component's JSON. Manager does not remove them or switch
Docker contexts. Disable Desktop integration for this distribution, or migrate the
existing installation, before retrying. Existing Docker APT definitions in other
source files must be consolidated into `/etc/apt/sources.list.d/docker.sources`
to avoid conflicting signing-key settings.

Health checks use `/usr/bin/docker`, the local Unix socket and a clean client
environment as `lumiqo`; inherited `DOCKER_HOST`, contexts, and user plugins cannot
make a remote daemon satisfy these checks. Checks cover daemon access, systemd,
Compose and Buildx without pulling images. For an optional initial container test:

```sh
sudo -u lumiqo env -u DOCKER_HOST -u DOCKER_CONTEXT /usr/bin/docker \
  --host unix:///var/run/docker.sock run --rm hello-world
```

## Package installation and recovery

The root-owned layout keeps release files immutable to the service account:

```text
/usr/local/bin/lumiqot -> /opt/lumiqo/distribution/current/bin/lumiqot
/opt/lumiqo/distribution/
  current -> versions/v1.2.3-<installation-id>
  versions/
    v1.2.2-<installation-id>/
    v1.2.3-<installation-id>/
  installation.json
  .update.lock
```

Artifact Collector is no longer distributed. Install and reconcile remove a
`/usr/local/bin/artifact-collector` symlink that points into the distribution,
left by earlier Manager versions; any other file at that path is kept.

Each installation ID identifies a distinct verified copy, including when
repairing the same release. Manager enables lingering for the `lumiqo` user
systemd manager. The package CLI registers user units with stable paths through
`current`. Package binaries and service definitions run with user privileges.

Under the update lock, Manager fetches the stable Linux release and verifies
and stages the archive. Manager journals the transaction, calls the old CLI
to drain for up to 7 hours and 5 minutes and stop for up to 120 seconds, and atomically
changes `current`. Manager then calls the new CLI to start for up to 900 seconds
and checks `status --json` before committing. Both a healthy enabled service
and a stopped disabled service satisfy activation. An aborted drain or stop
triggers convergence of the old package. On candidate failure, Manager
drains and stops the candidate before switching back. If recovery fails,
`installation.json` retains the phase and diagnostics and the next apply
retries recovery. If integrity checks fail for the active CLI, Manager reports
the error and preserves the installation for operator recovery.

Run `sudo lumiqo-manager rollback` to activate the previous verified package
using the same drain, stop, switch, and start sequence. Automatic reconciliation
holds the rolled-back release until a newer release appears. Explicit
`install lumiqot-linux` clears the hold when it deploys the latest version.
While a transaction is pending, rollback first recovers that transaction.

Manager retains two package copies by default, including the active and
previous working copies. To retain more, create
`/etc/lumiqo/distribution.json` with `{"retain_versions": 3}`. Accepted values
are 2 through 20. Cleanup runs after transactions and package repair. Release
rollback switches executables only. Persistent configuration, jobs and other
data stay in place, so releases must keep their state readable by the preceding
release if binary rollback is expected to work.

## Release compatibility

This Manager installs archive format 1 packages with lifecycle protocol 2
and reports `distribution.lifecycle_protocol: 2`. Release it before deploying
the matching Linux package and WinApp to fresh WSL installations. Updater
can install this Manager and run reconciliation using its existing entry
point. The package CLI owns the persistent preferences and reads them during
activation and recovery.
