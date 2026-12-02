#!/bin/bash
set -euo pipefail

uv=$1
inputs=$2
project=$3
python_version=$4

# This runs as the service user. The project and uv-managed Python live outside
# Manager releases, so replacing a release cannot remove user-added packages.
mkdir -p "$project"
exec 9>"$project/.setup.lock"
flock 9
if [[ ! -e "$project/pyproject.toml" ]]; then
    if [[ -e "$project/uv.lock" || -e "$project/.venv" ]]; then
        echo "Missing pyproject.toml in existing analysis project: $project" >&2
        exit 1
    fi
    install -m 0600 "$inputs/uv.lock" "$project/uv.lock"
    printf '%s\n' "$python_version" > "$project/.python-version"
    install -m 0600 "$inputs/pyproject.toml" "$project/pyproject.toml"
fi

# Existing projects are user-owned: do not re-sync them on Manager updates.
# Only initialize or repair a missing venv, honoring the project's own pin.
if [[ ! -x "$project/.venv/bin/python" ]]; then
    "$uv" sync --project "$project" --locked --managed-python --no-build
fi
"$project/.venv/bin/python" -I -B -c 'import sys; assert sys.prefix != sys.base_prefix'
