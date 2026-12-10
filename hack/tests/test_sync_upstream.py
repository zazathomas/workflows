#!/usr/bin/env python3
"""Unit tests for the filtered upstream-sync tooling (hack/sync-upstream.py)."""

import importlib.util
import pathlib
import subprocess
import tempfile
import unittest

ROOT = pathlib.Path(__file__).resolve().parent.parent.parent
SCRIPT = ROOT / "hack" / "sync-upstream.py"
SPEC = importlib.util.spec_from_file_location("sync_upstream", SCRIPT)
assert SPEC is not None and SPEC.loader is not None
sync_upstream = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(sync_upstream)


def git(repo: pathlib.Path, *args: str) -> str:
    res = subprocess.run(
        ["git", *args],
        cwd=repo,
        check=True,
        text=True,
        capture_output=True,
        env={
            "PATH": "/usr/bin:/bin:/usr/local/bin",
            "GIT_AUTHOR_NAME": "test",
            "GIT_AUTHOR_EMAIL": "test@example.com",
            "GIT_COMMITTER_NAME": "test",
            "GIT_COMMITTER_EMAIL": "test@example.com",
        },
    )
    return res.stdout.strip()


class PathRulesTest(unittest.TestCase):
    def test_manifest_tracks_server_and_models_but_excludes_stripped_packages(self):
        rules = sync_upstream.parse_path_rules(sync_upstream.PATHS_FILE.read_text())
        for path in [
            "server/workflow/workflow_server.go",
            "pkg/apis/workflow/v1alpha1/workflow_types.go",
            "api/openapi-spec/swagger.json",
            "ui/src/shared/models/workflows.ts",
            "workflow/controller/informer/tolerant_workflow_template_informer.go",
            "workflow/validate/validate.go",
            "go.mod",
            "version.go",
        ]:
            with self.subTest(included=path):
                self.assertTrue(sync_upstream.path_included(path, rules))

        for path in [
            "workflow/controller/operator.go",
            "workflow/cron/operator.go",
            "workflow/sync/sync_manager.go",
            "workflow/gccontroller/gc_controller.go",
            "workflow/executor/executor.go",
            "util/archive/archive.go",
            "util/kube/cli/cli.go",
            "cmd/argoexec/main.go",
            "runner/executor.go",
            "ui/src/dashboard/dashboard.tsx",
            "docs/running-locally.md",
            "test/e2e/workflow_test.go",
        ]:
            with self.subTest(excluded=path):
                self.assertFalse(sync_upstream.path_included(path, rules))


class FilteredThreeWayMergeTest(unittest.TestCase):
    def test_bootstrap_and_sync_inherits_upstream_fix_and_preserves_fork_features(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo = pathlib.Path(tmp)
            git(repo, "init", "-b", "main")

            def write_file(rel: str, content: str):
                p = repo / rel
                p.parent.mkdir(parents=True, exist_ok=True)
                p.write_text(content)

            write_file("server/foo.go", 'package server\n\nfunc Upstream() string { return "v1" }\n')
            write_file("workflow/controller/operator.go", "package controller // stripped\n")
            write_file("workflow/controller/informer/inf.go", "package informer // v1\n")
            write_file("ui/src/app.tsx", "// upstream UI v1\n")
            git(repo, "add", "-A")
            git(repo, "commit", "-m", "upstream v4.1.6")
            git(repo, "tag", "v4.1.6")

            write_file("server/foo.go", 'package server\n\nfunc Upstream() string { return "v2-fix" }\n')
            write_file("workflow/controller/operator.go", "package controller // changed upstream\n")
            write_file("workflow/controller/informer/inf.go", "package informer // v2\n")
            write_file("ui/src/app.tsx", "// upstream UI v2 noisy refactor\n")
            git(repo, "add", "-A")
            git(repo, "commit", "-m", "upstream v4.1.7")
            git(repo, "tag", "v4.1.7")

            git(repo, "checkout", "--orphan", "fork")
            git(repo, "rm", "-rf", ".")
            write_file("server/foo.go", 'package server\n\nfunc Upstream() string { return "v1" }\n')
            write_file("server/fork_only.go", "package server\n\nfunc ForkFeature() {}\n")
            write_file("workflow/controller/informer/inf.go", "package informer // v1\n")
            write_file("ui/src/app.tsx", "// custom Curio UI\n")
            git(repo, "add", "-A")
            git(repo, "commit", "-m", "fork initial commit")

            rules = sync_upstream.parse_path_rules(sync_upstream.PATHS_FILE.read_text())

            sha_416 = git(repo, "rev-parse", "v4.1.6^{commit}")
            tree_416, _ = sync_upstream.build_filtered_tree("v4.1.6", rules, repo=repo)
            sync_416 = sync_upstream.commit_filtered_snapshot("v4.1.6", sha_416, tree_416, None, repo=repo)
            git(repo, "merge", "-s", "ours", "--allow-unrelated-histories", "upstream-sync", "-m", "base")

            sha_417 = git(repo, "rev-parse", "v4.1.7^{commit}")
            tree_417, _ = sync_upstream.build_filtered_tree("v4.1.7", rules, repo=repo)
            sync_upstream.commit_filtered_snapshot("v4.1.7", sha_417, tree_417, sync_416, repo=repo)
            git(repo, "merge", "--no-edit", "upstream-sync")

            self.assertIn("v2-fix", (repo / "server/foo.go").read_text())
            self.assertIn("v2", (repo / "workflow/controller/informer/inf.go").read_text())
            self.assertIn("ForkFeature", (repo / "server/fork_only.go").read_text())
            self.assertEqual((repo / "ui/src/app.tsx").read_text(), "// custom Curio UI\n")
            self.assertFalse((repo / "workflow/controller/operator.go").exists())


if __name__ == "__main__":
    unittest.main()
