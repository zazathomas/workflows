#!/usr/bin/env python3
"""Minimal-maintenance upstream sync using a filtered 3-way merge branch.

Instead of merging the full upstream argoproj/argo-workflows repository (which
has no shared ancestry with this trimmed fork and would conflict on thousands of
stripped controller/executor/UI files), this tool builds a filtered Git tree
containing ONLY the upstream paths listed in hack/upstream-sync-paths.txt.

Workflow:
  1. One-time bootstrap (already done on this repo):
       python3 hack/sync-upstream.py --bootstrap v4.1.6 --record-merge-base
  2. Sync to a newer upstream release (e.g. v4.1.7 or --latest):
       python3 hack/sync-upstream.py --sync v4.1.7
     - Fetches the upstream tag (shallow).
     - Commits the filtered tree onto the local `upstream-sync` branch (parented
       on the previous `upstream-sync` commit, giving Git an exact 3-way base).
     - Merges `upstream-sync` into a new branch `sync/upstream-<tag>` from HEAD,
       leaving fork-only files untouched and cleanly fast-forwarding untouched
       upstream Go/API/model files.
     - Summarizes upstream `ui/src/` commits (outside `ui/src/shared/models`)
       so UI bugfixes can be cherry-picked selectively without styling churn.
"""

from __future__ import annotations

import argparse
import json
import os
import pathlib
import re
import subprocess
import sys
import tempfile
import urllib.request

ROOT = pathlib.Path(__file__).resolve().parent.parent
PATHS_FILE = ROOT / "hack" / "upstream-sync-paths.txt"
REGISTRY_FILE = ROOT / "hack" / "upstream-versions.json"
UPSTREAM_URL = "https://github.com/argoproj/argo-workflows.git"
UPSTREAM_RELEASES_API = "https://api.github.com/repos/argoproj/argo-workflows/releases/latest"
SYNC_BRANCH = "upstream-sync"
TRAILER_KEY = "Upstream-Sync-Tag"
TAG_RE = re.compile(r"^v(\d+)\.(\d+)\.(\d+)$")


def run_git(
    args: list[str],
    *,
    repo: pathlib.Path = ROOT,
    env: dict[str, str] | None = None,
    input_text: str | None = None,
    check: bool = True,
) -> subprocess.CompletedProcess[str]:
    merged_env = os.environ.copy()
    if env:
        merged_env.update(env)
    return subprocess.run(
        ["git", *args],
        cwd=repo,
        env=merged_env,
        input=input_text,
        text=True,
        capture_output=True,
        check=check,
    )


def parse_path_rules(text: str) -> list[tuple[bool, str]]:
    """Parse include/exclude/re-include rules from upstream-sync-paths.txt."""
    rules: list[tuple[bool, str]] = []
    for raw in text.splitlines():
        line = raw.strip()
        if not line or line.startswith("#"):
            continue
        if line.startswith("!"):
            rules.append((False, line[1:].strip().strip("/")))
        elif line.startswith("+"):
            rules.append((True, line[1:].strip().strip("/")))
        else:
            rules.append((True, line.strip("/")))
    return rules


def matches_prefix(path: str, prefix: str) -> bool:
    return path == prefix or path.startswith(prefix + "/")


def path_included(path: str, rules: list[tuple[bool, str]]) -> bool:
    """Evaluate path against ordered rules (last match wins)."""
    included = False
    for allow, prefix in rules:
        if matches_prefix(path, prefix):
            included = allow
    return included


def version_tuple(tag: str) -> tuple[int, int, int]:
    match = TAG_RE.fullmatch(tag)
    if not match:
        raise ValueError(f"Unsupported upstream tag format: {tag!r} (expected vX.Y.Z)")
    return (int(match.group(1)), int(match.group(2)), int(match.group(3)))


def _github_get_json(api_url: str) -> dict:
    if not api_url.startswith("https://"):
        raise ValueError(f"Refusing non-HTTPS URL: {api_url!r}")
    req = urllib.request.Request(  # noqa: S310
        api_url,
        headers={
            "Accept": "application/vnd.github+json",
            "User-Agent": "workflows-upstream-sync",
        },
    )
    token = os.environ.get("GH_TOKEN") or os.environ.get("GITHUB_TOKEN")
    if token:
        req.add_header("Authorization", f"Bearer {token}")
    try:
        with urllib.request.urlopen(req, timeout=20) as resp:  # noqa: S310
            data = json.loads(resp.read().decode("utf-8"))
    except (OSError, json.JSONDecodeError) as exc:
        raise RuntimeError(f"Failed to fetch JSON from {api_url}: {exc}") from exc
    if not isinstance(data, dict):
        raise RuntimeError(f"Unexpected JSON payload from {api_url}")
    return data


def fetch_latest_release_tag(api_url: str = UPSTREAM_RELEASES_API) -> str:
    data = _github_get_json(api_url)
    tag = str(data.get("tag_name", "")).strip()
    version_tuple(tag)
    return tag


def ref_exists(ref: str, *, repo: pathlib.Path = ROOT) -> bool:
    return run_git(["rev-parse", "--verify", "--quiet", ref], repo=repo, check=False).returncode == 0


def current_synced_commit(branch: str = SYNC_BRANCH, *, repo: pathlib.Path = ROOT) -> tuple[str | None, str | None]:
    """Return (commit_sha, tag) for the latest synced upstream snapshot.

    Prefers local/remote `upstream-sync` branch; falls back to searching HEAD
    history for the most recent `Upstream-Sync-Tag:` trailer commit so CI works
    even on a single-branch clone.
    """
    for candidate in (f"refs/heads/{branch}", f"refs/remotes/origin/{branch}"):
        if ref_exists(candidate, repo=repo):
            sha = run_git(["rev-parse", candidate], repo=repo).stdout.strip()
            tag = extract_sync_tag(sha, repo=repo)
            return sha, tag

    log = run_git(
        ["log", "--grep", f"^{TRAILER_KEY}: ", "-n", "1", "--format=%H"],
        repo=repo,
        check=False,
    )
    sha = log.stdout.strip()
    if sha:
        return sha, extract_sync_tag(sha, repo=repo)
    return None, None


def extract_sync_tag(commit: str, *, repo: pathlib.Path = ROOT) -> str | None:
    body = run_git(["show", "-s", "--format=%B", commit], repo=repo).stdout
    for line in body.splitlines():
        if line.startswith(f"{TRAILER_KEY}:"):
            return line.split(":", 1)[1].strip()
    return None


def fetch_upstream_tag(tag: str, *, upstream_url: str = UPSTREAM_URL, repo: pathlib.Path = ROOT) -> str:
    if not ref_exists(f"refs/tags/{tag}", repo=repo):
        run_git(
            ["fetch", "--no-tags", "--depth=1", upstream_url, f"refs/tags/{tag}:refs/tags/{tag}"],
            repo=repo,
        )
    return run_git(["rev-parse", f"refs/tags/{tag}^{{commit}}"], repo=repo).stdout.strip()


def build_filtered_tree(
    tag_or_ref: str,
    rules: list[tuple[bool, str]],
    *,
    repo: pathlib.Path = ROOT,
) -> tuple[str, int]:
    """Build a Git tree object containing only rule-matched paths from tag_or_ref."""
    ls = run_git(["ls-tree", "-r", "-z", tag_or_ref], repo=repo)
    entries: list[str] = []
    for raw in ls.stdout.split("\0"):
        if not raw:
            continue
        meta, path = raw.split("\t", 1)
        if not path_included(path, rules):
            continue
        mode, obj_type, sha = meta.split(" ")
        if obj_type != "blob":
            continue
        entries.append(f"{mode} {sha}\t{path}\n")

    if not entries:
        raise RuntimeError(f"Filtered tree for {tag_or_ref} is empty; check {PATHS_FILE}")

    with tempfile.TemporaryDirectory(prefix="upstream-sync-idx-") as tmpdir:
        index_path = os.path.join(tmpdir, "index")
        idx_env = {"GIT_INDEX_FILE": index_path}
        run_git(["update-index", "--index-info"], repo=repo, env=idx_env, input_text="".join(entries))
        tree_sha = run_git(["write-tree"], repo=repo, env=idx_env).stdout.strip()
    return tree_sha, len(entries)


def commit_filtered_snapshot(
    tag: str,
    upstream_sha: str,
    tree_sha: str,
    parent_sha: str | None,
    *,
    branch: str = SYNC_BRANCH,
    repo: pathlib.Path = ROOT,
) -> str:
    """Create a commit on `branch` for the filtered tree and return its SHA."""
    author_name = run_git(["show", "-s", "--format=%an", upstream_sha], repo=repo).stdout.strip() or "upstream-sync"
    author_email = run_git(["show", "-s", "--format=%ae", upstream_sha], repo=repo).stdout.strip() or "upstream-sync@local"
    author_date = run_git(["show", "-s", "--format=%aI", upstream_sha], repo=repo).stdout.strip()

    message = (
        f"upstream: filtered snapshot {tag}\n\n"
        f"{TRAILER_KEY}: {tag}\n"
        f"Upstream-Commit: {upstream_sha}\n"
    )
    cmd = ["commit-tree", tree_sha]
    if parent_sha:
        cmd.extend(["-p", parent_sha])
    env = {
        "GIT_AUTHOR_NAME": author_name,
        "GIT_AUTHOR_EMAIL": author_email,
        "GIT_AUTHOR_DATE": author_date,
        "GIT_COMMITTER_NAME": "workflows-upstream-sync",
        "GIT_COMMITTER_EMAIL": "workflows-upstream-sync@users.noreply.github.com",
        "GIT_COMMITTER_DATE": author_date,
    }
    commit_sha = run_git(cmd, repo=repo, env=env, input_text=message).stdout.strip()
    run_git(["update-ref", f"refs/heads/{branch}", commit_sha], repo=repo)
    return commit_sha


def list_upstream_ui_changes(
    old_tag: str | None,
    new_tag: str,
    *,
    repo: pathlib.Path = ROOT,
) -> list[str]:
    """Return upstream ui/src/ commits (excluding auto-synced models) between tags."""
    if not old_tag or old_tag == new_tag:
        return []
    res = run_git(
        [
            "log",
            "--oneline",
            f"{old_tag}..{new_tag}",
            "--",
            "ui/src",
            ":(exclude)ui/src/shared/models",
        ],
        repo=repo,
        check=False,
    )
    if res.returncode == 0 and res.stdout.strip():
        return [line.strip() for line in res.stdout.splitlines() if line.strip()]

    compare_url = f"https://api.github.com/repos/argoproj/argo-workflows/compare/{old_tag}...{new_tag}"
    try:
        data = _github_get_json(compare_url)
        changed_ui = [
            f["filename"]
            for f in data.get("files", [])
            if f.get("filename", "").startswith("ui/src/")
            and not f.get("filename", "").startswith("ui/src/shared/models/")
        ]
        if not changed_ui:
            return []
        commits = [
            f"{c['sha'][:8]} {c['commit']['message'].splitlines()[0]}"
            for c in data.get("commits", [])
            if "ui" in c["commit"]["message"].lower() or len(data.get("commits", [])) <= 30
        ]
        if commits:
            return commits + [f"(changed UI files: {len(changed_ui)} outside ui/src/shared/models)"]
        return [f"{len(changed_ui)} file(s) changed under ui/src/ (see compare {old_tag}...{new_tag})"]
    except Exception:
        return []


def list_conflicts(*, repo: pathlib.Path = ROOT) -> list[str]:
    res = run_git(["diff", "--name-only", "--diff-filter=U"], repo=repo, check=False)
    return [line.strip() for line in res.stdout.splitlines() if line.strip()]


def cmd_check_latest(args: argparse.Namespace) -> int:
    _, current_tag = current_synced_commit(args.branch)
    if not current_tag and REGISTRY_FILE.exists():
        try:
            current_tag = json.loads(REGISTRY_FILE.read_text()).get("baseline")
        except (OSError, json.JSONDecodeError):
            current_tag = None
    latest_tag = args.tag or fetch_latest_release_tag()
    up_to_date = bool(current_tag and version_tuple(latest_tag) <= version_tuple(current_tag))
    print(f"current_tag={current_tag or ''}")
    print(f"latest_tag={latest_tag}")
    print(f"up_to_date={'true' if up_to_date else 'false'}")
    return 0


def cmd_bootstrap(args: argparse.Namespace) -> int:
    tag = args.tag
    version_tuple(tag)
    rules = parse_path_rules(PATHS_FILE.read_text())
    upstream_sha = fetch_upstream_tag(tag, upstream_url=args.upstream_url)
    tree_sha, count = build_filtered_tree(tag, rules)
    commit_sha = commit_filtered_snapshot(tag, upstream_sha, tree_sha, None, branch=args.branch)
    print(f"Created {args.branch} at {commit_sha[:12]} ({tag}, {count} tracked files)")

    if args.record_merge_base:
        run_git(
            [
                "merge",
                "-s",
                "ours",
                "--allow-unrelated-histories",
                args.branch,
                "-m",
                f"chore: establish {args.branch} merge base at {tag}",
            ]
        )
        print(f"Recorded {args.branch} ({tag}) as merge base on current branch")
    return 0


def cmd_sync(args: argparse.Namespace) -> int:
    tag = fetch_latest_release_tag() if args.latest else args.tag
    if not tag:
        raise SystemExit("Pass --sync <tag> or --latest")
    version_tuple(tag)

    parent_sha, prev_tag = current_synced_commit(args.branch)
    if not parent_sha:
        raise SystemExit(
            f"No existing {args.branch} branch or {TRAILER_KEY} commit found. "
            "Run --bootstrap <baseline-tag> --record-merge-base first."
        )
    if prev_tag == tag and not args.force:
        print(f"Already synced to {tag} ({parent_sha[:12]}).")
        return 0

    rules = parse_path_rules(PATHS_FILE.read_text())
    upstream_sha = fetch_upstream_tag(tag, upstream_url=args.upstream_url)
    tree_sha, count = build_filtered_tree(tag, rules)
    new_sync_sha = commit_filtered_snapshot(tag, upstream_sha, tree_sha, parent_sha, branch=args.branch)
    print(f"Updated {args.branch}: {prev_tag or '?'} -> {tag} ({new_sync_sha[:12]}, {count} tracked files)")

    if args.no_merge:
        return 0

    sync_pr_branch = args.pr_branch or f"sync/upstream-{tag}"
    run_git(["checkout", "-B", sync_pr_branch])

    merge = run_git(
        ["merge", "--no-edit", "-m", f"chore(upstream): sync {tag} filtered Go/API changes", args.branch],
        check=False,
    )
    conflicts = list_conflicts()
    ui_notes = list_upstream_ui_changes(prev_tag, tag)

    summary_lines = [
        f"## Upstream sync: `{prev_tag or 'unknown'}` -> `{tag}`",
        "",
        f"- Upstream release: https://github.com/argoproj/argo-workflows/releases/tag/{tag}",
        f"- Upstream compare: https://github.com/argoproj/argo-workflows/compare/{prev_tag}...{tag}" if prev_tag else "",
        f"- Filtered sync commit: `{new_sync_sha[:12]}` ({count} tracked files)",
        "",
    ]
    if conflicts:
        summary_lines.append("### Merge conflicts requiring manual resolution")
        summary_lines.extend(f"- [ ] `{path}`" for path in conflicts)
        summary_lines.append("")
    else:
        stat = run_git(["diff", "--stat", "HEAD~1..HEAD"], check=False).stdout.strip()
        summary_lines.append("### Clean 3-way merge")
        summary_lines.append("```")
        summary_lines.append(stat or "(no tracked Go/API changes)")
        summary_lines.append("```")
        summary_lines.append("")

    if ui_notes:
        summary_lines.append("### Upstream `ui/src/` changes (not auto-merged — cherry-pick selectively)")
        summary_lines.extend(f"- {note}" for note in ui_notes[:30])
        summary_lines.append("")
    else:
        summary_lines.append("### Upstream `ui/src/` changes\nNone detected outside `ui/src/shared/models/`.\n")

    summary_lines.extend([
        "### Follow-up checklist",
        f"- [ ] Register `{tag}` in `hack/upstream-versions.json` (and update `baseline` if the API contract changed)",
        "- [ ] Run `make upstream-contract` and review CI results",
        "- [ ] Cherry-pick any desired upstream `ui/src/` fixes listed above",
    ])
    summary = "\n".join(line for line in summary_lines if line is not None) + "\n"

    if args.summary_file:
        pathlib.Path(args.summary_file).write_text(summary)
    print(summary)

    if conflicts:
        if args.commit_conflicts:
            run_git(["add", "-A"])
            run_git(
                [
                    "commit",
                    "--no-verify",
                    "-m",
                    f"chore(upstream): WIP sync {tag} ({len(conflicts)} conflict(s) to resolve)",
                ]
            )
            return 0
        print(f"Merge stopped with {len(conflicts)} conflict(s): {', '.join(conflicts)}", file=sys.stderr)
        return 2
    if merge.returncode != 0:
        print(merge.stderr, file=sys.stderr)
        return merge.returncode
    return 0


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--branch", default=SYNC_BRANCH, help="Filtered upstream sync branch name")
    parser.add_argument("--upstream-url", default=UPSTREAM_URL, help="Upstream git repository URL")
    mode = parser.add_mutually_exclusive_group(required=True)
    mode.add_argument("--bootstrap", dest="bootstrap_tag", metavar="TAG", help="Bootstrap filtered branch at TAG")
    mode.add_argument("--sync", dest="sync_tag", metavar="TAG", help="Sync filtered branch and merge TAG")
    mode.add_argument("--latest", action="store_true", help="Sync to the latest upstream GitHub release")
    mode.add_argument("--check-latest", action="store_true", help="Print current_tag, latest_tag, up_to_date")
    parser.add_argument("--tag", help="Override tag for --check-latest")
    parser.add_argument("--record-merge-base", action="store_true", help="Record -s ours merge base on HEAD")
    parser.add_argument("--no-merge", action="store_true", help="Only update the filtered sync branch")
    parser.add_argument("--pr-branch", help="Target branch name for the merge PR")
    parser.add_argument("--summary-file", help="Write Markdown PR summary to this path")
    parser.add_argument("--commit-conflicts", action="store_true", help="Commit conflict markers onto draft PR branch")
    parser.add_argument("--force", action="store_true", help="Re-run even if already synced to this tag")
    args = parser.parse_args(argv)

    if args.check_latest:
        return cmd_check_latest(args)
    if args.bootstrap_tag:
        args.tag = args.bootstrap_tag
        return cmd_bootstrap(args)
    args.tag = args.sync_tag
    return cmd_sync(args)


if __name__ == "__main__":
    sys.exit(main())
