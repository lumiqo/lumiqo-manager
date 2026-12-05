# Lumiqo Manager

Lumiqo Updater installs and updates Manager. Manager provisions the Ubuntu
environment and is the sole installer for the Lumiqot Linux distribution. The
package's `lumiqot` CLI manages its services. Manager calls only the versioned
lifecycle interface and dispatches every call as the `lumiqo` service account.

## Clean installation

Use Ubuntu 24.04 with systemd and an existing `lumiqo` account. Prepare the
Worker's credentials and `~lumiqo/.config/lumiqot/worker.json` before enabling
the Worker. Use an absolute `state_dir` outside the package tree. The package
can be installed before this configuration:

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
its saved preference. Run `lumiqot service enable worker` in the `lumiqo`
user session after configuring the Worker. Automatic updates and explicit
reconciliation work with the Worker disabled.

Manager provisions `gh` from the signed GitHub CLI apt repository at
`cli.github.com`. Existing installations that lack `gh api --slurp` are
upgraded during reconciliation. GitHub CLI sign-in data stays in the user's
home directory.

Manager installs Google Cloud CLI (`gcloud`) from Google's signed
`cloud-sdk` APT repository at `packages.cloud.google.com`. Every
`setup --apply` or `reconcile --apply` refreshes the package index and
installs the latest available `google-cloud-cli` package.

Manager installs shared Node.js and Go from their upstream archives, checking
the hashes in `versions.lock.json`. It also provisions mise for project use.
The environment exposes `node`, `npm`, `npx`, `go`, and `gofmt` in
`/usr/local/bin`, preserving any existing commands at those paths. Payloads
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
| `/etc/lumiqo/nats/nats.conf` | Manager-generated listener, accounts and permissions |
| `/etc/lumiqo/nats/limits.conf` | Server-wide JetStream file and memory limits, initially 2 GiB and 128 MiB |
| `/etc/lumiqo/nats/streams.json` | Initial stream age and byte limits |
| `/etc/lumiqo/nats/keys` | Root-only NKey seeds |
| `/var/lib/lumiqo-nats` | JetStream files and Consumer state on the Linux filesystem |

| NATS account | Stream | Subject | Retention | Storage | Max age | Max bytes |
| --- | --- | --- | --- | --- | --- | --- |
| EVENTS | `LUMIQO_EVENTS` | `lumiqo.events.>` | LimitsPolicy | File | 30 days | 1 GiB |
| TEST | `LUMIQO_TEST` | `lumiqo.test.>` | LimitsPolicy | File | 1 day | 100 MiB |

Manager creates missing settings files and preserves edits. Set server limits
in bytes in `limits.conf`. To choose initial stream limits, set `max_age`
(a Go duration such as `"720h"`) and `max_bytes` (an integer) for each stream in
`streams.json` before creation. Apply with `sudo lumiqo-manager install nats`.
Manager verifies the managed stream fields and reports differences without
editing, purging or recreating existing streams. For an intentional retention
change, review which messages the new limits will expire, back up the store,
update the stream explicitly with its admin profile, and set the corresponding
values in `streams.json`. Disabled services defer stream checks until enabled.
Keep the data directory on the Linux filesystem, especially on WSL2. Back up
the data directory and configuration while the service is stopped, protecting
the seed files in the backup.

### Client profiles

All connections require NKey authentication. Manager creates the following
seeds under `/etc/lumiqo/nats/keys` and keeps them across upgrades.

| Profile | Access | Client inbox prefix |
| --- | --- | --- |
| `admin` | Manage the production stream and its Consumers | Default or `_INBOX.admin` |
| `admin-test` | Manage the test stream and its Consumers | Default or `_INBOX.admin-test` |
| `worker` | Publish production events and receive publish ACKs | `_INBOX.worker` |
| `workflow` | Subscribe to live production events, read history, and pull and ACK from existing production Consumers | `_INBOX.workflow` |
| `ai` | Publish and read test events, and inspect production history through read-only imports | `_INBOX.ai` |

Give each client OS account only its role's seed. Keep admin seeds root-only.
For example, provision an AI CLI context for the current user with these commands.

```sh
install -d -m 0700 "$HOME/.config/lumiqo/nats"
sudo install -m 0600 -o "$(id -un)" -g "$(id -gn)" \
    /etc/lumiqo/nats/keys/ai.nk "$HOME/.config/lumiqo/nats/ai.nk"
nats context save lumiqo-ai --server nats://127.0.0.1:4222 \
    --nkey "$HOME/.config/lumiqo/nats/ai.nk" --inbox-prefix _INBOX.ai
nats --context lumiqo-ai request --raw lumiqo.test.smoke '{"kind":"smoke"}'
nats --context lumiqo-ai request --raw '$JS.API.STREAM.MSG.GET.LUMIQO_TEST' '{"seq":1}'
nats --context lumiqo-ai request --raw lumiqo.read.events.info '{}'
nats --context lumiqo-ai request --raw lumiqo.read.events.get '{"seq":1}'
```

The test publish response contains a JetStream ACK with the stream and sequence.
Message lookup responses carry base64-encoded payloads. Use `lumiqo.test.>` for
experiments. Production publishers use the Worker profile with `lumiqo.events.>`
and wait for the JetStream ACK. Create a durable pull Consumer as the production
admin and use the workflow profile for delivery and ACKs.

```sh
sudo nats --no-context --server nats://127.0.0.1:4222 --nkey /etc/lumiqo/nats/keys/admin.nk \
    consumer add LUMIQO_EVENTS MY_WORKFLOW --pull --deliver=all --ack=explicit --defaults
nats --context lumiqo-workflow consumer next LUMIQO_EVENTS MY_WORKFLOW
```

Create `lumiqo-workflow` with the same context procedure, using the workflow
seed and `_INBOX.workflow`. For SDKs, pass the appropriate NKey seed file
and configure the same inbox prefix. Consumers are provisioned by the admin.
The workflow profile can pull from and ACK production Consumers on
`LUMIQO_EVENTS`. The AI profile has only the two production history imports
and cannot advance Consumer state. Applications sharing one OS user can read
that user's seed files. An account with sudo can access all profiles. NATS ACLs
enforce permissions per connection, while OS identities and file permissions
govern access to the credentials.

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
| Managed Python | Fixed patch version for the hf venv | The pinned uv release's managed Python catalog supplies the build, hashes and download URLs. uv checks the selected build. |
| Docker Engine, Compose and Buildx | Manual upgrades through Manager's existing Docker command | Signed Docker APT repository. Host APT policy can still install updates. |

The bootstrap lock preserves the previously adopted versions, including Pi
1.8.0 from #7. Waiting periods govern future selections. System APT packages,
`gh`, Google Cloud CLI and the Lumiqot Linux distribution keep their existing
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
resolver tests and `go test ./...`. Pi smoke covers `--version`, `--help`,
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

## Pi coding agent

Pi is a required component. Both `reconcile --apply` and
`reconcile --apply --environment-only` install or repair it. The managed
`environment` is also required because it supplies Node.js 24 and npm.
Reconciliation repairs a missing environment and checks Pi against the
runtime selected by that apply. `tools list` includes Pi on the caller's PATH.
`status`, `doctor`, and the reconcile plan show the managed release, pinned
version, health, and conflicts.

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

Each installation ID identifies a distinct verified copy, including when
repairing the same release. Manager enables lingering for the `lumiqo` user
systemd manager. The package CLI registers user units with stable paths through
`current`. Package binaries and service definitions run with user privileges.

Under the update lock, Manager fetches the stable Linux release and verifies
and stages the archive. Manager journals the transaction, calls the old CLI
to drain for up to 900 seconds and stop for up to 120 seconds, and atomically
changes `current`. Manager then calls the new CLI to start for up to 60 seconds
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
