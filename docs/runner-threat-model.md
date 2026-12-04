# Remote runner threat model

The [standalone runner broker](runner-broker.md), its PostgreSQL database, and the key it reads from `BROKER_CREDENTIAL_KEY_FILE` are trusted components.
Each broker deployment serves one approved namespace and pool.
A broker or plugin credential compromise allows job submission within that trust domain.

- The stock Argo agent authenticates to the loopback plugin with its per-pod token; the plugin uses a separate scoped credential to call the broker over verified HTTPS.
- Restrict pod creation, pod patches, Secret references, agent pod access, plugin ConfigMaps, and `workflowtasksets/status` in workflow namespaces. Users who can obtain the plugin credential can submit directly to the broker.
- Enrollment consumes a hashed, expiring, single-use pool token in the same transaction that stores the worker key. Workers sign requests with Ed25519; the broker records nonces in PostgreSQL so replicas share replay protection.
- A worker can read and report results for its current claims. A later attempt replaces its claim token, and the broker rejects stale writes. Jobs have at-least-once execution semantics.
- The broker accepts bounded inline artifacts rather than user-selected storage endpoints and does not read Kubernetes Secrets. Neither the broker nor remote workers receive Kubernetes credentials.
- The broker stores [named credentials](runner-broker.md#manage-credentials) encrypted in its database. The database and the broker's key together reveal every value, so back them up as a pair and restrict both to the broker and its operator. Without the key the broker refuses every credential request instead of handing out a job that cannot receive its values.
- A pool token or a plugin credential lets its holder request, by name, any credential registered for that pool inside a submitted job. The admin API returns only metadata, so the holder cannot read values, but a job it submits receives the values in its environment. Register a credential only when every job author in the pool may use it.
- The runner policy `credentials` allow-list is the last control on which names a host accepts. A job that names a credential the runner does not allow fails before any container is created.
- Job containers can read every injected value, and `docker inspect` on the host shows them. Request a credential only from a trusted template, and keep host access limited to operators. Redaction removes the plain values from streamed logs; it does not stop a job from encoding or exporting a value it can read.
- Workers run pinned images with a local registry policy, no job socket mount, dropped capabilities, and an isolated network by default. A Docker daemon and its host remain part of the trust boundary; use dedicated or disposable workers for untrusted jobs.
- Docker volume limits depend on the storage backend. Test that workspace, CPU, memory, PID, and network limits are enforced on the chosen runtime.
- Never log request queries, bodies, or credentials. Artifact and log requests carry job tokens in the query for runner protocol compatibility.
