# Fork wire contracts

The fork adds seven HTTP and protocol surfaces that upstream Argo Workflows does not define.
Each surface has a versioned fixture in `hack/fork-contracts/v1/` so a change to its wire shape fails a test instead of shipping silently.
The fixtures are embedded in a small package, so any package can load them and the checks are discovered by `go test ./...`.

## Surfaces

| Surface | Fixture | Exercised by |
| --- | --- | --- |
| Parameter options | `parameter-options.json` | `server/parameter/fork_contract_test.go` |
| Run Actions policy | `run-action-policy.json` | `server/runaction/fork_contract_test.go` |
| Run View summary | `run-view-summary.json` | `server/workflow/fork_contract_test.go` |
| Runner Fleet proxy | `runner-fleet.json` | `server/runnerfleet/fork_contract_test.go` |
| Broker admin API | `broker-admin.json` | `runner/broker/fork_contract_admin_test.go` |
| Runner executor plugin | `runner-plugin.json` | `runner/broker/fork_contract_plugin_test.go` |
| Worker protocol | `runner-worker.json` | `pkg/runner/api/fork_contract_test.go` |

## What a fixture pins

A fixture pins the method, route, status, response headers and exact JSON response of each case.
Every case target uses the production absolute path, including the broker admin prefix `/v1/admin/` and the plugin route `/api/v1/template.execute`; the plugin's deliberate unknown-path rejection is the only exception.
`TestForkContractServerRouteRegistrations` parses `server/apiserver/argoserver.go` to prove the server still mounts the parameter, run-view, run-action and fleet routes, because those handlers ignore `r.URL.Path`.
It also pins JSON field paths and types, so a renamed or retyped field is drift even when its value is unchanged.
Cases record invalid input and the rejection a caller must still receive.
`excludedSensitive` lists literal strings that must not appear in a response, such as a secret value, an admin token or a credential value.
The worker fixture additionally pins the exact `argo-runner-proof-v1`, `argo-runner-rotate-v1` and `argo-runner-job-spec-v1` canonical strings that are signed.
The broker fixture pins `FleetSnapshot`, `LogChunkResponse`, `CredentialList` and `DrainRequest` encodings directly, not through a generated client.

## Running the checks

Run every fork contract check in a Go container:

```shell
docker run --rm -v "$PWD":/src:ro -v workflows-go-mod:/go/pkg/mod -v workflows-go-cache:/root/.cache/go-build \
  -w /src -e CGO_ENABLED=0 -e GOMAXPROCS=2 golang:1.27.3-alpine3.23 \
  go test -mod=readonly -tags=kubernetes_protomessage_one_more_release -count=1 -run ForkContract \
  ./server/parameter ./server/runaction ./server/workflow ./server/runnerfleet ./runner/broker ./pkg/runner/api ./hack/fork-contracts/...
```

`go test ./...` also runs them, because each check is an ordinary test named `TestForkContract...`.
The fork checks read only the fixtures in this directory.
They do not read `hack/upstream-versions.json`, an upstream release asset, or a generated client, so a fork contract change never requires an upstream version or generated-file update.

## Baseline and drift detection

`baseline/v1.json` stores the SHA-256 digest of every v1 fixture.
`hack/fork-contracts` verifies those digests, the fixture version and the surface inventory in `TestForkContractFixturesMatchBaseline`.
`TestForkContractDetectsSilentRewrite` proves the guard works: changing one value, and separately one field name or type, fails the check.
An edit that changes a fixture without a deliberate transition therefore fails in review and in continuous integration.

## Deliberate transition procedure

Use this procedure when a fork surface must change its wire shape.
It keeps the current and previous peer versions testable while they coexist during a rolling upgrade.

1. Add `hack/fork-contracts/v2/` with every surface's fixture and set each fixture's `version` field to `2`.
2. Add `hack/fork-contracts/baseline/v2.json` with the digests of the v2 fixture files.
3. In `hack/fork-contracts/forkcontracts.go`, change the `//go:embed` directive from `v1/*.json` to `v2/*.json` and bump `CurrentVersion` to `2`, so `Raw` and the baseline loader read the v2 files.
4. Update the server or broker implementation and its fixture checks in the same change.
5. Keep the v1 fixtures and `baseline/v1.json` in the tree for the previous-release window.
6. Run the focused command above and a current/previous peer test for any surface that runs on both sides of an upgrade.
7. Remove v1 only in a later release that no longer supports the previous version.

Do not edit a released fixture in place.
Do not regenerate a baseline digest merely to make a drift test pass; that defeats the guard.
Record the migration window and the rollback statement in `docs/runner-broker.md` or the surface's own guide when the change affects an upgrade.

## Sensitive-field policy

Fixtures list only values that are safe to commit: deterministic test tokens, fixed timestamps and fixed IDs.
A sensitive exclusion names what must be absent, never a real secret.
The checks run the real handler, encoder or signing code against deterministic data, so the response, not a mock, decides whether an excluded value leaked.
A failure names the field or literal that appeared, which makes a leak obvious without reproducing a workflow.
