#!/usr/bin/env python3
"""Unit tests for PR change classification (hack/ci-changes.py)."""

import importlib.util
import pathlib
import subprocess
import sys
import unittest

ROOT = pathlib.Path(__file__).resolve().parent.parent.parent
SCRIPT = ROOT / "hack" / "ci-changes.py"
SPEC = importlib.util.spec_from_file_location("ci_changes", SCRIPT)
assert SPEC is not None and SPEC.loader is not None
ci_changes = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(ci_changes)


class CiChangesTest(unittest.TestCase):
    def test_non_pull_request_events_run_everything(self):
        for event in ("push", "schedule", "workflow_dispatch"):
            with self.subTest(event=event):
                self.assertEqual(
                    ci_changes.build_outputs(event, ["README.md"]),
                    {"server": True, "ui": True, "contract": True, "runner": True, "image": True},
                )

    def test_empty_or_missing_diff_fails_safe_to_all_true(self):
        for files in (None, []):
            with self.subTest(files=files):
                self.assertEqual(
                    ci_changes.build_outputs("pull_request", files),
                    {"server": True, "ui": True, "contract": True, "runner": True, "image": True},
                )

    def test_docs_only_pr_skips_heavy_jobs(self):
        self.assertEqual(
            ci_changes.build_outputs("pull_request", ["README.md", "docs/compatibility.md", "ui/DESIGN.md"]),
            {"server": False, "ui": False, "contract": False, "runner": False, "image": False},
        )

    def test_ui_only_pr_runs_ui_and_image_only(self):
        self.assertEqual(
            ci_changes.build_outputs("pull_request", ["ui/src/dashboard/dashboard.tsx", "ui/yarn.lock"]),
            {"server": False, "ui": True, "contract": False, "runner": False, "image": True},
        )

    def test_ui_embed_go_triggers_server_as_well(self):
        self.assertEqual(
            ci_changes.build_outputs("pull_request", ["ui/embed.go"]),
            {"server": True, "ui": True, "contract": False, "runner": False, "image": True},
        )

    def test_server_only_pr_skips_ui_contract_and_runner(self):
        self.assertEqual(
            ci_changes.build_outputs("pull_request", ["server/workflow/workflow_server.go"]),
            {"server": True, "ui": False, "contract": False, "runner": False, "image": True},
        )

    def test_runner_pr_runs_runner_server_and_image(self):
        self.assertEqual(
            ci_changes.build_outputs("pull_request", ["runner/executor.go"]),
            {"server": True, "ui": False, "contract": False, "runner": True, "image": True},
        )

    def test_dependency_and_workflow_changes_trigger_security_and_contract_gates(self):
        self.assertEqual(
            ci_changes.build_outputs("pull_request", ["go.mod"]),
            {"server": True, "ui": False, "contract": True, "runner": True, "image": True},
        )
        self.assertEqual(
            ci_changes.build_outputs("pull_request", [".github/workflows/ci-build.yaml"]),
            {"server": True, "ui": True, "contract": True, "runner": True, "image": True},
        )

    def test_workflow_test_change_triggers_ui(self):
        self.assertEqual(
            ci_changes.build_outputs("pull_request", ["hack/tests/ci-workflows.test.js"]),
            {"server": False, "ui": True, "contract": False, "runner": False, "image": False},
        )

    def test_release_gate_changes_run_node_tests(self):
        for path in (
            "hack/tests/release-gates.test.js",
            "hack/verify-release-image.sh",
            "hack/promote-release-index.sh",
            "hack/promote-server-index.sh",
        ):
            with self.subTest(path=path):
                self.assertTrue(ci_changes.build_outputs("pull_request", [path])["ui"])

    def test_fork_contract_changes_run_server_checks_only(self):
        # Fork fixtures and their checks are fork-owned. They must never fetch
        # or compare a pinned upstream release, so the contract flag stays off.
        for path in (
            "hack/fork-contracts/v1/parameter-options.json",
            "hack/fork-contracts/v1/runner-worker.json",
            "hack/fork-contracts/baseline/v1.json",
            "hack/fork-contracts/forkcontracts.go",
            "hack/fork-contracts/forkcontracts_test.go",
            "hack/fork-contracts/route_registration_test.go",
        ):
            with self.subTest(path=path):
                self.assertEqual(
                    ci_changes.build_outputs("pull_request", [path]),
                    {"server": True, "ui": False, "contract": False, "runner": False, "image": False},
                )

    def test_fork_harness_changes_run_server_checks_only(self):
        # The pair and recovery harnesses compile the current tree.
        for path in (
            "hack/phase4-pairs.sh",
            "hack/phase4-pairs/broker.go",
            "hack/phase4-recovery.sh",
        ):
            with self.subTest(path=path):
                self.assertEqual(
                    ci_changes.build_outputs("pull_request", [path]),
                    {"server": True, "ui": False, "contract": False, "runner": False, "image": False},
                )

    def test_upstream_contract_data_still_requests_the_contract_lane(self):
        # The upstream lane stays separate from fork fixtures.
        for path in ("hack/upstream-versions.json", "hack/verify-upstream-contract.py"):
            with self.subTest(path=path):
                self.assertEqual(
                    ci_changes.build_outputs("pull_request", [path]),
                    {"server": True, "ui": False, "contract": True, "runner": False, "image": False},
                )

    def test_unrecognized_path_fails_safe_to_all_true(self):
        self.assertEqual(
            ci_changes.build_outputs("pull_request", ["new-subsystem/main.go"]),
            {"server": True, "ui": True, "contract": True, "runner": True, "image": True},
        )

    def test_cli_emits_github_output_lines(self):
        result = subprocess.run(
            [sys.executable, str(SCRIPT), "--event-name", "pull_request", "ui/src/app.tsx"],
            check=True,
            capture_output=True,
            text=True,
        )
        outputs = dict(line.split("=", 1) for line in result.stdout.splitlines())
        self.assertEqual(
            outputs,
            {"server": "false", "ui": "true", "contract": "false", "runner": "false", "image": "true"},
        )

    def test_cli_fails_without_an_event_name(self):
        result = subprocess.run(
            [sys.executable, str(SCRIPT), "ui/src/app.tsx"],
            capture_output=True,
            text=True,
        )
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("--event-name", result.stderr)


if __name__ == "__main__":
    unittest.main()
