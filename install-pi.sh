#!/bin/bash
set -euo pipefail
umask 022

smoke() (
    scratch=$(mktemp -d)
    trap 'rm -rf -- "$scratch"' EXIT
    runner=()
    if [[ $EUID == 0 ]]; then
        chown -- "$service_user" "$scratch"
        runner=(/usr/sbin/runuser -u "$service_user" --)
    fi
    cd "$scratch"
    clean=(/usr/bin/timeout -k 1s 15s /usr/bin/env -i "HOME=$scratch"
        "PI_CODING_AGENT_DIR=$scratch/agent" "XDG_CONFIG_HOME=$scratch"
        "XDG_CACHE_HOME=$scratch" "XDG_DATA_HOME=$scratch"
        "TMPDIR=$scratch" PATH=/usr/bin:/bin LANG=C.UTF-8)
    [[ $("${runner[@]}" "${clean[@]}" "$1" --version) == "$expected" ]]
    "${runner[@]}" "${clean[@]}" "$1" --help >/dev/null

    entry=$(readlink -f -- "$1")
    modules=$(dirname -- "$(dirname -- "$entry")")/node_modules
    for package in pi-web-access pi-subagents; do
        if ! "${runner[@]}" "${clean[@]}" "$1" install "$modules/$package" >/dev/null; then
            echo "Could not register managed Pi package $package" >&2
            exit 1
        fi
    done
    if ! "${runner[@]}" "${clean[@]}" "$1" --check-managed-tools; then
        echo "Managed Pi extension load or tool registration failed" >&2
        exit 1
    fi
)

if [[ $1 == --check ]]; then
    expected=$3
    service_user=$4
    smoke "$2"
    exit
fi

root=$1
inputs=$2
revision=$3
destination=$4
runtime_bin=$5
expected=$6
service_user=$7
agent_dir=$8
target="$root/current/bin/pi"

if [[ -e $destination || -L $destination ]]; then
    if [[ ! -L $destination || $(readlink -- "$destination") != "$target" ]]; then
        echo "Cannot publish pi: move the unmanaged entry at $destination aside and retry" >&2
        exit 1
    fi
fi

node_version=$("$runtime_bin/node" --version)
if [[ $node_version != v24.* ]]; then
    echo "pi requires Manager's Node.js 24 runtime" >&2
    exit 1
fi

for dir in "$root" "$root/versions"; do
    if [[ ! -e $dir && ! -L $dir ]]; then
        mkdir -- "$dir"
    fi
    if [[ -L $dir || ! -O $dir ]] || (( (8#$(stat -c %a -- "$dir") & 8#22) != 0 )); then
        echo "Unsafe pi payload directory: $dir" >&2
        exit 1
    fi
done
staging=$(mktemp -d "$root/.setup-XXXXXX")
release=
created_link=false
cleanup() {
    # Once current points at the release, leave it and its entry point intact.
    if [[ -n $release && $(readlink -- "$root/current" 2>/dev/null) != "versions/${release##*/}" ]]; then
        if [[ $created_link == true && $(readlink -- "$destination" 2>/dev/null) == "$target" ]]; then
            rm -f -- "$destination"
        fi
        rm -rf -- "$release"
    fi
    rm -rf -- "$staging"
}
trap cleanup EXIT

# Keep the final path stable for already running sessions and wrappers.
release=$(mktemp -d "$root/versions/$revision-XXXXXX")
chmod 0755 "$release"
mkdir -p -- "$release/bin" "$staging/home"
cp -- "$inputs/package.json" "$inputs/package-lock.json" "$release/"
# Inputs are private temporary files; the installed metadata must be readable
# by the service user when Node resolves packages.
chmod 0644 "$release/package.json" "$release/package-lock.json"
cd "$release"
HOME="$staging/home" PATH="$runtime_bin:/usr/bin:/bin" /usr/bin/timeout -k 10s 5m "$runtime_bin/npm" ci \
    --ignore-scripts --engine-strict --no-audit --no-fund --no-update-notifier --omit=dev --include=optional \
    --userconfig="$staging/user.npmrc" --globalconfig="$staging/global.npmrc" --registry=https://registry.npmjs.org

cat > "$release/check-tools.mjs" <<'JS'
import { createAgentSession, SessionManager } from "@earendil-works/pi-coding-agent";

const { session } = await createAgentSession({ sessionManager: SessionManager.inMemory() });
try {
    const names = new Set(session.getAllTools().map(tool => tool.name));
    const missing = ["web_search", "fetch_content", "subagent"].filter(name => !names.has(name));
    if (missing.length) throw new Error("Missing Pi tools: " + missing.join(", "));
} finally {
    session.dispose();
}
JS

{
    printf '#!/bin/bash\n'
    printf 'node=%q\nrelease=%q\n' "$runtime_bin/node" "$release"
    cat <<'WRAPPER'
export PI_SUBAGENT_MAX_DEPTH=1
export PI_SUBAGENT_MAX_SPAWNS_PER_SESSION=4
export PI_SUBAGENT_MAX_SPAWNS_PER_RUN=4
if [[ $# == 1 && $1 == --check-managed-tools ]]; then
    exec "$node" "$release/check-tools.mjs"
fi
exec "$node" "$release/node_modules/.bin/pi" "$@"
WRAPPER
} > "$release/bin/pi"
chmod 0755 "$release/bin/pi"
smoke "$release/bin/pi"
touch "$release/.complete"
ln -s -- "versions/${release##*/}" "$staging/current"
# ln without replacement is the last line of defense against a concurrent
# unmanaged installation when creating the system entry point.
if [[ ! -L $destination || $(readlink -- "$destination") != "$target" ]]; then
    ln -sT -- "$target" "$destination"
    created_link=true
fi
mv -Tf -- "$staging/current" "$root/current"

# Offer the default model catalog once. An existing models.json (even a
# dangling symlink) is never replaced; ln fails rather than overwrite, and the
# file is written by the Pi user so root never follows paths in their home.
seed=()
if [[ $EUID == 0 ]]; then
    seed=(/usr/sbin/runuser -u "$service_user" --)
fi
if ! "${seed[@]}" /bin/bash -c '
    set -euo pipefail
    umask 077
    if [[ -e $1/models.json || -L $1/models.json ]]; then
        exit 0
    fi
    mkdir -p -- "$1"
    tmp=$(mktemp -- "$1/.models.json.XXXXXX")
    trap '\''rm -f -- "$tmp"'\'' EXIT
    cat > "$tmp"
    ln -- "$tmp" "$1/models.json" 2>/dev/null || true
' seed "$agent_dir" < "$inputs/models.json"; then
    echo "Could not place the default Pi models.json in $agent_dir" >&2
fi
