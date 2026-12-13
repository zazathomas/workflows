# Runner version skew

This page records what the current and previous fork peers actually exchange, and how to upgrade or roll back between them.
It is evidence for item 4.3's current/previous peer tests, not a general support statement.
`sh hack/phase4-pairs.sh` produces the evidence; the tables below describe exactly what it covers.

## Tested revisions

| Role | Revision | How it is built |
| --- | --- | --- |
| Current peer | The worktree commit printed by the script (`f6a8350` at the time of writing) | Compiled from the mounted current source |
| Previous peer | `3dc589d07bc87e93a0f83e7275ebd7e64cadf82d` (fork 4.1.7) | `git archive` of the pinned fork commit, with the same harness source copied in |

The previous peer is the fork revision, not upstream `v4.1.7`.
The script refuses to run when the pinned commit is missing from the local git history or when the previous revision equals the current one.
Each binary links the revision it was built from, and every peer refuses to start when the caller names a different revision.

## What the lane exercises

Two boundaries are tested separately, with the peers running in their own processes:

| Boundary | Real traffic | Controls |
| --- | --- | --- |
| argo-server runner-fleet handler to broker admin API | `GET /v1/admin/fleet` through the handler, decoding the pool, concurrency, workers and queued `ActiveJob` fields | A wrong admin token must surface as an error instead of a healthy snapshot |
| Runner client to broker runner API | Join-token enrollment, signed claim, signed heartbeat, signed completion, then the stored result and worker state read back | An unknown join token must not enroll; an unsigned claim or result must be refused |

The handler uses a fake Kubernetes clientset that allows every `SelfSubjectAccessReview`, so the lane tests wire behavior and not the RBAC decision itself.

## Matrix

`c` is the current revision and `p` is the pinned previous revision.
Every row ran in the lane and passed.

| Server/runner | Broker | Boundary | Result |
| --- | --- | --- | --- |
| c | c | server to broker | Fleet read, queued job decode, auth control |
| c | p | server to broker | Fleet read, queued job decode, auth control |
| p | c | server to broker | Fleet read, queued job decode, auth control |
| p | p | server to broker | Fleet read, queued job decode, auth control |
| c | c | runner to broker | Enroll, claim, heartbeat, completion, persisted result |
| c | p | runner to broker | Enroll, claim, heartbeat, completion, persisted result |
| p | c | runner to broker | Enroll, claim, heartbeat, completion, persisted result |
| p | p | runner to broker | Enroll, claim, heartbeat, completion, persisted result |

The runner read-back checks the phase, message, declared output parameter and claiming worker in the broker database, so a completion the broker silently drops fails the lane.
The server read-back checks the workflow UID, name, namespace, node and `queued` state of the job the broker accepted.
Each scenario uses a separate PostgreSQL schema in one disposable database, and the schema, database and containers are removed on exit.

## Run the lane

```bash
sh hack/phase4-pairs.sh
```

The script needs Docker, a git checkout that contains the pinned fork revision, and no host toolchain.
It runs the current and previous builds and all eight scenarios in the repository's digest-pinned Go image against disposable PostgreSQL `17.4`.
A passing run ends with `phase 4 version pairs passed` and the two revisions.
A failure stops at the first peer that cannot start or the first decoded value that differs from the submission.

Overrides are only for a deliberate rerun:

| Variable | Default | Use |
| --- | --- | --- |
| `PHASE4_PREVIOUS_REV` | `3dc589d07bc87e93a0f83e7275ebd7e64cadf82d` | Test another previous fork revision from the local history |
| `PHASE4_GO_JOBS` | `4` | Reduce compiler parallelism on a small machine |
| `PHASE4_GO_MOD_CACHE` | `workflows-go-mod` | Share or isolate the Go module cache |
| `PHASE4_GO_BUILD_CACHE` | `workflows-go-cache` | Share or isolate the Go build cache |
| `PHASE4_PULL` | `1` | Set to `0` to use images already present locally |

## Deliberate incompatibilities

These differences are intentional and the lane pins the first one.

- The current server accepts `"mode": "read-only"` or `"mode": "managed"` in a broker entry.
  The previous server uses `encoding/json` with `DisallowUnknownFields`, so it rejects the same configuration.
  Remove `mode` before rolling a server back to the previous revision, and keep `writeToken` only if that server should send changes.
- The previous server authorizes the fleet with `update` on `workflowtasksets` and credential writes with `update` on core `secrets`.
  The current server uses the virtual `runnerpools` and `runnercredentials` resources.
  The lane simulates an all-allowed authorizer, so it does not prove that a Role written for one revision works on the other.
- The previous broker's fleet snapshot has no `scheduling` object.
  The current server fills in effective capacity and queue age when the object is absent; the `c` server with the `p` broker row verifies this read path.
- The current broker adds tables and columns to its PostgreSQL schema.
  Each scenario migrates its own empty schema, so this lane does not test a migration over data written by the other revision.
  Do not infer that a broker rollback is safe from this lane.

## Upgrade order

Both intermediate states were verified for the operations above: a previous server reads a current broker, and a current server reads a previous broker.
The runner likewise enrolls, claims and completes against either broker revision.
Use this order so the newest admin fields become available before the server starts asking for them:

1. Back up the broker database and record the current image digests.
2. Upgrade the broker first.
   The previous server's fleet read against the current broker is the `p` server / `c` broker row.
3. Upgrade the server second.
   The current server's fleet read against the previous broker is the `c` server / `p` broker row.
4. Upgrade runners last.
   Both runner/broker mixed rows passed, but an in-flight lease held through a broker restart is not covered here.
5. Verify the fleet page for each pool, enroll one disposable runner, claim one job and check its result before widening the rollout.

If you must perform the server first, the `c` server / `p` broker row covers the fleet read in that order.
Do not describe either order as universally supported: the rows cover only the operations in the matrix.

## Rollback order

Roll back in reverse, and treat the broker database as the constraint.

1. Drain runners before returning to a previous runner image; the lane does not test an in-flight lease during rollback.
2. Roll the server back and remove `mode` from every broker entry.
   Recreate the previous server's `workflowtasksets` and `secrets` permissions if you rely on fleet writes.
3. Roll the broker back only when you have a verified backup or a migration check for the schema the current broker created.
   This lane does not exercise that direction.
4. Keep the controller and executor on a release that the restored server supports, as [the release guide](release.md) describes.

## Not covered

Do not infer these from a passing lane:

- Drain, resume, revoke, credential list/write, or join-token management through the server.
- Remote logs, attempt history, credential injection or retry, worker rotation, or metadata updates.
- Multiple server or broker replicas, concurrent migrations over populated data, database loss, leases, reconnects or backup restore.
- A live Kubernetes API server, real RBAC, SSO, workload identity, or a real controller/plugin sidecar.
- Artifact or log transfer, the UI, gRPC or the CLI.
- Browser, Windows, or a different CPU architecture from the machine that runs the script.
- Upstream Argo compatibility.
  That stays with `make compatibility`, `hack/upstream-versions.json` and `hack/verify-upstream-contract.py`, independent of these fork peers.

The lane covers the fleet read, broker admin fleet read, and worker enrollment/claim/result surfaces only.
Other fork surfaces and the full seven-surface contract inventory are outside this lane.
Re-run the lane whenever either peer revision changes, and publish the tested revisions with the result; a green run for one pair is not a compatibility window.
