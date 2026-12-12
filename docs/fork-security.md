# workflows security

Report a suspected vulnerability through this repository's private GitHub Security Advisory form under **Security → Advisories → Report a vulnerability**.
Do not report fork-only defects to the upstream Argo Workflows project.
The repository owner must enable private vulnerability reporting before publishing the image.

The image keeps the upstream server's security model for workflow creation and artifact operations, and inherits the upstream controller's model for everything it runs.
Use client auth mode with caller-scoped RBAC unless you have a documented reason for SSO with RBAC; never offer server auth mode to an untrusted audience, because it hands clients the server's service-account permissions.
For controller, executor, workflow pod, artifact store, and database hardening, follow [upstream's security guide](https://argo-workflows.readthedocs.io/en/latest/security/).

## Fork extensions

- **Parameter sources** ([guide](parameter-sources.md)): the endpoint requires the caller to be able to read the template and declares the requested source in its annotation. ConfigMap and Secret reads use the caller's identity, Secret headers cannot cross namespaces, and HTTPS fetches are limited to `ARGO_SERVER_PARAMETER_SOURCE_ALLOW_HOSTS` with private and loopback targets refused. Keep the list short, add a network policy for server egress, and treat template-annotation edit rights as a grant to direct requests.
- **Run actions** ([guide](run-actions.md)): reads pod logs and opens links in the browser. `ARGO_SERVER_RUN_ACTION_ALLOW_HOSTS` restricts clickable destinations, and the allowlist checks the destination, not who issued a device code: verify the destination before entering one. Never put access tokens in run-action events, and grant log access only to people who should see run output.
- **Remote runners** ([broker deployment](runner-broker.md), [threat model](runner-threat-model.md)): restrict task-set status, plugin configuration, and plugin credentials to trusted identities. The broker and remote workers hold no Kubernetes credentials. Use dedicated or disposable workers for mutually untrusted workloads. The broker stores [runner credentials](runner-broker.md#manage-credentials) encrypted and returns only metadata.
- **Runner Fleet access** ([permissions](runner-broker.md#fleet-permissions-on-argo-server), [roles](../deploy/runner-broker/fleet-rbac.yaml)): argo-server authorizes each fleet request with a namespace-scoped review of a virtual `argoproj.io` resource. `get` and `update` on `runnerpools` show a pool and drain, resume, or revoke its workers; `get` and `update` on `runnercredentials` read credential metadata and write credentials; `update` on `runnerenrollments` marks who may manage enrollment. No fleet permission needs `update` on `workflowtasksets` or on Secrets, a pool is never shown across namespaces, and each request is checked again when it arrives. Set each broker entry's `mode` explicitly ([modes](runner-broker.md#broker-modes-on-argo-server)): `read-only` sends the broker no change, and `managed` sends changes with a write token that differs from the read token. Keep `tokens:write` off the tokens argo-server is given: argo-server offers no request that mints a join token, so a caller with `update` on `runnerenrollments` mints at the broker. Reading a remote step's log follows read access to the Workflow and needs no fleet permission.

## UI response headers

argo-server sends a Content-Security-Policy with the UI and its assets.
It allows scripts only from the server's own origin, so the UI ships no inline scripts, and it blocks plugins (`object-src 'none'`) and foreign `<base>` targets.
Inline styles stay allowed, because the Monaco editor, Chart.js, and the tooltip library inject `<style>` elements at runtime.
`frame-ancestors` follows `--x-frame-options`: `DENY` (the default) forbids framing, `SAMEORIGIN` allows the same origin, and an empty value sends neither header.
To embed the workflow widgets on another site, set `--x-frame-options=""` and put your own framing policy on the ingress in front of the server.



Pin releases by image digest and verify their keyless signature and SBOM attestation with Cosign ([release guide](release.md#verify-a-release)).
Protect release Git tags and the `production` environment so only approved releases receive package-write and OIDC permissions, and restrict access to the repository and the GHCR package.
