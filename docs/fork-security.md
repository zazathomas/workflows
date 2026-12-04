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
- **Remote runners** ([broker deployment](runner-broker.md), [threat model](runner-threat-model.md)): restrict task-set status, plugin configuration, and plugin credentials to trusted identities. The broker and remote workers hold no Kubernetes credentials. Use dedicated or disposable workers for mutually untrusted workloads. Managing [runner credentials](runner-broker.md#manage-credentials) through argo-server requires `update` on `workflowtasksets` in the pool's namespace to list or read them and additionally `update` on `secrets` in that namespace to create, replace, or delete them; the broker stores the values encrypted and returns only metadata.

## UI response headers

argo-server sends a Content-Security-Policy with the UI and its assets.
It allows scripts only from the server's own origin, so the UI ships no inline scripts, and it blocks plugins (`object-src 'none'`) and foreign `<base>` targets.
Inline styles stay allowed, because the Monaco editor, Chart.js, and the tooltip library inject `<style>` elements at runtime.
`frame-ancestors` follows `--x-frame-options`: `DENY` (the default) forbids framing, `SAMEORIGIN` allows the same origin, and an empty value sends neither header.
To embed the workflow widgets on another site, set `--x-frame-options=""` and put your own framing policy on the ingress in front of the server.



Pin releases by image digest and verify their keyless signature and SBOM attestation with Cosign ([release guide](release.md#verify-a-release)).
Protect release Git tags and the `production` environment so only approved releases receive package-write and OIDC permissions, and restrict access to the repository and the GHCR package.
