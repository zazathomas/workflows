# Syncing upstream Argo Workflows releases

This fork ships only the server, CLI, remote runner, broker, and redesigned UI, and it runs against stock upstream Argo Workflows controllers, executors, and CRDs.
You inherit controller and executor fixes by upgrading the upstream Helm chart or manifests in your cluster.
To pull upstream server, shared Go, and generated API improvements into this repository without conflicting on stripped packages or custom UI code, use the filtered `upstream-sync` workflow.

## How it works

The repository has no shared Git ancestry with `argoproj/argo-workflows`.
Instead, [`hack/sync-upstream.py`](../hack/sync-upstream.py) maintains a filtered `upstream-sync` branch whose tree contains only the upstream paths declared in [`hack/upstream-sync-paths.txt`](../hack/upstream-sync-paths.txt):

- **Tracked and 3-way merged:** retained Go packages (`cmd/argo/`, `config/`, `errors/`, `persist/`, `pkg/`, `server/`, `util/`, `workflow/` minus stripped packages, plus `workflow/controller/informer/`), `api/openapi-spec/`, `ui/src/shared/models/`, `go.mod`, `go.sum`, and `version.go`.
- **Excluded (never conflicts):** stripped controller/executor/util packages, fork-only packages (`runner/`, `server/runnerfleet/`, `hack/`, `deploy/`, `docs/`), and custom UI code under `ui/src/` outside `ui/src/shared/models/`.

Each sync creates a new commit on `upstream-sync` parented on the previous synced release snapshot, giving Git an exact 3-way merge base.
Upstream commits under `ui/src/` (outside `ui/src/shared/models/`) are listed in the sync summary so you can cherry-pick bugfixes selectively without importing upstream styling churn.

## Automated sync (recommended)

[`.github/workflows/upstream-sync.yaml`](../.github/workflows/upstream-sync.yaml) runs every Monday at 04:00 UTC and on manual dispatch (**Actions → upstream sync → Run workflow**).

1. The workflow runs `python3 hack/sync-upstream.py --check-latest` and exits cleanly if `main` is already at the latest upstream release.
2. When a newer release exists (for example `v4.1.8`), the workflow creates or updates branch `sync/upstream-v4.1.8`, runs a 3-way merge from the filtered snapshot, and opens a draft PR against `main`.
3. If the merge has conflicts, the workflow commits conflict markers on the draft PR branch and lists each conflicted path in the PR body.

To finish a draft sync PR locally:

```bash
git fetch origin sync/upstream-v4.1.8
git checkout sync/upstream-v4.1.8
```

Resolve any conflicts as described below, register the release, verify tests, push the branch, and mark the PR ready to merge.

## Manual sync step by step

Use this flow when syncing directly from your workstation.

### 1. Check for a newer release

```bash
python3 hack/sync-upstream.py --check-latest
```

This prints `current_tag`, `latest_tag`, and `up_to_date`.

### 2. Run the filtered 3-way merge

```bash
python3 hack/sync-upstream.py --sync v4.1.8
```

You can pass `--latest` instead of an explicit tag.
The script fetches the upstream tag, updates the local `upstream-sync` branch, checks out `sync/upstream-v4.1.8`, merges `upstream-sync`, and prints a summary including any conflicts and upstream `ui/src/` commits.

### 3. Resolve typical conflicts

- **`go.mod` and `go.sum`:** Start from the fork's dependency graph so you keep fork-only dependencies (such as broker/runner modules) and any newer security patches already applied in this fork, then upgrade any newer patch versions introduced by upstream inside the pinned Go container:

  ```bash
  git checkout --ours go.mod go.sum
  docker run --rm --tmpfs /tmp:rw,exec,size=2g \
    -v "$PWD":/src -v argo-review-go-mod:/go/pkg/mod -w /src \
    -e GOCACHE=/tmp/go-cache -e GOFLAGS='-mod=mod -tags=kubernetes_protomessage_one_more_release' \
    golang:1.27.3-alpine3.23 \
    go get golang.org/x/crypto@vX.Y.Z
  ```

- **Generated API files (`pkg/apis/`, `pkg/apiclient/`, `api/openapi-spec/`, `ui/src/shared/models/`):** Never hand-edit these files; if a conflict occurs, take the upstream snapshot with `git checkout --theirs <path>`.
- **Shared Go test files (such as `workflow/validate/validate_test.go` or `workflow/util/merge_test.go`):** Keep both fork tests and new upstream tests, adapting any upstream test that references stripped `test/e2e/` paths or inline constants to local `testdata/` fixtures.

### 4. Review upstream UI changes

Inspect any commit listed under **Upstream `ui/src/` changes** in the sync output:

```bash
gh api repos/argoproj/argo-workflows/commits/<SHA> \
  --jq '.files[] | select(.filename | startswith("ui/")) | "--- " + .filename + "\n" + .patch'
```

Port genuine bugfixes manually into the fork's UI components and ignore upstream layout or SCSS churn.

### 5. Register the release and verify

1. Get the upstream commit, install manifest checksum, and matching Helm chart version:

   ```bash
   git rev-parse 'v4.1.8^{commit}'
   python3 hack/upstream-install.py v4.1.8 --download /tmp/v4.1.8-install.yaml
   helm search repo argo/argo-workflows --versions | awk '$3=="v4.1.8" {print $2; exit}'
   ```

2. Add the new entry to [`hack/upstream-versions.json`](../hack/upstream-versions.json), update `baseline` to `v4.1.8`, and add a row to the table in [`docs/compatibility.md`](compatibility.md).
3. Verify the API contract, tooling tests, Go packages, and binaries inside containers:

   ```bash
   python3 hack/verify-upstream-contract.py --all
   python3 -m unittest discover -s hack/tests
   docker run --rm --tmpfs /tmp:rw,exec,size=2g \
     -v "$PWD":/src -v argo-review-go-mod:/go/pkg/mod -w /src \
     -e GOCACHE=/tmp/go-cache -e GOPROXY=off \
     -e GOFLAGS='-mod=mod -tags=kubernetes_protomessage_one_more_release' \
     golang:1.27.3-alpine3.23 sh -c '
       go build -o /tmp/argo ./cmd/argo &&
       go build -o /tmp/argo-runner ./cmd/argo-runner &&
       go build -o /tmp/argo-runner-broker ./cmd/argo-runner-broker &&
       go test ./server/... ./runner/... ./workflow/... ./util/template/...
     '
   ```

4. If you ported any UI change, run UI lint, unit tests, and Playwright mock E2E tests as described in [`ui/AGENTS.md`](../ui/AGENTS.md).

### 6. Commit, merge, and push

```bash
git add -A
git commit -m "chore(upstream): sync v4.1.8 filtered Go/API changes and register release"
git checkout main
git merge --ff-only sync/upstream-v4.1.8
git branch -d sync/upstream-v4.1.8
git push origin main upstream-sync
```

Pushing `upstream-sync` alongside `main` keeps the branch tip aligned with the latest merged snapshot.
If a sync is merged through a GitHub PR without pushing `upstream-sync`, `hack/sync-upstream.py` still locates the previous base from the `Upstream-Sync-Tag:` trailer in `main` history.

## Updating tracked paths

Edit [`hack/upstream-sync-paths.txt`](../hack/upstream-sync-paths.txt) whenever you strip another upstream package or start tracking an additional upstream path.
Rules are evaluated top to bottom (last match wins): plain lines include a prefix, `!` excludes a subpath, and `+` re-includes a subpath inside an excluded directory.
Run `python3 -m unittest hack/tests/test_sync_upstream.py` after changing the manifest.

## Rollback and security

Do not publish a release tag until the compatibility matrix and kind conformance suites pass for the synced commit.
If a synced release regresses in production, roll back to the previous signed image digest and keep the cluster controller, executor, and CRDs on a version listed in that image's `hack/upstream-versions.json`.
