# Workflow and broker performance baseline

Use the [container harness](../hack/phase1-baseline/) to compare revisions on the same machine.
It runs in Docker with synthetic workflows, an in-memory SQLite store and a disposable PostgreSQL database.
You need no Kubernetes namespace, cluster credentials, broker tokens or live workers.

## Reproduce a run

Run these commands from the repository root with Docker running.
Allow at least six CPUs and 5 GiB of memory for the two containers, plus space for the Go build and module caches.
The first run downloads the images and dependencies.

```bash
bash hack/phase1-baseline/run.sh smoke dist/phase1-smoke
bash hack/phase1-baseline/check.sh
bash hack/phase1-baseline/run.sh compare hack/phase2-baseline/results/smoke dist/phase1-smoke
bash hack/phase1-baseline/run.sh full dist/phase1-full
bash hack/phase1-baseline/run.sh compare hack/phase2-baseline/results/full dist/phase1-full
```

Use a separate output directory under `dist/` for each revision so `compare` can see both through the read-only repository mount.
Without an output directory, the harness deletes temporary results on exit.
It removes its private network and database after each run.
The Go caches persist in named volumes.
See [environment variables](environment-variables.md#test-and-build-scripts) for limits and overrides.

The [CI workflow](../.github/workflows/phase1-baseline.yaml) runs the 100-item smoke profile on relevant pull requests.
The Monday schedule and manual dispatch run the full profile with 100, 1,000 and 10,000 retained workflows or broker jobs.
Download `phase1-<profile>-<run-id>` for the three reports and comparison log.

CI compares against the [Phase 2 reference](phase2-verification.md#remediation-reference), which adds compact, exact-total and cursor workloads.
Keep the original Phase 1 files for comparisons of shared workloads; they lack the newer workloads and cannot pass `--require-comparable` against current runs.

## Reference run

The [full reports](../hack/phase1-baseline/results/full/) and [smoke reports](../hack/phase1-baseline/results/smoke/) cover commit `26e4367` on Linux arm64 with seed `20261212`.
The Go 1.27.3 container had 4 CPUs and 4 GiB, and PostgreSQL 17.4 had 2 CPUs and 1 GiB with temporary storage in memory.
The reports include image digests, PostgreSQL settings, fixture sizes and hashes, concurrency, warmups, repetitions and a source digest.
The full run passed 177 checks across 99 workload configurations.

These are selected latencies in milliseconds at 10,000 items, not service-level objectives.

| Operation | p50 | p95 | p99 | Standard deviation |
| --- | ---: | ---: | ---: | ---: |
| First 100 workflows, full fields, no offloads | 16.43 | 18.51 | 19.95 | 1.22 |
| First 100 workflows, 64-node offloads | 194.53 | 223.03 | 240.31 | 16.40 |
| Deep page of 100, 64-node offloads | 196.54 | 234.15 | 249.99 | 18.63 |
| Job reject check, 5% active | 40.85 | 68.12 | 73.54 | 12.38 |
| Job replace, 5% active | 104.55 | 114.32 | 117.72 | 12.09 |
| List and watch, current version, one client | 109.87 | 137.93 | 137.93 | 10.08 |
| List and watch, five missed events, four clients | 228.28 | 367.24 | 451.55 | 73.32 |
| Claim and complete, four workers, 5% leased | 5.62 | 17.53 | 317.54 | 43.42 |

The two cluster-wide pages with 64-node offloads each decoded 2,000 offload rows for 100 returned workflows.
The harness exercises the server’s hydration path with an in-memory offload repository, so this measures decoding and selection without a production SQL round trip.
Job and watch tests use a simulated Kubernetes client.
The current-version case opened zero native watches per client and the gap case opened one per client.
The cases use different concurrency, so the timings do not isolate the cost of fallback.
Compare [actual watch counts](workflow-watch.md#watch-load) in a canary namespace before broad rollout.

Two broker instances share PostgreSQL in the claim tests.
The four-worker case with 5% leased averaged 36.35 SQL statements and 6.94 ms inside advisory lock calls per completion, including retries and network round trips.
The harness samples waiting locks every 20 ms and can miss shorter waits.
Driver byte counts describe parameter and result data, not network framing.
Each metric’s `collection` field explains its units and measurement boundaries.

## Decide whether to investigate

Correctness failures and malformed results fail CI.
The comparator flags a p95 latency or mean allocation increase above 20% only if it also exceeds the highest baseline repetition.
The aggregate and a majority of candidate repetitions must cross the threshold, with minimum increases of 0.25 ms for latency and 512 bytes per operation for allocated bytes.
The comparator flags gated counters above the baseline spread, except that concurrent broker claim SQL and lock counts also need more than 5% growth because workers can race for the same job.
These are investigation thresholds, not performance targets.
Replaying three unchanged-source smoke measurements reduced the flags from 5, 5 and 7 to 0, 0 and 1; repeat a flagged measurement on an idle machine before diagnosing a regression.
Inspect the per-repetition values, standard deviation and coefficient of variation (`cv`) before interpreting a flag.
Small samples can put p95 and p99 at the same observation.

CI uses an ARM64 runner to match both checked-in profiles.
It passes `--require-comparable` to reject incompatible environments or unmatched workloads, but timing flags remain advisory.
Matching architectures alone do not guarantee identical hardware.
For a controlled comparison, repeat both measurements with the same profile, seed, fixtures, images, resource limits and concurrency on an otherwise idle machine.
Append `--strict` to `compare` to fail on flags, unmatched workloads or incompatible environments.
Do not claim a speedup from a single run or compare smoke against full.
To update the reference, review both new report sets, copy the six JSON files into the corresponding `hack/phase2-baseline/results/` directories, update the Phase 2 evidence and run `check.sh` again.
