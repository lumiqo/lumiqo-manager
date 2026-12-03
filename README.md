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

Manager installs Node.js and Go through mise. Node.js stays on major `24`,
and Go stays on major `1` (including newer `1.x` minor releases). Every
`reconcile --apply` checks for the newest stable release
within each major that was published at least seven days ago. Prereleases
and versions without a valid publication date are excluded. The major pins
and waiting period are defined in `install-environment.sh`.
Each environment payload records these values in `runtime-policy.json`, which
the Linux CLI uses when rendering its environment documentation.

`reconcile --plan` reports a runtime update check as `environment: update`
when the environment is healthy; it does not resolve versions over the network.
Apply reuses a healthy payload when the resolved versions are unchanged.
Otherwise it builds and validates a new environment before switching `current`.
Failed resolution or provisioning preserves the previous environment.
The environment exposes `node`, `npm`, `npx`, `go`, and `gofmt` in
`/usr/local/bin`, preserving any existing commands at those paths.

`reconcile --plan --environment-only` and `reconcile --apply --environment-only`
inspect or provision host components, including Docker, without inspecting or
updating the Lumiqot distribution. Test deployment uses this mode before installing
its local archive so a published release cannot replace the test package.

## Shared Python workspace

`python-analysis` runs the Python interpreter in the service user's persistent
uv project at `~/.local/share/lumiqot/python-analysis/.venv`. Manager seeds
`pyproject.toml`, `uv.lock`, and `.python-version` once from `analysis/` and
creates the venv as `lumiqo`. Its Python installation and packages live in the
user's data directories, outside `/opt/lumiqo/environment/versions`.

For a Python library requested without a particular project context:

```sh
uv add --project ~/.local/share/lumiqot/python-analysis PACKAGE
python-analysis script.py
```

Project-specific libraries belong to that project's environment. Standalone
Python CLI applications normally use `uv tool install TOOL` instead.

The shared project's manifest, lockfile, Python pin, and packages belong to the
user. Manager updates never replace those files or sync an existing venv.
Users may add, update, or remove the initially supplied analysis libraries.
Readiness checks only require a working isolated interpreter, not the initial
package set. If the venv is missing, setup restores it with the user's current
lockfile and Python pin. Invalid user configuration is reported rather than
replaced with Manager defaults.

Update a library with `uv lock --project ~/.local/share/lumiqot/python-analysis
--upgrade-package PACKAGE`, then `uv sync --project
~/.local/share/lumiqot/python-analysis --locked`. To change Python, adjust
`requires-python` if necessary, pin the new version with `uv python pin
--project ~/.local/share/lumiqot/python-analysis VERSION`, and sync. Neither
this interpreter nor its libraries follow Manager's automatic runtime updates.

The Linux distribution renders `ENVIRONMENT.md`; Manager supplies runtime
policy metadata and installs tools, without generating user documentation.

## Automatic update timing

When installed and enabled, the bundled Updater timer runs daily with up to
30 minutes of randomized delay and catches up missed runs after the host/WSL
starts. Local systemd timer overrides may change that schedule. It updates
Manager when needed and runs `reconcile --apply` even when Manager itself
did not change. Worker can remain disabled. Inspect the active timer with
`systemctl status lumiqo-updater.timer`.

This updates Manager's shared Node.js/Go according to their major pins and
seven-day release age. uv, mise, and DuckDB remain at recipe-pinned versions
until the recipe changes. User-selected runtimes, project dependencies, and
the shared Python project are not upgraded by this automatic reconciliation.

## Hugging Face CLI

Hugging Face CLI (`hf`) is a required component. `reconcile --apply` installs
it when absent and restores it after removal, independently of the
analysis environment. `tools list` includes `hf`.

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

The Python runtime and venv live under `/opt/lumiqo/hf/versions/`, separately
from analysis dependencies. Credentials and model caches use the invoking
user's normal Hugging Face configuration and remain outside this managed
payload. Manager does not log in automatically. An existing unmanaged
`/usr/local/bin/hf` is reported as a conflict and is not overwritten.

## Pi coding agent

Pi is a required component. Both `reconcile --apply` and
`reconcile --apply --environment-only` install or repair it. The managed
`environment` is also required because it supplies Node.js 24 and npm.
Reconciliation repairs a missing environment and checks Pi against the
runtime selected by that apply. `tools list` includes Pi on the caller's PATH.
`status`, `doctor`, and the reconcile plan show the managed release, pinned
version, health, and conflicts.

Manager pins `@earendil-works/pi-coding-agent` in `pi/package.json` and
`pi/package-lock.json`. The current pin is 1.8.0, which requires Node.js
22.19 or later. Manager builds from the committed lockfile using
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
