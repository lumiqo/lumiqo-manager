#!/bin/bash
set -euo pipefail
umask 022

root=$1
inputs=$2
revision=$3
arch=$4
destination=$5
uv_version=0.13.9
python_version=3.13.18

case "$arch" in
    amd64)
        uv_arch=x86_64
        uv_sha=a7fbaff2b9a271d85c1bdb540941090fd1ce011797b4abeb48e4dcd39c2471d5
        ;;
    arm64)
        uv_arch=aarch64
        uv_sha=0797542018e541a9288855df555c8077eed06f7a47d206362030480e8ecc9f3d
        ;;
    *) echo "Unsupported Hugging Face CLI architecture: $arch" >&2; exit 1 ;;
esac

# Do not silently leave another executable ahead of the managed CLI.
if [[ -e "$destination" || -L "$destination" ]]; then
    if [[ ! -L "$destination" || $(readlink "$destination") != "$root/current/bin/hf" ]]; then
        echo "Cannot publish managed hf: $destination already exists and is not a Manager link" >&2
        exit 1
    fi
fi

mkdir -p "$root/versions"
staging=$(mktemp -d "$root/.setup-XXXXXX")
release=""
cleanup() {
    rm -rf -- "$staging"
    if [[ -n "$release" && ! -f "$release/.complete" ]]; then
        rm -rf -- "$release"
    fi
}
trap cleanup EXIT

# A stable, final path is required for venv shebangs and Python symlinks.
release=$(mktemp -d "$root/versions/$revision-XXXXXX")
chmod 0755 "$release"
mkdir -p "$release/bin" "$staging/home"
export HOME="$staging/home"
export UV_PYTHON_INSTALL_DIR="$release/python"
export UV_CACHE_DIR="$staging/uv-cache"
export UV_LINK_MODE=copy
export UV_NO_PROGRESS=1
cd "$staging"

uv_target="$uv_arch-unknown-linux-gnu"
curl --fail --silent --show-error --location --retry 2 --connect-timeout 15 --max-time 180 \
    --output "$staging/uv.tar.gz" \
    "https://github.com/astral-sh/uv/releases/download/$uv_version/uv-$uv_target.tar.gz"
printf '%s  %s\n' "$uv_sha" "$staging/uv.tar.gz" | sha256sum --check --status
tar -xzf "$staging/uv.tar.gz" -C "$staging" "uv-$uv_target/uv"

UV_PROJECT_ENVIRONMENT="$release/venv" "$staging/uv-$uv_target/uv" sync \
    --project "$inputs" --locked --managed-python --python "$python_version" --no-build

# -I isolates Python from the caller's project, PYTHONPATH and user packages.
printf '#!/bin/sh\nexec "%s/venv/bin/python" -I -B "%s/venv/bin/hf" "$@"\n' \
    "$release" "$release" > "$release/bin/hf"
chmod 0755 "$release/bin/hf"
runuser -u lumiqo -- env -i HOME=/home/lumiqo PATH=/usr/bin:/bin LANG=C.UTF-8 \
    HF_HUB_DISABLE_UPDATE_CHECK=1 "$release/bin/hf" version
runuser -u lumiqo -- env -i HOME=/home/lumiqo PATH=/usr/bin:/bin LANG=C.UTF-8 \
    HF_HUB_DISABLE_UPDATE_CHECK=1 "$release/bin/hf" --help >/dev/null

cp "$inputs/uv.lock" "$release/uv.lock"
printf '%s\n' "$revision" > "$release/.manager-revision"
touch "$release/.complete"
ln -s "versions/${release##*/}" "$staging/current"
mv -Tf "$staging/current" "$root/current"
mkdir -p "$(dirname "$destination")"
if [[ ! -L "$destination" ]]; then
    ln -sT "$root/current/bin/hf" "$destination"
fi
