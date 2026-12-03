import datetime as dt
import json
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

import update_versions as resolver

NOW = dt.datetime(2026, 11, 26, 12, tzinfo=resolver.UTC)


class SelectionTest(unittest.TestCase):
    def test_selection(self):
        def record(version, date):
            return resolver.release(version, date, "fixture", "fixture")

        releases = [
            record("24.9.0", "2026-11-01T00:00:00Z"),
            record("24.10.0", "2026-11-19T12:00:00Z"),
            record("24.10.1", "2026-11-19T12:00:00.001Z"),
            record("24.11.0", "2026-11-25T00:00:00Z"),
            record("24.13.0", "2026-11-27T00:00:00Z"),
            record("24.14.0", None),
            record("24.15.0", "invalid"),
            record("24.16.0-rc.1", "2026-11-01T00:00:00Z"),
            record("24.17.0", "2026-11-19"),
            record("25.0.0", "2026-11-01T00:00:00Z"),
        ]
        cases = [
            ({}, 7, {}, None, "24.10.0"),
            ({"maximum_version": "24.9.9"}, 7, {}, None, "24.9.0"),
            ({"minimum_version": "24.11.0"}, 7, {}, None, None),
            ({}, 14, {}, None, "24.9.0"),
            ({}, 7, {"24.11.0": "CVE reason", "24.13.0": "future", "24.14.0": "undated"}, None, "24.11.0"),
            ({}, 7, {}, {"version": "24.10.0"}, None),
            ({}, 7, {}, {"version": "24.12.0"}, None),
        ]
        for constraints, age, exceptions, current, expected in cases:
            with self.subTest(constraints=constraints, age=age, exceptions=exceptions, current=current):
                rule = dict(major=24, **constraints)
                result = resolver.choose(releases, current, rule, age, exceptions, NOW)
                self.assertEqual(result and result["version"], expected)
                self.assertEqual(result, resolver.choose(reversed(releases), current, rule, age, exceptions, NOW))
                if result and expected in exceptions:
                    self.assertEqual(result["security_exception"], exceptions[expected])

    def test_manual_and_fixed_need_no_network(self):
        policy = self.policy({
            "pinned": {"mode": "fixed", "version": "1.0.0"},
            "apt": {"mode": "manual"},
        })
        lock = {"schema": 1, "tools": {"pinned": {"version": "1.0.0"}, "apt": {}}}
        self.assertEqual(resolver.resolve(policy, lock, NOW, lambda _: self.fail("unexpected fetch")), lock)
        policy["tools"]["pinned"]["version"] = "1.1.0"
        with self.assertRaisesRegex(ValueError, "fixed lock entry"):
            resolver.resolve(policy, lock, NOW, lambda _: self.fail("unexpected fetch"))

    def test_error_leaves_lock_and_candidate_untouched(self):
        policy = self.policy({"node": {"mode": "auto", "source": "node"}})
        lock = {"schema": 1, "tools": {"node": {"version": "24.0.0"}}}
        with tempfile.TemporaryDirectory() as directory:
            repo = Path(directory)
            (repo / "update-policy.json").write_text(json.dumps(policy))
            lock_path = repo / "versions.lock.json"
            original_lock = json.dumps(lock)
            lock_path.write_text(original_lock)
            candidate = repo / "candidate.json"
            for error in (TimeoutError("timed out"), ValueError("invalid JSON")):
                with patch.object(resolver, "REPO", repo), patch("sys.argv", [
                    "update_versions.py", "--as-of", NOW.isoformat(), "--output", str(candidate),
                ]), patch.object(resolver, "resolve", side_effect=error):
                    with self.assertRaises(SystemExit) as result:
                        resolver.main()
                    self.assertEqual(result.exception.code, 1)
                self.assertEqual(lock_path.read_text(), original_lock)
                self.assertFalse(candidate.exists())

        def dead_source(_):
            raise TimeoutError("timed out")

        with self.assertRaisesRegex(ValueError, "node: timed out"):
            resolver.resolve(policy, lock, NOW, dead_source)
        self.assertEqual(lock["tools"]["node"]["version"], "24.0.0")

    def test_yanked_pypi_and_deprecated_npm(self):
        file = {"filename": "hf-1.0.0-py3-none-any.whl", "yanked": True}
        metadata = {"releases": {"1.0.0": [file]}}
        self.assertEqual(list(resolver.pypi_versions("hf", lambda _: json.dumps(metadata))), [])
        metadata = {
            "dist-tags": {"latest": "1.0.0"},
            "versions": {"1.0.0": {"deprecated": "use a newer version"}, "1.1.0": {}},
            "time": {"1.0.0": "2026-11-01T00:00:00Z", "1.1.0": "2026-11-01T00:00:00Z"},
        }
        self.assertEqual(list(resolver.npm_versions("pi", lambda _: json.dumps(metadata))), [])

    def test_selected_github_release_requires_both_archives(self):
        policy = self.policy({"mise": {
            "mode": "auto", "source": "github", "package": "example/mise", "tag_prefix": "v",
            "assets": {"amd64": "x64", "arm64": "arm64"},
        }})
        lock = {"schema": 1, "tools": {"mise": {"version": "1.0.0"}}}
        record = {
            "tag_name": "v1.1.0", "draft": False, "prerelease": False,
            "published_at": "2026-11-01T00:00:00Z", "html_url": "https://example.com",
            "assets": [{
                "name": "x64", "digest": "sha256:" + "a" * 64,
                "browser_download_url": "https://github.com/example/mise/releases/download/v1.1.0/x64",
            }],
        }
        with self.assertRaisesRegex(ValueError, "missing official SHA-256"):
            resolver.resolve(policy, lock, NOW, lambda _: json.dumps([record]))
        record["prerelease"] = True
        self.assertEqual(resolver.resolve(policy, lock, NOW, lambda _: json.dumps([record])), lock)

    @staticmethod
    def policy(tools):
        return {"schema": 1, "channel": "stable", "minimum_age_days": 7,
                "security_exceptions": {}, "tools": tools}


if __name__ == "__main__":
    unittest.main()
