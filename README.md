# workflows

An opinionated server and web UI fork of [Argo Workflows](https://github.com/argoproj/argo-workflows).
The fork ships the Argo gRPC and HTTP API plus an embedded React UI in one container.
Workflow execution still uses the upstream controller, executor, and CRDs from a [supported release](docs/compatibility.md).
Argo resource names, permissions, APIs, CLI commands, and URLs remain compatible with upstream.

## Contents

- [What this fork adds](#what-this-fork-adds)
- [UI terminology](#ui-terminology)
- [Quickstart](#quickstart)
- [Examples](#examples)
- [Local development](#local-development)
- [Compatibility and security](#compatibility-and-security)
- [Documentation](#documentation)
- [License](#license)

> New to this fork? Start with the step-by-step [Getting Started guide](docs/getting-started.md) for deployment, dynamic parameters, concurrency, Run actions, remote Linux/Ansible runners, and troubleshooting.

## What this fork adds

| Feature | What it does | Guide |
| --- | --- | --- |
| **Enhanced UI** | Jobs/Runs UX, dark mode, saved views, run comparison, timelines, reports, keyboard shortcuts, `managedFields` change history, and server-side run filtering. | [Architecture](docs/architecture.md) |
| **Dynamic parameter sources** | Populate submit dropdowns from ConfigMaps or allowlisted HTTPS JSON APIs (with dependent selectors and Secret-backed auth headers) using caller RBAC. | [Parameter sources](docs/parameter-sources.md) |
| **Run actions** | Surface approved HTTPS browser links and one-time codes (for example, device-code sign-in) from running pod logs. | [Run actions](docs/run-actions.md) |
| **Per-Job concurrency** | Turn Job annotations (`max-concurrent-runs`, `on-conflict: queue\|replace\|reject`) into native Argo mutexes and semaphores on submit. | [Per-Job concurrency](docs/job-concurrency.md) |
| **Remote Linux runners** | Combine Kubernetes steps and remote Linux host steps in one workflow via a PostgreSQL-backed broker, signed Ed25519 workers, centrally managed credentials (encrypted on the broker and injected into a job when a runner claims it), and runner-local security policies (`readOnlyMounts`, `writableMounts`, a credential allow-list, sandbox runtimes, Cosign). | [Runner broker](docs/runner-broker.md) / [Runners](docs/runners.md) |
| **Session hardening** | Validates client tokens via `POST /auth/token`, sets `HttpOnly` + `SameSite=Strict` cookies, and refuses server auth mode on caller-scoped extensions. | [Security guidance](docs/fork-security.md) |

### Dynamic parameter sources

The submit form can populate selectors from HTTPS JSON endpoints or ConfigMaps.
Sources can depend on earlier selections, and HTTP requests can use a header read from a Secret.
The server validates the source, applies an administrator allowlist, and submits only the selected values.

See [dynamic parameter sources](docs/parameter-sources.md).

### Run actions

A running workflow can display an approved browser link for tasks such as device-code sign-in.
A pod emits a marked JSON event in its logs, and the UI shows the link and optional code while the run is active.
The server restricts links to administrator-approved HTTPS hosts.

See [Run actions](docs/run-actions.md).

### Per-Job concurrency

Job annotations can add a mutex or semaphore when a run is submitted.
The fork supports `queue`, `replace`, and `reject` behavior when another run is active.

```yaml
metadata:
  annotations:
    workflows.argoproj.io/max-concurrent-runs: "1"
    workflows.argoproj.io/on-conflict: queue
```

See [per-Job concurrency](docs/job-concurrency.md).

### Remote Linux runners

The standalone runner broker lets one workflow combine Kubernetes steps with steps executed on remote Linux hosts.
It provides PostgreSQL-backed queue state, runner pools and labels, signed enrollment, lease recovery, and runner-local security policies.
Credentials are registered on the broker, stored encrypted in PostgreSQL, and injected into a remote step when a runner claims it; see [Manage credentials](docs/runner-broker.md#manage-credentials).

See [the runner broker](docs/runner-broker.md) and [runner operations](docs/runners.md).

### Enhanced UI

The embedded UI adds Jobs and Runs terminology, saved views, run comparison, timelines, reports, keyboard shortcuts, dark mode, managed-field history, and Run action prompts.

## UI terminology

The UI uses job-runner terminology so users can find a reusable definition under **Jobs**, start it, and follow each execution under **Runs**.
The underlying Argo resource names and APIs do not change.

| UI term | Argo resource | Meaning |
| --- | --- | --- |
| Job | `WorkflowTemplate` or `ClusterWorkflowTemplate` | A reusable workflow definition. |
| Run | `Workflow` | One execution with its own status, parameters, logs, and outputs. |
| Schedule | `CronWorkflow` | A schedule that creates workflow runs. |
| Step or graph node | Workflow node | A part of a run shown in the graph and timeline. |
| Namespace | Kubernetes namespace | The scope for namespaced templates and runs. |

In this UI, Job means a reusable Argo workflow template, not a Kubernetes `Job` resource.
See the [glossary](GLOSSARY.md) for the same terms outside the UI.

## Quickstart

### Prerequisites

You need a Kubernetes cluster with an upstream Argo Workflows installation.
Use a controller, executor image, and CRDs from one release listed in the [compatibility matrix](docs/compatibility.md).
The examples in this repository target the `argo` namespace unless a file says otherwise.

Use client authentication or SSO with RBAC for fork extensions that act with the caller's Kubernetes identity.
Do not expose server authentication mode to untrusted users because it uses the server's service-account permissions.

### Deploy the fork server

Install the upstream controller, executor, CRDs, and server using your normal upstream method.
Then replace only the `argo-server` image with a digest-pinned image from this fork.

For Helm, start with the existing values and the repository's server override:

```bash
helm get values RELEASE -n argo -o yaml > /tmp/argo-values.before.yaml
helm template RELEASE argo/argo-workflows --version 2.0.14 -n argo \
  -f /tmp/argo-values.before.yaml \
  -f deploy/helm-server-values.yaml > /tmp/argo-preview.yaml
helm upgrade RELEASE argo/argo-workflows --version 2.0.14 -n argo \
  --reuse-values -f deploy/helm-server-values.yaml --atomic --timeout 10m
```

Keep the upstream controller image, executor image, and CRDs unchanged.
The chart version above matches upstream Argo Workflows `v4.1.6`; choose the chart listed for your installed release.

Add allowlists only for the extensions you use, and set them on the `argo-server` Deployment:

```yaml
env:
  - name: ARGO_SERVER_PARAMETER_SOURCE_ALLOW_HOSTS
    value: "catalog.example.com"
  - name: ARGO_SERVER_RUN_ACTION_ALLOW_HOSTS
    value: "github.com,login.microsoftonline.com"
```

Use exact hostnames without schemes, ports, wildcards, or trailing commas.
Parameter-source and Run-action allowlists control different features.

For a manifest-based installation, render and apply `deploy/manifests` as described in the [deployment guide](docs/deployment.md).

### Verify the installation

```bash
kubectl -n argo rollout status deployment/argo-server --timeout=10m
kubectl -n argo get pods
```

Open the server URL and verify that the UI loads, authentication works, a Job can be submitted, and a Run reaches `Succeeded`.
The readiness probe only verifies that the server process answers; it does not verify the controller, database, or artifact store.

### Try dynamic parameters

Apply the dependent-parameter example:

```bash
kubectl -n argo apply -f examples/parameters-url-dependent.yaml
```

In the UI, open **Jobs**, select `parameters-url-dependent`, choose a team, and then choose the dynamically loaded environment.

For a ConfigMap-backed source, apply:

```bash
kubectl -n argo apply -f examples/parameters-configmap.yaml
```

URL sources require the endpoint hostname in `ARGO_SERVER_PARAMETER_SOURCE_ALLOW_HOSTS`.
ConfigMap sources do not need a hostname allowlist, but the caller needs permission to read the ConfigMap.

### Try Run actions

Use the synthetic demo on a disposable installation:

```bash
kubectl -n argo set env deployment/argo-server \
  ARGO_SERVER_RUN_ACTION_ALLOW_HOSTS=example.com
kubectl -n argo rollout status deployment/argo-server
kubectl -n argo apply -f examples/run-action-demo.yaml
```

Open **Jobs**, select `run-action-demo`, and choose **Run job**.
The UI displays fake browser-action requests from the running workflow.
The demo does not perform authentication and should not be used with real credentials.

Clean up the demo with:

```bash
kubectl -n argo delete workflows -l workflows.argoproj.io/workflow-template=run-action-demo
kubectl -n argo delete -f examples/run-action-demo.yaml
```

### Set per-Job concurrency

Add the annotations below to a WorkflowTemplate, ClusterWorkflowTemplate, or CronWorkflow:

```yaml
metadata:
  annotations:
    workflows.argoproj.io/max-concurrent-runs: "1"
    workflows.argoproj.io/on-conflict: replace
```

`queue` is the default and waits for the synchronization lock.
`replace` creates the new run and attempts to stop older runs.
`reject` checks for an active run before submission, although the check is not atomic across concurrent submissions.

For a limit greater than one, create the administrator-owned `argo-job-concurrency` ConfigMap described in [per-Job concurrency](docs/job-concurrency.md).

### Run a remote step

Remote execution requires the standalone broker, PostgreSQL, the stock Argo executor plugin, and an enrolled Linux runner.
Follow [the broker installation guide](docs/runner-broker.md) to configure TLS, enrollment, plugin credentials, and the worker pool.

Then submit the mixed workflow:

```bash
kubectl -n builds apply -f examples/mixed-runner-broker.yaml
kubectl -n builds create -f examples/mixed-runner-reference.yaml
```

The example runs a Kubernetes step, a remote Linux step, and a final Kubernetes validation step.
Use dedicated or disposable runners when workflows cross trust boundaries.

## Examples

The [`examples/`](examples/README.md) directory contains runnable examples for:

- Dynamic URL, ConfigMap, and Secret-backed parameters.
- Dependent parameter selectors.
- Run actions, expiry, renewal, sidecars, and GitHub device flow.
- Per-Job concurrency replacement.
- Runner labels, priorities, and mixed Kubernetes and remote execution.

Each example documents its expected namespace, service account, RBAC, and security assumptions.

## Local development

The project runs builds, tests, and UI tooling in containers.
The complete workflow is in [docs/running-locally.md](docs/running-locally.md).

Build the UI and server with the pinned container images:

```bash
docker run --rm -v "$PWD":/src \
  -v workflows-ui-nm:/src/ui/node_modules -w /src \
  node:24-alpine3.23 sh -c \
  'apk add git && yarn --cwd ui install --frozen-lockfile && yarn --cwd ui build'

docker run --rm -v "$PWD":/src \
  -v workflows-go-mod:/go/pkg/mod -w /src \
  golang:1.27.3-alpine3.23 sh -c \
  'apk add git make ca-certificates bash && make dist/argo'
```

Run the resulting server inside the documented Go container workflow and expose port `2746`.

For UI-only work, start the mock API and UI inside containers as described in [docs/running-locally.md](docs/running-locally.md).
The mock API does not execute real workflows.

Useful checks include:

```bash
make upstream-versions
make test
make test-ui-e2e
make lint
```

Run these targets through the documented container workflow rather than installing project toolchains on the host.

## Compatibility and security

The current compatibility matrix covers upstream Argo Workflows `v4.1.0` through `v4.1.7`.
The controller, executor image, and CRDs must come from the same upstream release.

Review [deployment](docs/deployment.md), [compatibility](docs/compatibility.md), and [fork security](docs/fork-security.md) before production use.
Pin images by digest and configure TLS, ingress access controls, RBAC, network policies, and resource limits for your environment.

## Documentation

### Getting started
- [Getting started & troubleshooting](docs/getting-started.md)
- [UI glossary](GLOSSARY.md)
- [Runnable examples](examples/README.md)

### Feature guides
- [Dynamic parameter sources](docs/parameter-sources.md)
- [Run actions](docs/run-actions.md)
- [Per-Job concurrency](docs/job-concurrency.md)
- [Job operations, reporting, approvals and notifications](docs/job-operations.md)
- [Runner broker](docs/runner-broker.md)
- [Remote runner operations & policy](docs/runners.md)

### Operations & security
- [Deployment (Helm & Kustomize)](docs/deployment.md)
- [Environment variables](docs/environment-variables.md)
- [Compatibility policy](docs/compatibility.md)
- [Syncing upstream releases](docs/upstream-sync.md)
- [Security guidance](docs/fork-security.md)
- [Runner threat model](docs/runner-threat-model.md)
- [Release process](docs/release.md)

### Architecture & development
- [Architecture](docs/architecture.md)
- [Local development](docs/running-locally.md)
- [Workflow and broker performance baseline](docs/phase1-baseline.md)
- [Phase 4 verification and rollout checklist](docs/phase4-verification.md)
- [Workflow list and watch consistency](docs/workflow-watch.md)
- [Enterprise roadmap](docs/enterprise-roadmap.md)

For workflow syntax, controller behavior, executor behavior, and Kubernetes resource reference, use the [upstream Argo Workflows documentation](https://argo-workflows.readthedocs.io/en/latest/).

## License

Apache 2.0.
See [LICENSE](LICENSE).
This project is a fork of [Argo Workflows](https://github.com/argoproj/argo-workflows), a Cloud Native Computing Foundation graduated project.
