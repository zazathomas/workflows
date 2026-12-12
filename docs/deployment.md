# Deploy the server image

This image replaces the upstream Argo Workflows server and adds the embedded UI.
The controller, executor images, and CRDs stay on the upstream release you already run, chosen from [the compatibility matrix](compatibility.md).
Use the path that already owns your server Deployment, and finish one path before touching the other: both write the same Deployment.
For a first rollout, use a disposable installation.

## Helm

Keep Helm in control of the Deployment, Service, ingress, service account, and RBAC, and leave `controller.image`, `executor.image`, and `images.tag` alone.

1. Copy [the values override](../deploy/helm-server-values.yaml), set the image to the published digest, and add the allowlists to your existing `server.extraEnv` list.
   That list is replaced, not merged, so start from `helm get values RELEASE -n argo`.

   ```yaml
   server:
     image:
       registry: ghcr.io
       repository: zazathomas/workflows
       tag: '4.1.6@sha256:DIGEST'
     extraEnv:
       - name: ARGO_SERVER_PARAMETER_SOURCE_ALLOW_HOSTS
         value: 'catalog.example.com'
       - name: ARGO_SERVER_RUN_ACTION_ALLOW_HOSTS
         value: 'github.com,login.microsoftonline.com'
   ```

2. Preview, then upgrade with the chart version from the compatibility matrix:

   ```bash
   helm get values RELEASE -n argo -o yaml > /tmp/argo-values.before.yaml
   helm template RELEASE argo/argo-workflows --version 2.0.14 -n argo \
     -f /tmp/argo-values.before.yaml -f deploy/helm-server-values.yaml > /tmp/argo-preview.yaml
   helm upgrade RELEASE argo/argo-workflows --version 2.0.14 -n argo \
     --reuse-values -f deploy/helm-server-values.yaml --atomic --timeout 10m
   ```

Values and rendered output can contain credentials, so keep them out of version control.

## Manifests

[`deploy/manifests/`](../deploy/manifests/kustomization.yaml) renders the upstream release asset and applies [one patch](../deploy/manifests/argo-server-patch.yaml); no Argo YAML is stored here.
Follow [upstream's installation guide](https://argo-workflows.readthedocs.io/en/latest/installation/) for the install variant you need (cluster, namespace, or managed namespace); the full v4 CRDs need server-side apply.

1. Set the image digest and allowlist values in `deploy/manifests/argo-server-patch.yaml`.
   The patch merges `env` by name and replaces `args`, which is how the auth mode changes.

2. Render and apply:

   ```bash
   kubectl kustomize deploy/manifests > /tmp/argo-install.yaml
   kubectl create namespace argo
   kubectl apply -n argo --server-side -f /tmp/argo-install.yaml
   kubectl -n argo rollout status deployment/workflow-controller --timeout=10m
   kubectl -n argo rollout status deployment/argo-server --timeout=10m
   ```

Review `kubectl diff -f /tmp/argo-install.yaml` on an existing installation; if you previously changed the Deployment with `kubectl set image`, `set env`, or `patch`, that first apply may report field conflicts, so add `--force-conflicts` once.

Rendering fetches the release asset, so it needs network access; `python3 hack/upstream-install.py --list` prints each registered release's install URL and chart version.
For an offline build, download that file and point `resources` at the local copy.
To move to another release, change the tag in the URL and render again: the patch is reapplied every time.
For GitOps, commit the patch and your manifest source instead of editing the cluster.

## Remote runners

Deploy the [standalone runner broker and stock executor plugin](runner-broker.md) for workflows that run on remote Linux hosts.
The Argo server deployment does not need runner credentials, configuration, or extra RBAC.

## Runner deployment profiles

Start the broker and workers from the [evaluation, standard or restricted profile](runner-profiles.md) instead of the single example manifest.
The profiles set broker limits, network policy, TLS, quotas, retention and the runner policy together; the guide documents backups, independent component health, provisional HA, upgrade and rollback.
The evaluation profile is for a disposable cluster only.
The profiles do not change the server Deployment or the upstream controller, executor and CRDs.

## Allowlists

Both variables belong on the `argo-server` Deployment, never in the controller ConfigMap or workflow Pods.

| Variable | What it enables | Default |
| --- | --- | --- |
| `ARGO_SERVER_PARAMETER_SOURCE_ALLOW_HOSTS` | Server-side HTTPS [dynamic parameter sources](parameter-sources.md) | Empty, so URL sources stay disabled |
| `ARGO_SERVER_RUN_ACTION_ALLOW_HOSTS` | Browser links from [Run actions](run-actions.md) | Empty, so no links are offered |

Use exact DNS hostnames without schemes, ports, or wildcards.
In production, allow only catalog endpoints you control; code-hosting and CDN domains let template editors choose content that shapes submissions.
Secret-backed sources send the configured header to that host, so keep their templates in a namespace where you control who can edit them.
Approving a host for one list does not approve it for the other.
ConfigMap-backed parameter sources need no host entry, but they still need the caller's ConfigMap RBAC.
Run-action hosts do not grant the server network egress, and users still need permission to read workflow and pod logs.
For the [synthetic Run-action demo](run-actions.md#try-the-demo-job), set the second value to `example.com` on a disposable installation.

## Client-token sessions

When you paste a token into the sign-in page, the server checks it with a `SelfSubjectReview` and keeps it in an `HttpOnly`, `SameSite=Strict` cookie that your browser sends with every request.
The cookie is a copy of the token, and the server cannot invalidate a copy that has already left; Kubernetes token expiry and revocation end it.
Two timeouts bound how long an idle or forgotten browser keeps sending the copy.

| Variable | What it bounds | Default |
| --- | --- | --- |
| `ARGO_SERVER_SESSION_MAX_AGE` | How long after you sign in the server accepts the session, however active it is | `12h` |
| `ARGO_SERVER_SESSION_IDLE_TIMEOUT` | How long your browser keeps the session without a request; activity re-issues the cookie up to the max age. Set `0` to keep the session for the max age | `2h` |

Both accept Go durations such as `30m` or `12h`, and a value that does not parse stops the server at startup.
The idle timeout never exceeds the max age.
When you sign in, the server writes the session cookie with a `Max-Age` of the idle timeout and a companion cookie that carries the absolute deadline, signed with a key generated when the server starts.
When a request arrives more than a minute after the previous re-issue, the server sends a fresh `Max-Age`, so the idle timeout slides with activity while the absolute deadline stays fixed.
After the max age the server drops the cookie from the request and tells the browser to delete it, and the UI returns to the sign-in page.
A client cannot extend the deadline, because the companion signature covers the token and the deadline and the key never leaves the server process.

Each replica holds its own signing key, so use session affinity when you run several replicas.
A request that reaches a replica which did not sign the session is accepted without being re-issued: the idle timeout still applies through the browser's `Max-Age`, but only the issuing replica enforces the absolute deadline.
The server accepts cookies written before the companion existed, and SSO cookies, until their own `Max-Age` or `Expires` passes.

The server remembers a successful token review for `--token-review-cache-ttl`, or for `ARGO_SERVER_TOKEN_REVIEW_CACHE_TTL` when you do not give the flag, so it does not ask the API server about the same token on every request; the default is `1m`.
That delay is also how long a token that you revoke, or that expires in Kubernetes, keeps working in argo-server.
Lower the value to shorten the window, or set it to `0` to review every request at the cost of one API server call per request.
Signing out clears the cookie on that browser only.

## Verify and roll back

Check the same things for either path:

- the server Pods are ready and not restarting;
- `/api/v1/info` answers and the embedded UI loads;
- your sign-in method works with the expected Kubernetes permissions;
- a submission reaches `Succeeded` and its logs appear;
- if enabled, a Run action prompt appears and a parameter selector returns options.

The readiness probe only proves the server process answers, not that the controller, database, or artifact store is healthy.

- Helm: `helm rollback RELEASE PREVIOUS_REVISION -n argo --wait`, then revert the values file so the next reconcile does not reapply the fork image.
- Manifests: point the patch at the previous digest, re-render, and apply again.

Either way, keep the controller, executor, and CRDs on a release listed in the compatibility matrix.

## Security notes

The patch sets `--auth-mode=client`, which the parameter-source extension needs; keep your own auth, TLS, and namespace arguments if they differ.
Both deploy examples show `IP_KEY_FUNC_HEADERS=X-Forwarded-For` commented out, because it lets the API rate limiter key clients by that header instead of their connection address.
Enable it only behind a trusted ingress that overwrites the header; otherwise any client can choose its own rate-limit key or spend another client's budget.
The server logs one warning when a request arrives with several values in a configured header, which usually means the ingress appends to, rather than replaces, the client's value.
Size `--api-rate-limit` for aggregate gateway traffic, and set replicas, resource requests, and a disruption budget to suit your cluster.
Do not put port 2746 on the internet without an ingress or gateway that enforces TLS, access controls, and request limits.
Do not expose server auth mode to untrusted users, because it uses the server's service account.
Review the server ClusterRole before applying it, especially access to Secrets and namespaces.
If you serve the UI under a subpath, set `--base-href` (or `ARGO_BASE_HREF`) to that path, for example `/argo/`.
The server's framing and Content-Security-Policy headers are described in [the security guide](fork-security.md#ui-response-headers).
