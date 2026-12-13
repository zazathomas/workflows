# Runner version skew

This page records what the current and previous fork peers actually exchange, and how to upgrade or roll back between them.
It is evidence for item 4.3's current/previous peer tests, not a general support statement.
`sh hack/phase4-pairs.sh` produces the evidence; the tables below describe exactly what it covers.

## Tested revisions

| Role | Revision | How it is built |
| --- | --- | --- |
| Current peer | The worktree commit the script prints (`git rev-parse HEAD`) | Compiled from the mounted current source |
| Previous peer | `3dc589d07bc87e93a0f83e7275ebd7e64cadf82d` (fork 4.1.7) | `git archive` of the pinned fork commit, with the same harness source copied in |

The previous peer is the fork revision, not upstream `v4.1.7`.
The script refuses to run when the pinned commit is missing from the local git history or when the previous revision equals the current one.
It resolves `PHASE4_PREVIOUS_REV` to the full commit and rejects `HEAD` or any alias that resolves to the current revision.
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

Each runner lane also rotates its key, checks a synthetic injected credential, downloads an input, appends a log, uploads an output, and verifies the stored artifact, logs and result.
The matching server peer drains, resumes and revokes that worker.
A direct broker check verifies the log response and distinguishes current attempt history and retry request validation from the previous release's 404 responses.
The retry check uses an empty request and never grants an execution.
The server read-back checks the workflow UID, name, namespace, node and `queued` state of the job the broker accepted.
Each scenario uses a separate PostgreSQL schema in one disposable database, and the schema, database and containers are removed on exit.

## Routed process drill

After the eight combinations, two current broker processes and two current fleet handler processes use a shared disposable database and stable loopback TCP forwarding addresses.
The drill kills the preferred broker and handler after claim, renews the worker lease and completes the job through the unchanged addresses, checks a fresh fleet read and verifies the persisted result within 60 seconds.
The forwarder retries connections only and does not replay writes. This does not measure cluster scheduling, DNS, or a database primary failover.
The separate Kind broker profile lane scales the standard deployment to two pods and tests a TLS client in the builds namespace through the Service before and after deleting one pod.
The pair report at `dist/phase4/pairs.json` records both revisions, tree state, digests, images, timing and each combination. CI uploads `phase4-pairs`.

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
  This lane decodes only `namespace`, `pool`, `concurrency`, worker entries and the active-job identity and state; it does not verify scheduling, effective capacity or queue-age fallback.
- The current broker adds tables and columns to its PostgreSQL schema.
  Each scenario migrates its own empty schema, so this lane does not test a migration over data written by the other revision.
  Do not infer that a broker rollback is safe from this lane.

## Upgrade order

Both intermediate states were verified for the operations above: a previous server reads a current broker, and a current server reads a previous broker.
The runner likewise enrolls, claims and completes against either broker revision.
Use this order so every intermediate state is one of the tested rows:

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

Roll back in reverse, and treat the broker database and the protected pool's token scopes as constraints.

1. Drain runners before returning to a previous runner image; the lane does not test an in-flight lease during rollback.
2. Roll the server back and remove `mode` from every broker entry, because the previous parser rejects the field.
3. Do not grant `update` on `workflowtasksets` or `secrets` merely to make the fleet page work again.
   Use only legacy grants that were preapproved before the upgrade; otherwise disable the Runner Fleet page on the rolled-back server.
4. In a protected pool, do not return to legacy identity.
   The previous server cannot express `mode`, so either keep the current server there, disable fleet access, or give the previous server a broker token scoped to reads only (`fleet:read`, `logs:read`, `credentials:read`).
   When `writeToken` is omitted, the previous server sends that read token for changes too, and the broker's scopes reject the write.
   If the pool needs writes, configure a separate scoped `writeToken`; never widen the read token or reuse the legacy identity for that pool.
5. Roll the broker back only when you have a verified backup or a migration check for the schema the current broker created.
   This lane does not exercise that direction.
6. Keep the controller and executor on a release that the restored server supports, as [the release guide](release.md) describes.

## Not covered

Do not infer these from a passing lane:

- Credential administration, join-token management, UI log streaming or attempt history through the server.
- Actual mixed-version manual retry grants, provider outages or rolling worker metadata changes.
- Cross-version failover, populated schema rollback or database disaster recovery.
- A live Kubernetes API server, real RBAC, SSO, workload identity, or a real controller/plugin sidecar.
- UI, gRPC or end-user CLI compatibility.
- Browser, Windows, or a different CPU architecture from the machine that runs the script.
- Upstream Argo compatibility.
  That stays with `make compatibility`, `hack/upstream-versions.json` and `hack/verify-upstream-contract.py`, independent of these fork peers.

The matrix establishes only the operations listed above.
Other fork surfaces and the full seven-surface contract inventory are outside this lane.
Re-run the lane whenever either peer revision changes, and publish the tested revisions with the result; a green run for one pair is not a compatibility window.
