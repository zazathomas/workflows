# Broker deployment profiles

Each directory holds one self-contained manifest for a single namespace and pool.
Apply the manifest that matches your trust domain; the profiles differ in limits and network policy, not in the broker protocol.

| Profile | Use | NetworkPolicy | ResourceQuota | Retention |
| --- | --- | --- | --- | --- |
| [evaluation](evaluation/broker.yaml) | A disposable cluster or a first trial | No | No | 24 hours |
| [standard](standard/broker.yaml) | A production pool of trusted job authors | Yes | Yes | 30 days |
| [restricted](restricted/broker.yaml) | Untrusted or regulated job authors | Yes | Yes | 30 days |

Before applying:

1. Replace the image with a verified digest from `docs/release.md`.
2. Create `runner-broker-database` (`url`), `runner-broker-tls` (`tls.crt`, `tls.key`), `runner-broker-plugin` (`token`), `runner-broker-admin` (`tokens.json`) and `runner-broker-credential-key` (`key`) in `runner-system`.
3. Run `argo-runner-broker migrate` with the new database URL.
4. Rename the `builds`, `ingress-nginx`, `database` and `kube-system` namespaces in the standard and restricted `NetworkPolicy` to yours, or remove the policy when your CNI does not enforce it.
5. Size or remove the `ResourceQuota` when other workloads share `runner-system`.

The standard and restricted manifests use a 30-day job retention and require digest-pinned runner images through the matching [runner policy](../../runners/profiles/).
The evaluation manifest allows image tags and egress, and it accepts an unenforced workspace quota; use it only for a disposable installation.

Every profile keeps one replica and annotates multi-replica support as provisional until the Phase 4 recovery tests pass.
Keep the credential-key Secret in a backup set separate from the database and restrict access to both.
[The deployment profiles guide](../../../docs/runner-profiles.md) covers TLS, backups, component health, upgrade and rollback.
