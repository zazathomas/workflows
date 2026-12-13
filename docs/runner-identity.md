# Verify remote submissions with an external issuer

This guide adds opt-in, independently verified workload identity to a dedicated broker pool.
The broker asks an external HTTPS issuer about each plugin submission before it changes queue state.
The issuer holds the authoritative workflow and task records; the broker holds only the pinned public keys that verify the issuer's short-lived assertion.
This guide describes the current fork revision and assumes PostgreSQL 17 and an issuer you run.

## What it proves and what it does not

The broker proves that an independent service asserted the workflow UID, node, retry, operation, submission digest, namespace, pool, and authoritative identity fields for this exact request.
It proves the assertion is fresh, single-use, signed by a pinned key, and addressed to this broker audience.
It does not prove that the workflow author is trustworthy, that the job image is safe, or that a compromised plugin token cannot ask for a different workflow.
The issuer is inside the trust boundary: a compromised issuer can authorize any submission in the pools that pin its keys.
Keep the issuer, its signing keys, and its authoritative records under separate operator control from the broker database and job authors.

## Configure a verified pool

Set these variables on the broker Deployment, alongside the existing database, TLS, plugin, admin, and credential settings.
The example manifest is [`deploy/runner-broker/identity-broker.yaml`](../deploy/runner-broker/identity-broker.yaml).

| Variable | Purpose |
| --- | --- |
| `BROKER_IDENTITY_MODE` | `required` verifies every plugin submission; empty or `off` keeps the legacy behaviour. The other identity variables are ignored in legacy mode, so rollback is one setting. |
| `BROKER_IDENTITY_ISSUER` | Exact HTTPS endpoint the broker posts to and the exact `iss` claim every assertion must carry, such as `https://issuer.runner-system.svc:8443/v1/assert`. User info, a query, and a fragment are refused; redirects are never followed. |
| `BROKER_IDENTITY_AUDIENCE` | Exact `aud` claim assertions must carry, such as `argo-runner-broker`. Use a different audience for each broker deployment. |
| `BROKER_IDENTITY_KEY_FILE` | File of pinned Ed25519 public keys, one `keyID:base64` pair per line. Blank lines and `#` comments are allowed, up to 16 keys are accepted, and the broker re-reads the file on `SIGHUP`. |
| `BROKER_IDENTITY_TOKEN_FILE` | Optional file with a bearer credential the broker presents to the issuer. The broker re-reads it on every exchange, so an external rotation takes effect without a restart; an unreadable, empty, oversized, or invalid replacement fails the exchange closed. Its value is never sent to workers, stored with a submission, or logged. |
| `BROKER_IDENTITY_TIMEOUT` | One exchange with the issuer, from `100ms` to `5s`; default `2s`. |
| `BROKER_CA_FILE` or `BROKER_CA_PEM` | Private CA bundle for the issuer's certificate, supplementing system roots. Never disable TLS verification. |

`BROKER_IDENTITY_MODE=required` fails at startup when the issuer, audience, key file, or pinned keys are missing or unusable.
It also fails when the timeout is out of range or the CA bundle is invalid.
The broker never starts a required pool in an unverified state and never falls back to legacy operation during an outage.

Create the identity Secret in `runner-system` so the broker mounts keys, token, and CA:

```bash
kubectl -n runner-system create secret generic runner-broker-identity \
  --from-file=keys=identity-keys.txt \
  --from-file=token=issuer-token \
  --from-file=ca.crt=issuer-ca.pem
```

`identity-keys.txt` contains only public keys, for example:

```text
# public keys only; during rotation keep the old key beside the new one
issuer-2026-12:<base64 32-byte Ed25519 public key>
```

The private signing key stays with the issuer.
Never place it in the broker Secret, the broker image, a workflow, or a worker host.

## External issuer contract

The broker makes exactly one bounded HTTPS `POST` per plugin submission.
The body carries no input bytes, environment values, credentials, plugin token, or Kubernetes credential:

```json
{
  "challenge": "<64 lowercase hex characters, fresh for this exchange>",
  "namespace": "builds-pilot",
  "pool": "pilot",
  "workflow": {"uid": "f7d9...", "name": "release-abc", "namespace": "builds-pilot"},
  "node": "release-abc.remote",
  "retry": 0,
  "operation": "operation-1",
  "digest": "<lowercase hex SHA-256 of the exact broker submission body>",
  "serviceAccount": "deploy-bot",
  "template": "release-pipeline",
  "creator": "alice"
}
```

The issuer must reject a workflow UID, node, retry, operation, namespace, or pool it does not find in its own authoritative records.
It must derive `serviceAccount`, `template`, and `creator` from those records, not from the request; the broker compares all three, and only `serviceAccount` and `template` participate in credential allowlists.
The agent forwards only what the workflow payload carries: `serviceAccount` from `spec.serviceAccountName`, `template` from the WorkflowTemplate or CronWorkflow label, and `creator` from the creator label.
A stock agent can forward an empty value when the workflow omits a field, and the submission is rejected only when that empty value differs from the issuer's authoritative value; it is not rejected merely because it is empty.
The `digest` is the SHA-256 of the exact submission body the broker validated.
The issuer must compare it with an approved digest it holds independently, such as one recorded when it authorized the workflow and task, or computed from the same canonical template and resolved parameters.
It must not sign the digest it receives without that comparison: a changed image, command, argument, credential name, or input changes the digest and must be refused even when the workflow UID and node are real.
The issuer must return `200` with a compact JWS:

```json
{"assertion": "eyJhbGciOiJFZERTQSIsImtpZCI6Imlzc3Vlci0yMDI2LTEyIn0..."}
```

The broker accepts only the compact JWS serialization, and `alg: EdDSA` and `kid` must be in the signed protected header; `kid` must name one of the broker's pinned keys.
The payload must contain exactly these claims:

| Claim | Required value |
| --- | --- |
| `iss` | The exact configured `BROKER_IDENTITY_ISSUER`. |
| `aud` | The exact configured `BROKER_IDENTITY_AUDIENCE`. |
| `iat`, `exp` | Unix seconds. `exp` must be strictly after the broker's current time and after `iat`, the lifetime at most 2 minutes, and `iat` at most 30 seconds in the future. |
| `challenge` | The exact `challenge` from the request. |
| `nonce` | A single-use value of 16 to 128 characters from `[A-Za-z0-9_-]`. Generate a new one for every assertion. |
| `namespace`, `pool` | The exact request values. |
| `workflow` | The exact `uid`, `name`, and `namespace` from the request. |
| `node`, `retry`, `operation`, `digest` | The exact request values. `operation` must be nonempty. |
| `serviceAccount`, `template`, `creator` | The authoritative values from the issuer's records, which must equal the values the broker submitted or the request is rejected. |

The issuer must answer `200` only after it has verified the workflow, authorized task, and approved digest against its records.
A required pool also rejects a submission with an empty `operationKey` before it contacts the issuer, so the signed operation is never empty.
Return `429` or any `5xx` for a temporary failure; the broker classifies it as an outage, answers the plugin `503`, and queues nothing.
Return `400`, `401`, `403`, `404`, or `422` for a refusal or bad broker configuration; the broker classifies it as a rejection and queues nothing.
Any other status is a rejection.
Do not return the assertion in an error body, and do not log request bodies or assertions.

The issuer should authenticate the broker independently, and a short-lived provider credential is preferable where the platform supports one, for example workload identity or OIDC federation.
This fork supports an optional static bearer token from `BROKER_IDENTITY_TOKEN_FILE`.
The broker re-reads that file on every exchange, so an operator or an external credential helper can rotate it without a restart.
An unreadable, empty, oversized, or invalid replacement fails the exchange closed with `503`; the broker never retries with the previous token and never sends the request unauthenticated.
The broker does not acquire, refresh, or rotate provider credentials itself, so short-lived provider credentials belong to the issuer's own trust domain or to an external helper that rewrites this file.
With no token file configured, the broker sends no `Authorization` header, which is appropriate only when the issuer authenticates the broker by another means such as mTLS.
Mount a static token from a Secret, keep it out of logs, and rotate it with the issuer.
The issuer must not rely on worker self-reports such as worker labels, local policy limits, or claimed host capabilities; those are advisory and can be set by the worker operator.
Use them to explain a refusal, never to grant authorization.

## Challenge, replay, and idempotent polling

The broker creates a fresh unpredictable 32-byte challenge for every exchange, so an assertion captured from one request does not verify another request.
The assertion nonce is recorded in PostgreSQL with its expiry before the submission is queued.
The `(scope, nonce)` primary key is shared by every broker replica, so replaying an assertion through another replica is rejected.
An expired nonce record may be replaced by a fresh assertion that reuses the nonce, and maintenance prunes expired records in bounded batches.
Every plugin poll obtains a new challenge and a new assertion, so normal idempotent polling keeps returning the same job without weakening replay protection.
The broker never queues, refreshes, or expires a job until verification and nonce consumption succeed.

## Permissions and trust boundaries

The broker needs outbound HTTPS to the issuer and no Kubernetes API access; the example Deployment sets `automountServiceAccountToken: false`.
The issuer needs read access to the workflow objects or to the separate system of record that authorizes them.
Grant that access to the issuer's service account, not to the broker or to workers.
The plugin and workers never receive the assertion, the challenge, the nonce, or the issuer token.
The broker stores assertions in memory only: they are absent from the job request, the worker claim, logs, errors, and the fleet snapshot.
The issuer's signing key and the broker's pinned public keys rotate independently, and only public keys are mounted on the broker.

A caller who holds the plugin token can still ask the broker to submit an arbitrary workflow and task.
The issuer must therefore authorize the workflow UID and node against its records on every exchange; it must not merely sign what the client says.
Keep the plugin token, the plugin ConfigMap, and the agent pod out of reach of workflow authors as described in the [remote runner threat model](runner-threat-model.md).

## Migrate a dedicated pool

Start with a new empty pool: no queued, claimed, or recently finished legacy jobs, and no submissions in flight.
Do not convert a pool that still has legacy jobs, because a required replica will not accept them when the controller polls and they cannot be verified retroactively.
Roll out `BROKER_IDENTITY_MODE=required` to every replica together while the pool receives no submissions.
Never run required and legacy replicas of the same namespace and pool at the same time: a legacy replica accepts unverified submissions into the shared queue.
Submit a test workflow only after every replica reports required mode, and confirm that the issuer receives its digest.

## Rotate issuer keys

Use an overlap so no submission is rejected during the change:

1. Add the issuer's new public key to `BROKER_IDENTITY_KEY_FILE` beside the old one and update the Secret.
2. Send each broker replica `SIGHUP` as described in the [broker guide](runner-broker.md#scoped-admin-tokens); the broker keeps the last good keys if the file is invalid.
3. Switch the issuer to the new private key and key ID.
4. Remove the old public key from the file and send `SIGHUP` again after the issuer has stopped using it.

A malformed or unreadable key file leaves the current keys in place and logs the reason without echoing key material.
A removed key is rejected immediately after the reload, even when its signature is otherwise valid.

## Rollback to legacy operation

Drain the pool and wait until it has no queued or claimed jobs, then set `BROKER_IDENTITY_MODE=off` (or remove the variable) on every replica together and restart them.
The other identity variables are ignored, and the pool returns to the legacy behaviour of accepting any validated submission that presents the plugin token.
Never roll back only some replicas: the legacy replicas accept unverified submissions into the shared queue, so a mixed pool has no usable verification boundary.
Keep the pool empty until every replica reports legacy mode, then remove the identity Secret when it is no longer needed.
Assertions are never stored with jobs, so no database migration is needed to roll back.
Do not use legacy mode as a response to an issuer outage: an outage fails closed and the workflow node retries or fails by its deadline.

## Replica diagnostics and capacity

Read each replica's authenticated `GET /v1/admin/health` with a `fleet:read` token, not just the load-balanced address.
The `identity` object reports the effective `mode` (`off` or `required`), key count, last accepted submission and last successful key reload in Unix seconds (zero means not yet observed).
It also gives cumulative accepted, rejected, unavailable, storage-error and busy counters, cumulative verification milliseconds, inflight submissions and capacity.
Counters reset on restart and include no issuer credentials or workflow identifiers.
Verification includes durable nonce consumption. The health read does not contact the issuer.
A required replica reserves 32 separate admission slots for submission and polling, outside the worker request budget.
Excess submissions receive 429, and an interrupted response body or timeout receives 503 even after headers arrive. Malformed complete responses remain rejections.

## Independent record issuer for a pilot

Use [the issuer deployment](../deploy/runner-broker/identity-issuer.yaml) with [the broker example](../deploy/runner-broker/identity-broker.yaml) and a supported upstream 4.1.x installation.
The same binary runs as a separate `issuer /config/issuer.json` process without a database connection or Kubernetes token.
An independent approval system must supply the authorized records; the issuer does not discover approvals from Kubernetes or sign arbitrary broker requests.
Use different operators and Secret access for the issuer and broker. Restrict ingress to the broker.

1. In `runner-system` provision `runner-issuer-signing` with an Ed25519 PKCS8 PEM at `issuer.pem`, and `runner-issuer-tls` with a certificate for `issuer.runner-system.svc` and its TLS key.
2. Provision `runner-issuer-auth` with the `token` key, matching the separate bearer file mounted by the broker. Use an external helper to rotate both copies.
3. Provision `runner-issuer-approvals` with `records.json`: a nonempty JSON array of objects with `expires` (UTC RFC3339) and `request` (the complete request object above, including an empty string for `challenge`).
   Compute `digest` in the trusted approval pipeline from the exact approved submission bytes, not from a broker request.
   Include retry zero and any empty identity fields explicitly. Give records enough lifetime for the final plugin poll.
4. Replace the example image with the approved broker digest. Pin `pilot-1` and the matching issuer CA on the broker.
   Apply the issuer manifest before enabling the required broker. The issuer signs for at most 60 seconds and never past record expiry.
5. Restart the issuer after replacing its manifest or signing key; use the overlapping public key rotation procedure above.
   To roll back, drain the pilot first, then restore the previous issuer configuration, matching keys and image. Do not downgrade the trust boundary during an outage.

The manifest is a small static pilot integration, not a general admission controller.
Run `go test ./runner/broker -run TestPostgresRecordIssuer -bench BenchmarkVerifiedPolling -benchtime=500x -benchmem` inside the Go container with a disposable `BROKER_TEST_DATABASE_URL`.

## Runnable example

1. Provision PostgreSQL, run `argo-runner-broker migrate` with the identity pool's database DSN, and create the TLS, plugin, admin, credential-key, and identity Secrets in `runner-system`.
2. Generate the issuer key pair with OpenSSL, keep the private key on the issuer, and publish the raw 32-byte public key in `identity-keys.txt`:

   ```bash
   openssl genpkey -algorithm ED25519 -out issuer.pem
   openssl pkey -in issuer.pem -pubout -outform DER | tail -c 32 | base64
   ```

3. Replace the example image, Service hostname, issuer URL, and Secrets in [`deploy/runner-broker/identity-broker.yaml`](../deploy/runner-broker/identity-broker.yaml), then apply it:

   ```bash
   kubectl apply -f deploy/runner-broker/identity-broker.yaml
   ```

4. Install the plugin ConfigMap for the `builds-pilot` namespace and set `BROKER_POOL` to `pilot` and `BROKER_URL` to `https://runner-broker-pilot.runner-system.svc:8443`, following [Install for one trust domain](runner-broker.md#install-for-one-trust-domain).
5. Submit a workflow whose remote step uses the `pilot` pool:

   ```yaml
   - name: remote
     plugin:
       runner:
         node: "{{node.name}}"
         operationKey: remote-step
         pool: pilot
         image: docker.io/library/busybox@sha256:a7dbc319b1438115a207e11930dc4bb3e643dcb3ec0bdd694bb36cd8fad289ec
         command: [sh, -c]
         args: [echo ok]
         timeout: 5m
   ```

   `node`, `operationKey`, and `retry` are the plugin fields the broker validates with the rest of the stock runner template, and `operationKey` must be nonempty in a required pool.

6. Watch the node message. A healthy issuer queues the step; an outage leaves it Running and retries, while a refusal fails it with the plugin's generic `broker rejected the remote step` message and no queue row.

The independent test issuer in [`runner/broker/identity_test.go`](../runner/broker/identity_test.go) is a runnable reference implementation of the contract, including authoritative records, TLS, signed assertions, stale and replayed assertions, and key rotation.
Run it with:

```bash
go test ./runner/broker -run 'TestIdentityVerifier|TestPostgresIdentity'
```

The PostgreSQL cases need `BROKER_TEST_DATABASE_URL` pointing at a disposable database.
