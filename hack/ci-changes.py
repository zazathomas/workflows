#!/usr/bin/env python3
"""Classify pull-request file changes into CI job flags.

Non-pull-request events (pushes to main, nightly schedules, manual runs) and
unrecognized paths fail safe to running every check so nothing can silently
bypass verification.
"""

import argparse
import pathlib
import subprocess
import sys

ALL_FLAGS: tuple[str, ...] = ("server", "ui", "contract", "runner", "image")

NON_CODE_FILES = {
    ".gitattributes",
    ".gitignore",
    ".golangci.yml",
    "LICENSE",
}

NON_CODE_PREFIXES = (
    ".playwright-cli/",
    "config/",
    "deploy/",
    "docs/",
    "examples/",
)

CONTRACT_FILES = {
    "hack/compatibility-matrix.py",
    "hack/fetch-upstream-versions.py",
    "hack/upstream-versions.json",
    "hack/verify-upstream-contract.py",
}

RUNNER_HACK_FILES = {
    "hack/conformance-runner-version.sh",
    "hack/conformance-broker-profiles.sh",
    "hack/test-runner-dind.sh",
}

# Fork contract fixtures and the checks that read them are fork-owned. They go
# to the Go server checks and never request the upstream contract lane, which
# reads pinned upstream releases and must stay independent of fork fixtures.
FORK_CONTRACT_PREFIX = "hack/fork-contracts/"

# The Phase 4 pair and recovery harnesses compile the server, broker and runner
# from this tree, so they run with the server checks.
FORK_HARNESS_FILES = {
    "hack/phase4-pairs.sh",
    "hack/phase4-recovery.sh",
}
FORK_HARNESS_PREFIXES = (
    "hack/phase4-pairs/",
    "hack/phase4-recovery/",
)

IMAGE_HACK_FILES = {
    "hack/nsswitch.conf",
    "hack/ssh_known_hosts",
}


def all_enabled() -> dict[str, bool]:
    return dict.fromkeys(ALL_FLAGS, True)


def is_non_code(path):
    return (
        path in NON_CODE_FILES
        or path.endswith(".md")
        or path.startswith(NON_CODE_PREFIXES)
    )


def classify_file(path: str) -> set[str]:
    """Return the set of CI flags triggered by a single repo-relative path."""
    path = path.lstrip("./")
    if not path:
        return set()
    if is_non_code(path):
        return set()

    if path.startswith(".github/workflows/") or path == "Makefile":
        return set(ALL_FLAGS)
    if path in ("go.mod", "go.sum"):
        return {"server", "contract", "runner", "image"}
    if path == ".dockerignore":
        return {"server", "runner", "image"}
    if path == "Dockerfile":
        return {"server", "ui", "image"}
    if path == "Dockerfile.runner":
        return {"runner"}
    if path == "Dockerfile.runner-broker":
        return {"server", "runner"}
    if path == "version.go":
        return {"server", "runner", "image"}

    if path.startswith("api/"):
        return {"server", "ui", "contract", "image"}
    if path == "ui/embed.go":
        return {"server", "ui", "image"}
    if path.startswith("ui/"):
        return {"ui", "image"}

    if path in ("hack/tests/ci-workflows.test.js", "hack/tests/release-gates.test.js"):
        return {"ui"}
    if path in ("hack/verify-release-image.sh", "hack/promote-release-index.sh", "hack/promote-server-index.sh"):
        return {"server", "ui"}
    if path in CONTRACT_FILES:
        return {"server", "contract"}
    if path in RUNNER_HACK_FILES:
        return {"server", "runner"}
    if path in IMAGE_HACK_FILES:
        return {"server", "image"}
    if path.startswith(FORK_CONTRACT_PREFIX):
        return {"server"}
    if path in FORK_HARNESS_FILES or path.startswith(FORK_HARNESS_PREFIXES):
        return {"server"}
    if path.startswith("hack/"):
        return {"server"}

    if path.startswith(("cmd/argo-runner/", "cmd/argo-runner-broker/")):
        return {"server", "runner", "image"}
    if path.startswith("cmd/"):
        return {"server", "image"}

    if path.startswith("pkg/apis/"):
        return {"server", "contract", "runner", "image"}
    if path.startswith(("pkg/plugins/", "pkg/runner/", "runner/", "errors/", "util/", "workflow/common/")):
        return {"server", "runner", "image"}
    if path.startswith(("pkg/", "persist/", "server/", "workflow/")):
        return {"server", "image"}

    # Fail safe for any unrecognized file or new top-level directory.
    return set(ALL_FLAGS)


def build_outputs(event_name: str, changed_files: list[str] | None) -> dict[str, bool]:
    if event_name != "pull_request":
        return all_enabled()
    if not changed_files:
        return all_enabled()
    flags: dict[str, bool] = dict.fromkeys(ALL_FLAGS, False)
    for path in changed_files:
        for flag in classify_file(path):
            flags[flag] = True
    return flags


def git_changed_files(repo_root):
    result = subprocess.run(
        ["git", "diff", "--name-only", "HEAD^1", "HEAD"],
        cwd=repo_root,
        capture_output=True,
        text=True,
    )
    if result.returncode != 0:
        return None
    return [line.strip() for line in result.stdout.splitlines() if line.strip()]


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--event-name", required=True)
    parser.add_argument("--git-diff", action="store_true", help="Read changed files from git diff HEAD^1 HEAD")
    parser.add_argument("files", nargs="*", help="Explicit changed file paths (for testing)")
    args = parser.parse_args()

    if args.event_name != "pull_request":
        outputs = all_enabled()
    elif args.git_diff:
        root = pathlib.Path(__file__).resolve().parent.parent
        files = git_changed_files(root)
        outputs = build_outputs(args.event_name, files)
    else:
        outputs = build_outputs(args.event_name, args.files)

    for flag in ALL_FLAGS:
        print(f"{flag}={'true' if outputs[flag] else 'false'}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
