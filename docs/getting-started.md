# Getting started

This guide walks you from an existing upstream Argo Workflows installation to running Jobs with dynamic parameters, per-Job concurrency, Run actions, and remote Linux runners.

## 1. Check prerequisites

You need a Kubernetes cluster running an upstream Argo Workflows installation from a [supported release](compatibility.md) (currently `v4.1.0` through `v4.1.6`).
Keep the upstream `workflow-controller`, `argoexec`, and CRDs unchanged.
This fork replaces only the `argo-server` container image.

Configure `argo-server` with `--auth-mode=client` or SSO with RBAC.
Server auth mode (`--auth-mode=server`) is refused by caller-scoped extensions such as dynamic parameter sources and the run-view API because it acts with the server's service account.

## 2. Deploy the fork server

### Option A: Helm (recommended if you installed Argo via Helm)

1. Export your current values and preview the upgrade using [`deploy/helm-server-values.yaml`](../deploy/helm-server-values.yaml):

   ```bash
   helm get values argo-workflows -n argo -o yaml > /tmp/argo-values.before.yaml
   helm template argo-workflows argo/argo-workflows --version 2.0.14 -n argo \
     -f /tmp/argo-values.before.yaml \
     -f deploy/helm-server-values.yaml > /tmp/argo-preview.yaml
   ```

2. Apply the upgrade and verify the rollout:

   ```bash
   helm upgrade argo-workflows argo/argo-workflows --version 2.0.14 -n argo \
     --reuse-values -f deploy/helm-server-values.yaml --atomic --timeout 10m
   kubectl -n argo rollout status deployment/argo-server --timeout=10m
   ```

### Option B: Kustomize manifests

1. Pin the server image digest and set any allowlist environment variables in [`deploy/manifests/argo-server-patch.yaml`](../deploy/manifests/argo-server-patch.yaml).
2. Render and apply:

   ```bash
   kubectl kustomize deploy/manifests > /tmp/argo-install.yaml
   kubectl apply -n argo --server-side -f /tmp/argo-install.yaml
   kubectl -n argo rollout status deployment/argo-server --timeout=10m
   ```

See [deployment.md](deployment.md) for rollback steps, ingress settings, and security notes.

## 3. Sign in and navigate the UI

Open your `argo-server` URL in a browser and sign in with your Kubernetes bearer token or SSO provider.
The server validates tokens through `POST /auth/token` and stores the session in an `HttpOnly`, `SameSite=Strict` cookie.

The UI uses job-runner terminology on top of standard Argo resources:

- **Jobs** (`WorkflowTemplate` / `ClusterWorkflowTemplate`): Reusable templates you launch with parameters.
- **Runs** (`Workflow`): Individual executions with logs, graph, timeline, and outputs.
- **Schedules** (`CronWorkflow`): Recurring schedules that create runs.

Press `?` anywhere in the UI to view keyboard shortcuts (`g` then `o` for Overview, `j` for Jobs, `r` for Runs, `s` for Schedules, `/` to search Runs).

## 4. Enable dynamic parameters and concurrency on a Job

Apply the ConfigMap-backed parameter example (no server host allowlist required):

```bash
kubectl -n argo apply -f examples/parameters-configmap.yaml
```

In the UI, open **Jobs**, select `parameters-configmap`, and click **Run job**.
The submit form fetches options using your Kubernetes RBAC and submits only the selected concrete values.

To enable HTTPS JSON parameter sources (including dependent dropdowns or Secret-backed auth headers), add the exact upstream hostnames to `ARGO_SERVER_PARAMETER_SOURCE_ALLOW_HOSTS` on the `argo-server` Deployment.
See [parameter-sources.md](parameter-sources.md).

To prevent overlapping runs of the same Job, add concurrency annotations to any `WorkflowTemplate`, `ClusterWorkflowTemplate`, or `CronWorkflow`:

```yaml
metadata:
  annotations:
    workflows.argoproj.io/max-concurrent-runs: "1"
    workflows.argoproj.io/on-conflict: replace # queue (default), replace, or reject
```

The server injects a native Argo mutex (or semaphore from `argo-job-concurrency` for limits greater than 1) at submission time.
See [job-concurrency.md](job-concurrency.md).

## 5. Enable Run actions (interactive browser links)

Run actions let a running pod surface a clickable HTTPS link and optional one-time code (such as a GitHub or Azure device-code sign-in) in the browser.

1. Set `ARGO_SERVER_RUN_ACTION_ALLOW_HOSTS` on `argo-server` to the exact hostnames users may open (for example, `github.com,login.microsoftonline.com`).
2. Annotate the Job template with `workflows-ui-action-marker: 'NEEDS_USER_ACTION:'`.
3. Emit a single-line JSON event prefixed with the marker from the container logs.

Try the safe synthetic demo on a disposable cluster:

```bash
kubectl -n argo set env deployment/argo-server ARGO_SERVER_RUN_ACTION_ALLOW_HOSTS=example.com
kubectl -n argo apply -f examples/run-action-demo.yaml
```

See [run-actions.md](run-actions.md) for all event fields, expiry handling, and sidecar container configuration.

## 6. Run steps on remote Linux hosts (including Ansible / SSH jobs)

Use the standalone runner broker and `argo-runner` when a workflow needs steps on remote Linux machines outside Kubernetes.
The broker and workers hold no Kubernetes credentials.

1. Deploy the PostgreSQL-backed broker and stock Argo executor plugin using [runner-broker.md](runner-broker.md).
2. Mint a single-use join token on the broker and enroll your Linux host:

   ```bash
   argo-runner-broker mint 15m
   ```

3. Register the credentials the jobs need on the broker, then create an operator-owned `/etc/argo-runner/policy.json` on the Linux host.
   For a dedicated Ansible or SSH runner pool, enable egress, mount SSH keys read-only, allow the `ansible` credential (the broker injects its values into the job when a runner claims it, and the runner redacts them from logs), and optionally expose a writable output directory.
   Run `credential import` with the broker configuration (`BROKER_DATABASE_URL`, `BROKER_NAMESPACE`, `BROKER_POOL`, and `BROKER_CREDENTIAL_KEY_FILE`); see [Manage credentials](runner-broker.md#manage-credentials).

   ```bash
   argo-runner-broker credential import ansible.env --name ansible
   ```

   ```json
   {
     "allowedRegistries": ["ghcr.io"],
     "requireDigest": true,
     "allowRoot": false,
     "allowEgress": true,
     "readOnlyMounts": [
       "/etc/argo-runner/ssh:/run/creds/ssh:ro"
     ],
     "writableMounts": [
       "/var/lib/argo-runner/out:/out:rw"
     ],
     "credentials": [
       "ansible"
     ]
   }
   ```

4. Set non-root permissions (`65534:65534`) on host credential and output paths:

   ```bash
   sudo chown 65534:65534 /etc/argo-runner/ssh/id_ed25519
   sudo chmod 0400 /etc/argo-runner/ssh/id_ed25519
   sudo mkdir -p /var/lib/argo-runner/out
   sudo chown 65534:65534 /var/lib/argo-runner/out
   sudo chmod 0750 /var/lib/argo-runner/out
   ```

5. Start the runner and apply [the WorkflowTemplate](../examples/mixed-runner-broker.yaml), then create [the referencing Workflow](../examples/mixed-runner-reference.yaml) to verify a mixed Kubernetes + remote Linux workflow.

See [runners.md](runners.md) for Docker-in-Docker, systemd, gVisor/Kata/Sysbox sandboxes, and Cosign image verification.

## Troubleshooting

| Symptom | Cause | Fix |
| --- | --- | --- |
| Parameter dropdown returns HTTP `403` | Server is running in `--auth-mode=server` or SSO without RBAC, or caller lacks `get` on the template/ConfigMap/Secret | Switch to `--auth-mode=client` or SSO with RBAC and grant `get` on the referenced template and ConfigMap/Secret. |
| `argo-server` exits on startup with invalid host policy | Allowlist env var contains a scheme (`https://`), port, wildcard (`*`), IP, or trailing comma | Use exact comma-separated DNS hostnames (for example, `catalog.example.com`). |
| Run action prompt never appears | Host not in `ARGO_SERVER_RUN_ACTION_ALLOW_HOSTS`, or run submitted via `kubectl` without the marker annotation | Add the exact hostname to `ARGO_SERVER_RUN_ACTION_ALLOW_HOSTS` and submit from the UI (or copy `workflows-ui-action-marker` onto the Workflow). |
| Remote Ansible/SSH job cannot connect to target hosts | `allowEgress` defaults to `false` (internal Docker network) | Set `"allowEgress": true` in `policy.json` on a dedicated pool and restrict egress with host firewall rules. |
| Remote SSH job reports `Permission denied` or `UNPROTECTED PRIVATE KEY FILE` | Job runs as `65534:65534` and `ssh` rejects group/world-readable keys | Run `chown 65534:65534` and `chmod 0400` on the key file mounted via `readOnlyMounts`. |
| Remote step fails before its container starts because of a credential name | The template's `credentials` names a credential that the runner policy's `credentials` list does not allow, or that is not registered on the broker | Register the credential on the broker if it is missing, then add its name to `credentials` in the policy of every runner in the pool. |
| Remote step fails with `runner credentials are not configured on this broker` | The broker runs without `BROKER_CREDENTIAL_KEY_FILE` | Create the key Secret with `argo-runner-broker credential keygen` and restart the broker; see [Manage credentials](runner-broker.md#manage-credentials). |
| Remote step fails with `image is not digest-pinned` | Broker and runner require immutable `@sha256:...` image references | Pin the step's image by digest (for example, `ghcr.io/org/ansible@sha256:...`). |
