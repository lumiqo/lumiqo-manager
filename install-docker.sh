#!/bin/bash
set -euo pipefail
keyring=$1
source=$2
repository=$3
update=$4
reinstall=$5
umask 022
id lumiqo >/dev/null
[ "$(cat /proc/1/comm)" = systemd ] || { echo 'Docker requires systemd' >&2; exit 1; }
prerequisites=()
for package in ca-certificates curl; do
    if [ "$(dpkg-query -W '-f=${db:Status-Status}' "$package" 2>/dev/null || true)" != installed ]; then
        prerequisites+=("$package")
    fi
done
if [ "${#prerequisites[@]}" -gt 0 ]; then
    apt-get update -o APT::Update::Error-Mode=any
    apt-get install -y --no-remove -- "${prerequisites[@]}"
fi
install -d -m 0755 "$(dirname "$keyring")" "$(dirname "$source")"
key_tmp=
source_tmp=
trap 'rm -f -- "${key_tmp:-}" "${source_tmp:-}"' EXIT
key_tmp=$(mktemp "${keyring}.XXXXXX")
source_tmp=$(mktemp "${source}.XXXXXX")
curl --fail --silent --show-error --location --retry 2 --max-time 30 \
    --proto '=https' --proto-redir '=https' \
    https://download.docker.com/linux/ubuntu/gpg -o "$key_tmp"
grep -q '^-----BEGIN PGP PUBLIC KEY BLOCK-----' "$key_tmp"
printf '%s' "$repository" > "$source_tmp"
chmod 0644 "$key_tmp" "$source_tmp"
mv -fT "$key_tmp" "$keyring"
mv -fT "$source_tmp" "$source"
apt-get update -o APT::Update::Error-Mode=any
packages=()
for package in docker-ce docker-ce-cli containerd.io docker-buildx-plugin docker-compose-plugin; do
    if [ "$update" = true ]; then
        packages+=("$package/noble")
    elif [ "$(dpkg-query -W '-f=${db:Status-Status}' "$package" 2>/dev/null || true)" = installed ]; then
        # Repair preserves installed versions, even if APT offers a newer one.
        version=$(dpkg-query -W '-f=${Version}' "$package")
        packages+=("$package=$version")
    else
        packages+=("$package/noble")
    fi
done
flags=()
if [ "$reinstall" = true ]; then
    flags+=(--reinstall)
fi
apt-get install -y --no-remove "${flags[@]}" -- "${packages[@]}"
usermod -aG docker lumiqo
systemctl enable --now docker.service
