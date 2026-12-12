#!/usr/bin/env bash
# Verify one staged platform digest and write its evidence record.
#
# The record is written only after every check passes, so it proves that the
# exact digest was scanned, signed and attested by the expected identity:
#   <evidence-dir>/<component>-<arch>.json
# A failed verification exits non-zero and leaves no record behind: an
# earlier record for the same platform is removed before verification starts.
# Invalid arguments exit with usage before anything is read or removed.
set -euo pipefail

scanner=aquasec/trivy:0.67.2@sha256:\
e2b22eac59c02003d8749f5b8d9bd073b62e30fefaef5b7c8371204e0a4b0c08
cache=

usage() {
  echo 'usage: hack/verify-release-image.sh --image IMAGE --component NAME' \
    '--arch amd64|arm64 --digest sha256:HEX --identity URL --issuer URL' \
    '--evidence-dir DIR [--scanner IMAGE] [--scanner-cache DIR]' >&2
  exit 2
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --image) image=${2:?}; shift 2 ;;
    --component) component=${2:?}; shift 2 ;;
    --arch) arch=${2:?}; shift 2 ;;
    --digest) digest=${2:?}; shift 2 ;;
    --identity) identity=${2:?}; shift 2 ;;
    --issuer) issuer=${2:?}; shift 2 ;;
    --evidence-dir) evidence=${2:?}; shift 2 ;;
    --scanner) scanner=${2:?}; shift 2 ;;
    --scanner-cache) cache=${2:?}; shift 2 ;;
    *) usage ;;
  esac
done
[[ -n ${image:-} && -n ${component:-} && -n ${digest:-} && -n ${identity:-} \
  && -n ${issuer:-} && -n ${evidence:-} ]] || usage
[[ $image =~ ^[a-z0-9./_-]+$ && $component =~ ^[a-z-]+$ ]] || usage
[[ $arch == amd64 || $arch == arm64 ]] || usage
[[ $digest =~ ^sha256:[0-9a-f]{64}$ ]] || usage

die() {
  echo "release image verification failed: $*" >&2
  exit 1
}

target="$image@$digest"
# Docker treats a relative bind source as a named volume, so the SBOM would
# be written into the volume instead of the evidence directory.
mkdir -p "$evidence" "${cache:-$evidence/trivy-cache}"
evidence=$(cd "$evidence" && pwd)
cache_args=(-v "$(cd "${cache:-$evidence/trivy-cache}" && pwd):/root/.cache")
record="$evidence/$component-$arch.json"
sbom="$evidence/sbom-$component-$arch.cdx.json"
rm -f "$record"

# Pull the immutable digest and confirm the daemon really holds that platform.
docker pull --platform "linux/$arch" "$target" >&2
platform=$(docker image inspect --format '{{.Os}}/{{.Architecture}}' "$target")
[[ $platform == "linux/$arch" ]] \
  || die "$target is $platform, not linux/$arch"
docker image inspect --format '{{json .RepoDigests}}' "$target" \
  | jq -e --arg t "$target" 'index($t) != null' >/dev/null \
  || die "$target was not pulled by its own digest"

# Scan the same image; a HIGH or CRITICAL finding fails the release.
set +e
docker run --rm -v /var/run/docker.sock:/var/run/docker.sock \
  "${cache_args[@]}" "$scanner" image --image-src docker --scanners vuln \
  --severity HIGH,CRITICAL --exit-code 1 "$target" >&2
scan=$?
set -e
[[ $scan -eq 0 ]] || die "scan exit $scan"
rm -f "$sbom"
docker run --rm -v /var/run/docker.sock:/var/run/docker.sock \
  "${cache_args[@]}" -v "$evidence:/artifacts" "$scanner" \
  image --image-src docker --format cyclonedx \
  --output "/artifacts/$(basename "$sbom")" "$target" >&2
jq -e '.bomFormat == "CycloneDX"' "$sbom" >/dev/null \
  || die "no CycloneDX SBOM for $target"
sbom_sha256=$(sha256sum "$sbom" | cut -d' ' -f1)

# Sign and attest the digest, then read back what the registry and the
# transparency log verify: identity, issuer and subject digest.
cosign sign --yes "$target" >&2
cosign attest --yes --predicate "$sbom" --type cyclonedx "$target" >&2
signature=$(cosign verify -o json \
  --certificate-identity "$identity" --certificate-oidc-issuer "$issuer" \
  "$target" 2>/dev/null | jq -ce '
    map(.critical.image."docker-manifest-digest" // .target.digest)
    | select(length > 0)')
[[ $(jq -r --arg d "$digest" 'all(. == $d)' <<<"$signature") == true ]] \
  || die "no verified signature for $digest"

# At least one attestation must carry the SBOM that was just generated for
# this digest. A rerun leaves older valid attestations for the same digest in
# the registry, which do not block promotion, while any verified attestation
# for another digest or predicate type does.
attestations=$(cosign verify-attestation -o json --type cyclonedx \
  --certificate-identity "$identity" --certificate-oidc-issuer "$issuer" \
  "$target" 2>/dev/null | jq -cs --arg d "${digest#sha256:}" --slurpfile sbom "$sbom" '
    [.[] | .payload | @base64d | fromjson
     | {predicateType, digest: .subject[0].digest.sha256,
        sbom: ((.predicate | type) == "object" and .predicate == $sbom[0])}]
    | select(length > 0)')
[[ $(jq -r --arg d "${digest#sha256:}" \
  'all(.predicateType == "https://cyclonedx.org/bom" and .digest == $d) and any(.sbom)' \
  <<<"$attestations") == true ]] \
  || die "no verified CycloneDX attestation of this SBOM for $digest"

jq -n \
  --arg component "$component" --arg image "$image" --arg arch "$arch" \
  --arg digest "$digest" --arg scanner "$scanner" --arg sbom "$(basename "$sbom")" \
  --arg sbom_sha256 "$sbom_sha256" --arg identity "$identity" --arg issuer "$issuer" \
  '{
     component: $component, image: $image, platform: ("linux/" + $arch),
     digest: $digest,
     scan: {scanner: $scanner, result: "passed"},
     sbom: {file: $sbom, format: "CycloneDX", sha256: $sbom_sha256},
     signature: {identity: $identity, issuer: $issuer, subject: $digest, verified: true},
     attestation: {type: "https://cyclonedx.org/bom", subject: $digest,
                   sbom_sha256: $sbom_sha256, verified: true}
   }' > "$record"
echo "Verified $target ($platform)"
