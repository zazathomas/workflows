# Release workflows

The release workflow publishes from `https://github.com/zazathomas/workflows` and refuses to run under any other repository name.
Tooling fetches upstream tags and release assets from the public Argo Workflows repository, so no extra remote is needed.

The image is tested against every release in [the compatibility matrix](compatibility.md); the API snapshot's baseline is upstream Argo Workflows **v4.1.6**.
One image covers all of them, so a release tag names the newest upstream release it targets.

Merge and verify the CI checks on the default branch first: Go tests, the per-release API contract, UI unit, lint, and browser tests, and the production image build with its runtime vulnerability scan.
Dev and build dependencies are scanned by the nightly run, which also rescans the image.
The release workflow first validates the tag format, repository name, and commit's presence on the default branch before starting the full compatibility matrix.
It then builds each image with release-tag metadata, verifies and attests each platform digest, then signs and verifies the staged index before publishing its release tag.

## Release tags

Tag with the upstream version it targets, such as `4.1.6`.
The guard rejects anything that is not `x.y.z` or `x.y.z.fix`, so a branch name or scratch tag cannot publish by accident.
The tag becomes the image tag and the reported version: `ghcr.io/zazathomas/workflows:4.1.6` reports `argo: 4.1.6`.
For a fork-only fix on an already released upstream version, publish a fourth component such as `4.1.6.1`.
Each image is a two-platform index for `linux/amd64` and `linux/arm64` (cluster conformance runs on `linux/amd64` only).
State the tested upstream range in the release notes and pin the digest when deploying: the tag only records which release produced the image.

One release procedure builds all three images and requires approval of the `production` GitHub Actions environment for each.

| Component | Dockerfile | Image |
| --- | --- | --- |
| Server | `Dockerfile` | `ghcr.io/zazathomas/workflows:<tag>` |
| Runner | `Dockerfile.runner` | `ghcr.io/zazathomas/workflows-runner:<tag>` ([runners](runners.md)) |
| Broker | `Dockerfile.runner-broker` | `ghcr.io/zazathomas/workflows-runner-broker:<tag>` ([broker](runner-broker.md)) |

## How a release is verified

Each component follows the same steps independently.
A failed scan, signing or signature verification leaves its final tag untouched.

1. Build each architecture once and push it by digest, without a tag.
   The cache scopes stay per component and architecture, so a release reuses the branch CI cache.
2. For each platform digest, `hack/verify-release-image.sh` pulls the exact digest, confirms the pulled image reports that platform and digest, and scans it for `HIGH` or `CRITICAL` vulnerabilities.
3. The script generates the digest's CycloneDX SBOM, signs the digest, and attaches the SBOM as an attestation.
4. It then verifies the signature and the attestation against the expected identity, the workflow file for this release tag, and the GitHub OIDC issuer, and checks that each verified payload names the same digest as its subject.
   At least one attested predicate must equal the SBOM that was just generated, so an older or foreign SBOM stored beside the digest does not count.
   A rerun leaves the previous attestation for the same digest in place; it does not block promotion, while an attestation for another digest does.
5. Only after all of these pass does it write the platform's evidence record: digest, platform, scanner, SBOM checksum, identity, issuer, and verified subjects.
   The run keeps the evidence records and SBOMs of every platform as the `release-evidence-<component>` artifact.
6. `hack/promote-release-index.sh` reads the two evidence records, rejects a missing or incomplete record, a record verified for another signing identity, and an SBOM that no longer matches its checksum, and requires a dry run of the index to hold exactly those two digests with their platforms.
   It creates a `stage-<hash>` index from those digests, checks both platform entries and resolves the immutable index digest.
7. The script signs the index digest and verifies the signature against the same identity and issuer.
8. It copies that exact index by digest to the final tag and checks the registry returns the signed digest and both expected platforms.
   A rerun accepts an identical tag and refuses to replace a different digest.
   Keep release-tag writers restricted to the serialized workflow because checking and creating a registry tag are separate operations.

A staging tag alone does not indicate approval.
Exclude `stage-*` from deployment automation and expire unused staging tags under the registry retention policy.

## Verify a release

Verify the signed index of each image with its `INDEX_DIGEST`.
Use `docker buildx imagetools inspect --raw IMAGE@INDEX_DIGEST` to find the manifest digest for your platform.
Verify that platform's CycloneDX attestation with `PLATFORM_DIGEST`; every platform digest carries its own attestation before its index is tagged.

```bash
cosign verify \
  --certificate-identity-regexp '^https://github.com/zazathomas/workflows/.github/workflows/release.yaml@refs/tags/' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  ghcr.io/zazathomas/workflows@sha256:INDEX_DIGEST
cosign verify-attestation --type cyclonedx \
  --certificate-identity-regexp '^https://github.com/zazathomas/workflows/.github/workflows/release.yaml@refs/tags/' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  ghcr.io/zazathomas/workflows@sha256:PLATFORM_DIGEST
```

Run the same commands with `workflows-runner` and `workflows-runner-broker` in place of `workflows`.
The attestation payload names the platform digest as its subject, so an attestation for another digest does not verify as this one.

## Rehearse a failed gate

The release gates fail closed, and you can show each refusal locally without a registry.
`hack/tests/release-gates.test.js` replaces `docker` and `cosign` with stubs and runs the real scripts against them.
It covers a failed scan, a digest pulled as the wrong platform, a signature or attestation for another subject, missing or altered evidence, and an index that holds a foreign, missing, or swapped digest, and checks that none of them reaches the step that tags or signs an index.
Run it in the Node container:

The test also runs the workflow's own scan and promotion steps against the stubs, so it needs the UI dependencies.

```bash
docker run --rm -v "$PWD":/src -v workflows-ui-nm:/src/ui/node_modules -w /src node:24-alpine \
  sh -ec 'apk add --no-cache git bash jq; test -d ui/node_modules/yaml || yarn --cwd ui install --frozen-lockfile; \
    node --test hack/tests/release-gates.test.js'
```

For a registry rehearsal, use an isolated staging repository, a disposable tag and the same two platform digests throughout.
Run the verification steps with the staging identity and issuer, then remove one platform’s JSON evidence record from the staging workspace.
Run the promotion step and confirm that it exits with a missing-evidence error and that `docker buildx imagetools inspect IMAGE:TAG` still reports no such tag.
Do not push a production tag to test a refusal: other components can still publish independently.

## Practicalities

Protect release tags and require approval for the `production` GitHub Actions environment before creating one.
Enable GitHub Actions to write the GHCR package, and enable private vulnerability reporting.
Restrict access to the repository and the package, and review scan results before deploying.

To move the upstream baseline: sync the release's filtered Go and generated API snapshot via [the upstream sync guide](upstream-sync.md), register the release and new baseline in `hack/upstream-versions.json`, run `make upstream-contract`, and let the compatibility matrix pass for it.
Review auth, archive, artifact, and workflow semantics against the release, and do not claim a new baseline before the cluster-backed matrix passes with it.

## Rollback

Roll back by deploying the previous signed digest, keeping the controller, executor, and CRDs on a release the restored image lists.
Each image's tag records only which release produced the image, so deploy `IMAGE@sha256:INDEX_DIGEST` rather than a tag.

1. Find the previous release tag and confirm its index digest with `docker buildx imagetools inspect IMAGE:TAG`.
2. Verify that digest with the `cosign verify` command above before deploying it.
3. Roll the server, runner, and broker back together, so all three images come from one release.
4. Drain the broker before you return to a previous server image, as [the broker guide](runner-broker.md) describes.

If the final registry read-back fails, the release tag may already exist.
Verify the index digest and its signature independently before deploying.
Do not use an unconfirmed tag as a rollback target.
Never roll back to an image without a verified signature and attestation.
