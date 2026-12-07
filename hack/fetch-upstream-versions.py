#!/usr/bin/env python3
"""Fetch every upstream release listed in hack/upstream-versions.json.

The contract checker reads files from local tags, so CI and local runs need the
registered tags before `make upstream-contract`. Existing tags are skipped.
"""

import json
import os
import pathlib
import subprocess
import sys

ROOT = pathlib.Path(__file__).resolve().parent.parent
REGISTRY = ROOT / "hack" / "upstream-versions.json"
UPSTREAM_REPOSITORY = os.environ.get("UPSTREAM_REPOSITORY", "https://github.com/argoproj/argo-workflows.git")


def missing_tags(versions, repo_root=ROOT):
    missing = []
    for entry in versions:
        tag = entry["tag"]
        existing = subprocess.run(
            ["git", "rev-parse", "--verify", "--quiet", f"refs/tags/{tag}"],
            cwd=repo_root,
            capture_output=True,
            text=True,
        )
        if existing.returncode == 0:
            print(f"{tag} already present")
        else:
            missing.append(tag)
    return missing


def main():
    try:
        registry = json.loads(REGISTRY.read_text())
    except (OSError, json.JSONDecodeError) as error:
        print(f"failed to read {REGISTRY}: {error}", file=sys.stderr)
        return 1
    missing = missing_tags(registry["versions"])
    if not missing:
        return 0
    print(f"fetching {', '.join(missing)}")
    refspecs = [f"refs/tags/{tag}:refs/tags/{tag}" for tag in missing]
    subprocess.run(
        ["git", "fetch", "--no-tags", "--depth=1", UPSTREAM_REPOSITORY, *refspecs],
        cwd=ROOT,
        check=True,
    )
    return 0


if __name__ == "__main__":
    sys.exit(main())
