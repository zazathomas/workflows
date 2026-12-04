# Browser tests

The fork's mock-backed browser suite checks the submit wizard, navigation, filters, keyboard use, and live-status UI without a cluster.
Run `make test-ui-e2e`: Playwright starts the UI dev server itself (and reuses one you already have running).
Set `ARGO_UI_BASE_URL` to run the suite against a server you started elsewhere, such as the container flow in `ui/AGENTS.md`.
CI runs this suite for each pull request.
The mock does not prove that a production image works with the upstream controller.

The compatibility workflow separately builds the production image and runs `hack/conformance-version.sh` against every supported upstream release, as described in the [compatibility guide](../../docs/compatibility.md).
The live Playwright suite (`yarn --cwd ui e2e`, specs in `tests/`) drives the fork's UI against a real argo-server and creates and deletes real workflows; it is not part of ordinary CI.
Do not run it against a shared or production cluster.

Prepare a disposable cluster for it:

- Run argo-server in client auth mode, for example the cluster `hack/conformance-version.sh` leaves behind with `KEEP=1`.
- Grant the `default` service account in the test namespace `create` and `patch` on `workflowtaskresults`, so workflow pods can report their results.
- Set `ARGO_UI_BASE_URL` to the server and `ARGO_TOKEN` to a bearer token that can manage workflows and templates there; without `ARGO_TOKEN` the suite reads the `argo-server.service-account-token` Secret with `kubectl`.
- Serve plain HTTP (`--secure=false`, with the readiness probe switched to HTTP) or a certificate the browser trusts: the live configuration does not ignore TLS errors.

The test workflows name their `argosay` entrypoint, so the controller needs no image configuration.
