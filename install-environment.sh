#!/bin/bash
set -euo pipefail
umask 022

root=$1
inputs=$2
revision=$3
arch=$4
analysis_smoke=$5

analysis_project=/home/lumiqo/.local/share/lumiqot/python-analysis
versions="$inputs/versions.json"
node_version=$(jq -er '.node.version' "$versions")
go_version=$(jq -er '.go.version' "$versions")
python_version=$(jq -er '.python.version' "$versions")

case "$arch" in
    amd64) uv_arch=x86_64 ;;
    arm64) uv_arch=aarch64 ;;
    *) echo "Unsupported environment architecture: $arch" >&2; exit 1 ;;
esac

# The previous Manager could select newer runtimes independently of its release.
# Preserve that payload until a Manager release catches up.
if [[ -f "$root/current/.runtime-versions" ]]; then
    for name in node go; do
        installed=$(sed -n "s/^$name=//p" "$root/current/.runtime-versions")
        target=$(jq -er --arg name "$name" '.[$name].version' "$versions")
        if [[ $installed =~ ^[0-9]+\.[0-9]+\.[0-9]+$ && $installed != "$target" ]] &&
            [[ $(printf '%s\n' "$installed" "$target" | sort -V | tail -1) == "$installed" ]]; then
            echo "Preserving installed $name $installed, newer than Manager lock $target" >&2
            exit 1
        fi
    done
fi

release=""
mkdir -p "$root/versions"
staging=$(mktemp -d "$root/.setup-XXXXXX")
cleanup() {
    rm -rf -- "$staging"
    if [[ -n "$release" && ! -f "$release/.complete" ]]; then
        rm -rf -- "$release"
    fi
}
trap cleanup EXIT

download() {
    local url digest
    url=$(jq -er --arg tool "$1" --arg arch "$arch" '.[$tool].assets[$arch].url | select(startswith("https://"))' "$versions")
    digest=$(jq -er --arg tool "$1" --arg arch "$arch" '.[$tool].assets[$arch].sha256 | select(test("^[0-9a-f]{64}$"))' "$versions")
    curl --fail --silent --show-error --location --retry 2 --connect-timeout 15 --max-time 180 \
        --output "$staging/archive" "$url"
    printf '%s  %s\n' "$digest" "$staging/archive" | sha256sum --check --status || {
        echo "SHA-256 mismatch for $1" >&2
        return 1
    }
}

check_managed_tools() (
    cd /
    export PATH="$release/bin:/usr/sbin:/usr/bin:/sbin:/bin"
    for name in uv mise node npm npx go gofmt duckdb python-analysis fd bat; do
        [[ -x "$release/bin/$name" ]] || return 1
    done
    "$release/bin/uv" --version &&
    MISE_OFFLINE=1 MISE_DISABLE_UPDATE_WARNING=1 "$release/bin/mise" --version &&
    [[ $(runuser -u lumiqo -- env -i PATH="$PATH" HOME=/home/lumiqo LANG=C.UTF-8 node --version) == "v$node_version" ]] &&
    runuser -u lumiqo -- env -i PATH="$PATH" HOME=/home/lumiqo LANG=C.UTF-8 npm --version &&
    runuser -u lumiqo -- env -i PATH="$PATH" HOME=/home/lumiqo LANG=C.UTF-8 npx --version &&
    [[ $(runuser -u lumiqo -- env -i PATH="$PATH" HOME=/home/lumiqo LANG=C.UTF-8 go version) == "go version go$go_version linux/$arch" ]] &&
    runuser -u lumiqo -- env -i PATH="$PATH" HOME=/home/lumiqo LANG=C.UTF-8 gofmt </dev/null &&
    runuser -u lumiqo -- env -i PATH="$PATH" HOME=/home/lumiqo LANG=C.UTF-8 duckdb -csv -c 'SELECT 1'
)

mkdir -p "$staging/home"
export HOME="$staging/home"
printf 'node=%s\ngo=%s\n' "$node_version" "$go_version" > "$staging/runtime-versions"

# Reuse only a healthy payload with exactly the locked versions and recipe.
if [[ -f "$root/current/.complete" && -f "$root/current/.manager-revision" ]] &&
    [[ $(cat "$root/current/.manager-revision") == "$revision" ]] &&
    cmp -s "$staging/runtime-versions" "$root/current/.runtime-versions"; then
    release=$(readlink -f "$root/current")
    if ! check_managed_tools; then
        release=""
    fi
fi
if [[ -z "$release" ]]; then
    # Build a fresh payload so a failed update or repair preserves current.
    release=$(mktemp -d "$root/versions/$revision-node$node_version-go$go_version-XXXXXX")
    chmod 0755 "$release"
    mkdir -p "$release/bin"
    export UV_CACHE_DIR="$staging/uv-cache"
    export UV_LINK_MODE=copy
    export UV_NO_PROGRESS=1

    uv_target="$uv_arch-unknown-linux-gnu"
    download uv
    tar -xOzf "$staging/archive" "uv-$uv_target/uv" > "$release/bin/uv"
    download mise
    tar -xOzf "$staging/archive" mise/bin/mise > "$release/bin/mise"
    download duckdb
    unzip -p "$staging/archive" duckdb > "$release/bin/duckdb"
    chmod 0755 "$release/bin/"{uv,mise,duckdb}

    # Use the exact upstream archives and verify their locked digests.
    node_dir="$release/node"
    mkdir -m 0755 "$node_dir"
    download node
    tar -xJf "$staging/archive" --strip-components=1 -C "$node_dir"
    ln -s "$node_dir/bin/node" "$release/bin/node"
    download go
    tar -xzf "$staging/archive" -C "$release"
    go_dir="$release/go"
    for name in go gofmt; do
        ln -s "$go_dir/bin/$name" "$release/bin/$name"
    done
    # npm and npx locate their bundled modules relative to the directory they run from.
    for name in npm npx; do
        printf '#!/bin/sh\nexport PATH="%s/bin:$PATH"\nexec "%s/bin/%s" "$@"\n' \
            "$node_dir" "$node_dir" "$name" > "$release/bin/$name"
        chmod 0755 "$release/bin/$name"
    done

    printf '#!/bin/sh\nexec "%s/.venv/bin/python" "$@"\n' "$analysis_project" > "$release/bin/python-analysis"
    chmod 0755 "$release/bin/python-analysis"
    ln -s /usr/bin/fdfind "$release/bin/fd"
    ln -s /usr/bin/batcat "$release/bin/bat"
fi

cd /
export PATH="$release/bin:/usr/sbin:/usr/bin:/sbin:/bin"
for name in git curl wget cc rg fd bat tree jq yq shellcheck file unzip 7z zstd tar rsync \
    sqlite3 mlr csvcut duckdb pandoc pdftotext pdfinfo exiftool ffmpeg convert gh git-lfs python3 uv mise node npm npx go gofmt; do
    command -v "$name" >/dev/null || { echo "Required command missing: $name" >&2; exit 1; }
done
check_managed_tools

runuser -u lumiqo -- env -i HOME=/home/lumiqo PATH="$PATH" LANG=C.UTF-8 \
    /bin/bash "$inputs/setup-analysis.sh" "$release/bin/uv" "$inputs" "$analysis_project" "$python_version"
runuser -u lumiqo -- env -i HOME=/home/lumiqo PATH="$PATH" LANG=C.UTF-8 \
    "$release/bin/python-analysis" -I -B -c "$analysis_smoke"

install -m 0644 "$inputs/runtime-policy.json" "$release/runtime-policy.json"
cp "$staging/runtime-versions" "$release/.runtime-versions"
printf '%s\n' "$revision" > "$release/.manager-revision"
touch "$release/.complete"
ln -s "versions/${release##*/}" "$staging/current"
mv -Tf "$staging/current" "$root/current"

# Keep existing commands and user documentation in place.
mkdir -p /usr/local/bin
for name in uv mise duckdb node npm npx go gofmt python-analysis fd bat; do
    destination="/usr/local/bin/$name"
    if [[ ! -e "$destination" && ! -L "$destination" ]]; then
        ln -sT "$root/current/bin/$name" "$destination"
    fi
done
