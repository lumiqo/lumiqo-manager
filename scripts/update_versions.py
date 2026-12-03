#!/usr/bin/env python3
"""Resolve a candidate into a separate file. The checked-in lock is read-only."""
import argparse
import datetime as dt
import hashlib
import http.client
import json
import re
import subprocess
import sys
import tempfile
import urllib.parse
import urllib.request
from pathlib import Path

UTC = dt.timezone.utc
ARCHES = ("amd64", "arm64")
VERSION = re.compile(r"(?:0|[1-9][0-9]*)(?:\.(?:0|[1-9][0-9]*)){2}")
SHA256 = re.compile(r"[0-9a-f]{64}")
REPO = Path(__file__).resolve().parents[1]


def upstream_bytes(url):
    with urllib.request.urlopen(url, timeout=30) as response:
        return response.read()


def upstream(url):
    return upstream_bytes(url).decode()


def instant(value):
    if not isinstance(value, str):
        return None
    try:
        # A date without a time gives only an upper bound on publication.
        if re.fullmatch(r"[0-9]{4}-[0-9]{2}-[0-9]{2}", value):
            return dt.datetime.fromisoformat(value).replace(tzinfo=UTC) + dt.timedelta(days=1)
        result = dt.datetime.fromisoformat(value)
        return result.astimezone(UTC) if result.utcoffset() is not None else None
    except ValueError:
        return None


def numbers(version):
    return tuple(map(int, version.split(".")))


def matches(version, rule):
    if not VERSION.fullmatch(version):
        return False
    parsed = numbers(version)
    return (
        parsed[0] == rule.get("major", parsed[0])
        and parsed >= numbers(rule.get("minimum_version", "0.0.0"))
        and ("maximum_version" not in rule or parsed <= numbers(rule["maximum_version"]))
    )


def validate_policy(policy):
    if policy["schema"] != 1 or policy["channel"] != "stable":
        raise ValueError("expected schema 1 and stable channel")
    for name, rule in policy["tools"].items():
        if rule["mode"] not in ("auto", "manual", "fixed"):
            raise ValueError(f"{name}: invalid mode")
        age = rule.get("minimum_age_days", policy["minimum_age_days"])
        if type(age) is not int or not 0 <= age <= 3650:
            raise ValueError(f"{name}: invalid minimum release age")
        for field in ("version", "minimum_version", "maximum_version"):
            if field in rule and not VERSION.fullmatch(rule[field]):
                raise ValueError(f"{name}: invalid {field}")
        if rule["mode"] == "fixed" and "version" not in rule:
            raise ValueError(f"{name}: fixed mode requires a version")
        if "major" in rule and (type(rule["major"]) is not int or rule["major"] < 1):
            raise ValueError(f"{name}: invalid major")
    for name, exceptions in policy["security_exceptions"].items():
        if name not in policy["tools"]:
            raise ValueError(f"unknown security exception tool: {name}")
        for version, reason in exceptions.items():
            if not VERSION.fullmatch(version) or not isinstance(reason, str) or not reason.strip():
                raise ValueError(f"{name}: security exception needs an exact stable version and reason")


def choose(releases, current, rule, age, exceptions, now):
    eligible = []
    for release in releases:
        version = release["version"]
        published = instant(release["published_at"])
        if not matches(version, rule) or not published or published > now:
            continue
        if current and numbers(version) <= numbers(current["version"]):
            continue
        reason = exceptions.get(version)
        if now - published < dt.timedelta(days=age) and not reason:
            continue
        eligible.append(dict(release, security_exception=reason) if reason else release)
    candidate = max(eligible, key=lambda release: numbers(release["version"]), default=None)
    if candidate and any(item["version"] == candidate["version"] and item != candidate for item in eligible):
        raise ValueError(f"conflicting upstream records for {candidate['version']}")
    return candidate


def release(version, published, source, verification, **details):
    return dict(version=version, published_at=published, source=source, verification=verification, **details)


def github_versions(rule, read):
    repo = rule["package"]
    endpoint = f"https://api.github.com/repos/{repo}/releases"
    prefix = rule.get("tag_prefix", "")

    def convert(item):
        if item["draft"] or item["prerelease"] or not item["tag_name"].startswith(prefix):
            return None
        version = item["tag_name"].removeprefix(prefix)
        if not matches(version, rule):
            return None
        by_name = {asset["name"]: asset for asset in item["assets"]}
        assets = {}
        for arch in ARCHES:
            filename = rule["assets"][arch].format(version=version)
            asset = by_name.get(filename, {})
            digest = asset.get("digest") or ""
            if not digest.startswith("sha256:") or not SHA256.fullmatch(digest[7:]):
                continue
            url = f"https://github.com/{repo}/releases/download/{item['tag_name']}/{filename}"
            if asset["browser_download_url"] != url:
                raise ValueError(f"unexpected asset URL for {filename}")
            assets[arch] = dict(url=url, sha256=digest[7:])
        return release(version, item["published_at"], item["html_url"], "sha256", assets=assets)

    for page in range(1, 21):
        items = json.loads(read(f"{endpoint}?per_page=100&page={page}"))
        if not isinstance(items, list):
            raise ValueError("expected a GitHub release list")
        for item in items:
            candidate = convert(item)
            if candidate:
                yield candidate
        if len(items) < 100:
            return
    raise ValueError("GitHub release history exceeded 20 pages")


def node_versions(read):
    base = "https://nodejs.org/dist"
    for item in json.loads(read(f"{base}/index.json")):
        if "linux-x64" in item["files"] and "linux-arm64" in item["files"]:
            version = item["version"].removeprefix("v")
            yield release(version, item["date"], f"{base}/v{version}/", "sha256")


def node_assets(candidate, rule, read_binary):
    source = candidate["source"]
    manifest = read_binary(source + "SHASUMS256.txt")
    signature = read_binary(source + "SHASUMS256.txt.sig")
    keyring = read_binary(rule["signing_keyring"])
    if hashlib.sha256(keyring).hexdigest() != rule["signing_keyring_sha256"]:
        raise ValueError("Node release keyring hash does not match policy")
    with tempfile.TemporaryDirectory() as directory:
        home = Path(directory)
        (home / "keys.kbx").write_bytes(keyring)
        (home / "sums").write_bytes(manifest)
        (home / "sums.sig").write_bytes(signature)
        result = subprocess.run(
            ["gpgv", "--homedir", home, "--keyring", home / "keys.kbx", "--status-fd", "1",
             home / "sums.sig", home / "sums"], capture_output=True, text=True,
        )
    signers = re.findall(r"^\[GNUPG:\] VALIDSIG ([A-F0-9]+) ", result.stdout, re.MULTILINE)
    if result.returncode != 0 or len(signers) != 1:
        raise ValueError("Node checksum signature verification failed: " + result.stderr.strip())
    sums = dict(line.split()[::-1] for line in manifest.decode().splitlines() if line.strip())
    assets = {}
    for arch, upstream_arch in (("amd64", "x64"), ("arm64", "arm64")):
        filename = f"node-v{candidate['version']}-linux-{upstream_arch}.tar.xz"
        digest = sums[filename]
        if not SHA256.fullmatch(digest):
            raise ValueError(f"invalid Node checksum for {filename}")
        assets[arch] = dict(url=source + filename, sha256=digest)
    return dict(candidate, assets=assets, checksum_signer=signers[0],
                checksum_keyring=rule["signing_keyring"], checksum_keyring_sha256=rule["signing_keyring_sha256"])


def go_versions(read):
    history = "https://go.dev/doc/devel/release"
    dates = dict(re.findall(r'>\s*go([0-9.]+)\s*\(released (\d{4}-\d{2}-\d{2})\)', read(history)))
    for item in json.loads(read("https://go.dev/dl/?mode=json&include=all")):
        version = item["version"].removeprefix("go")
        if not item["stable"] or version not in dates:
            continue
        assets = {}
        for file in item["files"]:
            arch = file["arch"]
            if file["os"] == "linux" and arch in ARCHES and file["kind"] == "archive":
                filename = f"go{version}.linux-{arch}.tar.gz"
                if file["filename"] == filename and SHA256.fullmatch(file["sha256"]):
                    assets[arch] = dict(url=f"https://go.dev/dl/{filename}", sha256=file["sha256"])
        if set(assets) == set(ARCHES):
            yield release(version, dates[version], f"{history}#go{version}", "sha256", assets=assets)


def npm_versions(package, read):
    registry = "https://registry.npmjs.org/" + urllib.parse.quote(package, safe="@")
    data = json.loads(read(registry))
    stable = data["dist-tags"]["latest"]
    if not VERSION.fullmatch(stable) or stable not in data["versions"]:
        raise ValueError("npm latest tag does not name a published stable version")
    for version, item in data["versions"].items():
        if not VERSION.fullmatch(version) or numbers(version) > numbers(stable) or item.get("deprecated"):
            continue
        dist = item.get("dist", {})
        yield release(version, data["time"].get(version), registry, "npm-integrity",
                      integrity=dist.get("integrity", ""), artifact=dist.get("tarball", ""))


def pypi_versions(package, read):
    source = f"https://pypi.org/pypi/{package}/json"
    for version, files in json.loads(read(source))["releases"].items():
        # hf is distributed as a universal wheel. Its own timestamp and hash
        # apply to both supported architectures.
        for file in files:
            if file["yanked"] or not file["filename"].endswith("-py3-none-any.whl"):
                continue
            digest = file["digests"]["sha256"]
            if SHA256.fullmatch(digest):
                yield release(version, file["upload_time_iso_8601"], f"https://pypi.org/project/{package}/{version}/",
                              "uv-lock-sha256", sha256=digest, artifact=file["url"])


def validate_release(candidate):
    scheme = candidate["verification"]
    if scheme == "sha256":
        if set(candidate["assets"]) != set(ARCHES):
            raise ValueError(f"{candidate['version']}: missing official SHA-256 assets for amd64 or arm64")
    elif scheme == "npm-integrity":
        if not re.fullmatch(r"sha512-[A-Za-z0-9+/]{86}==", candidate["integrity"]):
            raise ValueError(f"{candidate['version']}: missing npm SHA-512 integrity")
    if "artifact" in candidate and not candidate["artifact"].startswith("https://"):
        raise ValueError(f"{candidate['version']}: missing HTTPS artifact URL")


def python_build(rule, uv_version, read):
    version = rule["version"]
    catalog = rule["catalog"].format(version=uv_version)
    data = json.loads(read(catalog))
    builds = set()
    assets = {}
    for arch, upstream_arch in (("amd64", "x86_64"), ("arm64", "aarch64")):
        item = data[f"cpython-{version}-linux-{upstream_arch}-gnu"]
        if not SHA256.fullmatch(item["sha256"]):
            raise ValueError(f"invalid uv catalog hash for Python {arch}")
        assets[arch] = dict(url=item["url"], sha256=item["sha256"])
        builds.add(item["build"])
    if len(builds) != 1:
        raise ValueError("uv catalog has different Python build tags across architectures")
    tag = builds.pop()
    if not re.fullmatch(r"[0-9]{8}", tag):
        raise ValueError(f"invalid Python build tag: {tag}")
    item = json.loads(read(f"https://api.github.com/repos/{rule['package']}/releases/tags/{tag}"))
    if not instant(item["published_at"]):
        raise ValueError("Python build has no publication date")
    return release(version, item["published_at"], item["html_url"], "uv-managed-python",
                   assets=assets, catalog=catalog)


def resolve(policy, lock, now, read=upstream, read_binary=upstream_bytes):
    validate_policy(policy)
    if lock["schema"] != 1 or set(lock["tools"]) != set(policy["tools"]):
        raise ValueError("lock schema/tool set does not match policy")
    entries = dict(lock["tools"])
    for name, rule in sorted(policy["tools"].items()):
        current = entries[name]
        mode = rule["mode"]
        if mode == "manual":
            continue
        if mode == "fixed":
            if rule.get("source") == "uv-managed":
                continue
            if current["version"] != rule["version"]:
                raise ValueError(f"{name}: update the fixed lock entry by hand")
            continue
        age = rule.get("minimum_age_days", policy["minimum_age_days"])
        exceptions = policy["security_exceptions"].get(name, {})
        source = rule["source"]
        try:
            if source == "github":
                releases = github_versions(rule, read)
            elif source == "node":
                releases = node_versions(read)
            elif source == "go":
                releases = go_versions(read)
            elif source == "npm":
                releases = npm_versions(rule["package"], read)
            elif source == "pypi":
                releases = pypi_versions(rule["package"], read)
            else:
                raise ValueError(f"unknown automatic source: {source}")
            candidate = choose(releases, current, rule, age, exceptions, now)
            if candidate:
                if source == "node":
                    candidate = node_assets(candidate, rule, read_binary)
                validate_release(candidate)
                entries[name] = candidate
            elif not matches(current["version"], rule):
                raise ValueError("current version violates constraints and no eligible upgrade is available")
        except (OSError, http.client.HTTPException, KeyError, TypeError, ValueError) as error:
            raise ValueError(f"{name}: {error}") from error
    for name, rule in policy["tools"].items():
        if rule["mode"] != "fixed" or rule.get("source") != "uv-managed":
            continue
        try:
            current = entries[name]
            uv_version = entries["uv"]["version"]
            if current.get("catalog") != rule["catalog"].format(version=uv_version) or rule["version"] != current["version"]:
                if numbers(rule["version"]) < numbers(current["version"]):
                    raise ValueError("the fixed Python pin would downgrade the current version")
                entries[name] = python_build(rule, uv_version, read)
        except (OSError, http.client.HTTPException, KeyError, TypeError, ValueError) as error:
            raise ValueError(f"{name}: {error}") from error
    return dict(schema=1, tools=entries)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--output", type=Path, required=True, help="new candidate file")
    parser.add_argument("--as-of", help="RFC3339 cutoff reference, defaults to current UTC time")
    args = parser.parse_args()
    now = instant(args.as_of) if args.as_of is not None else dt.datetime.now(UTC)
    if not now:
        parser.error("invalid --as-of")
    try:
        policy = json.loads((REPO / "update-policy.json").read_text())
        lock = json.loads((REPO / "versions.lock.json").read_text())
        candidate = resolve(policy, lock, now)
        with args.output.open("x") as output:
            output.write(json.dumps(candidate, indent=2, sort_keys=True) + "\n")
        for name, entry in candidate["tools"].items():
            if entry != lock["tools"][name]:
                before = lock["tools"][name]["version"]
                after = entry["version"]
                change = f"{before} -> {after}" if before != after else f"{after} (updated build metadata)"
                print(f"{name}: {change}")
    except (KeyError, OSError, TypeError, ValueError) as error:
        parser.exit(1, f"version resolution failed: {error}\n")


if __name__ == "__main__":
    main()
