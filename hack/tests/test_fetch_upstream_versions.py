#!/usr/bin/env python3
"""Unit tests for batched upstream tag fetching (hack/fetch-upstream-versions.py)."""

import importlib.util
import pathlib
import subprocess
import unittest
from unittest import mock

ROOT = pathlib.Path(__file__).resolve().parent.parent.parent
SCRIPT = ROOT / "hack" / "fetch-upstream-versions.py"
SPEC = importlib.util.spec_from_file_location("fetch_upstream_versions", SCRIPT)
assert SPEC is not None and SPEC.loader is not None
fetch_upstream = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(fetch_upstream)


class FetchUpstreamVersionsTest(unittest.TestCase):
    def test_fetches_all_missing_tags_in_one_git_call(self):
        registry_json = '{"versions":[{"tag":"v4.1.0"},{"tag":"v4.1.1"},{"tag":"v4.1.2"}]}'
        calls = []

        def fake_run(cmd, **_kwargs):
            calls.append(cmd)
            if cmd[:3] == ["git", "rev-parse", "--verify"]:
                # Pretend v4.1.1 is already present locally.
                rc = 0 if cmd[-1] == "refs/tags/v4.1.1" else 1
                return subprocess.CompletedProcess(cmd, rc, "", "")
            return subprocess.CompletedProcess(cmd, 0, "", "")

        with (
            mock.patch.object(pathlib.Path, "read_text", return_value=registry_json),
            mock.patch.object(subprocess, "run", side_effect=fake_run),
        ):
            self.assertEqual(fetch_upstream.main(), 0)

        fetch_calls = [cmd for cmd in calls if cmd[:2] == ["git", "fetch"]]
        self.assertEqual(len(fetch_calls), 1)
        self.assertEqual(
            fetch_calls[0],
            [
                "git",
                "fetch",
                "--no-tags",
                "--depth=1",
                fetch_upstream.UPSTREAM_REPOSITORY,
                "refs/tags/v4.1.0:refs/tags/v4.1.0",
                "refs/tags/v4.1.2:refs/tags/v4.1.2",
            ],
        )

    def test_skips_fetch_when_all_tags_exist(self):
        registry_json = '{"versions":[{"tag":"v4.1.0"}]}'
        calls = []

        def fake_run(cmd, **_kwargs):
            calls.append(cmd)
            return subprocess.CompletedProcess(cmd, 0, "", "")

        with (
            mock.patch.object(pathlib.Path, "read_text", return_value=registry_json),
            mock.patch.object(subprocess, "run", side_effect=fake_run),
        ):
            self.assertEqual(fetch_upstream.main(), 0)

        self.assertFalse(any(cmd[:2] == ["git", "fetch"] for cmd in calls))


if __name__ == "__main__":
    unittest.main()
