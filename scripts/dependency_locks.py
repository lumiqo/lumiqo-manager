#!/usr/bin/env python3
"""Synchronize or check the package-manager locks against versions.lock.json."""
import argparse
import json
import os
import subprocess
import tempfile
import tomllib
from pathlib import Path

from update_versions import REPO

HF = "huggingface-hub"
PI = "@earendil-works/pi-coding-agent"
RUNTIME = Path("/opt/lumiqo/environment/current/bin")


def read_json(path):
    return json.loads(path.read_text())


def sync(entries):
    # Retain the existing dependency graph when only other tools are updated.
    hf = REPO / "hf"
    project = hf / "pyproject.toml"
    old = tomllib.loads(project.read_text())["project"]["dependencies"][0]
    version = entries["hf"]["version"]
    expected = f"{HF}=={version}"
    packages = tomllib.loads((hf / "uv.lock").read_text())["package"]
    env = dict(os.environ, PATH=f"{RUNTIME}:/usr/bin:/bin")
    if old != expected:
        project.write_text(project.read_text().replace(f'"{old}"', f'"{expected}"', 1))
    if old != expected or not any(pkg["name"] == HF and pkg["version"] == version for pkg in packages):
        subprocess.run(
            [RUNTIME / "uv", "lock", "--managed-python", "--python", entries["python"]["version"]],
            cwd=hf, env=env, check=True,
        )

    pi = REPO / "pi"
    manifest = pi / "package.json"
    package = read_json(manifest)
    expected = entries["pi"]["version"]
    changed = package["dependencies"][PI] != expected
    if changed:
        package["dependencies"][PI] = expected
        manifest.write_text(json.dumps(package, indent=2) + "\n")
    packages = read_json(pi / "package-lock.json")["packages"]
    if changed or packages.get("node_modules/" + PI, {}).get("version") != expected:
        with tempfile.TemporaryDirectory() as directory:
            subprocess.run(
                [RUNTIME / "npm", "install", "--package-lock-only", "--ignore-scripts", "--engine-strict",
                 "--no-audit", "--no-fund", f"--userconfig={directory}/user.npmrc",
                 f"--globalconfig={directory}/global.npmrc", "--registry=https://registry.npmjs.org"],
                cwd=pi, env=env, check=True,
            )


def check(entries):
    hf = REPO / "hf"
    project = tomllib.loads((hf / "pyproject.toml").read_text())["project"]
    packages = tomllib.loads((hf / "uv.lock").read_text())["package"]
    expected = entries["hf"]
    if project["dependencies"] != [f"{HF}=={expected['version']}"]:
        raise ValueError("hf/pyproject.toml does not match the hf version")
    if not any(
        package["name"] == HF and package["version"] == expected["version"]
        and any(wheel["url"] == expected["artifact"] and wheel["hash"] == "sha256:" + expected["sha256"]
                for wheel in package["wheels"])
        for package in packages
    ):
        raise ValueError("hf/uv.lock does not match the hf version and official wheel hash")

    pi = REPO / "pi"
    manifest = read_json(pi / "package.json")
    packages = read_json(pi / "package-lock.json")["packages"]
    expected = entries["pi"]
    lock = packages["node_modules/" + PI]
    if (
        manifest["dependencies"][PI] != expected["version"]
        or packages[""]["dependencies"][PI] != expected["version"]
        or lock["version"] != expected["version"]
        or lock["resolved"] != expected["artifact"]
        or lock["integrity"] != expected["integrity"]
    ):
        raise ValueError("pi manifest or npm lock does not match the pi version and official integrity")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--sync", action="store_true", help="regenerate npm and uv locks using candidate runtimes")
    args = parser.parse_args()
    try:
        entries = read_json(REPO / "versions.lock.json")["tools"]
        if args.sync:
            sync(entries)
        check(entries)
    except (ValueError, KeyError, OSError, subprocess.CalledProcessError) as error:
        parser.exit(1, f"dependency lock verification failed: {error}\n")


if __name__ == "__main__":
    main()
