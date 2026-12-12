#!/usr/bin/env bash
# Promote two verified platform digests into the release index. Print only the
# index digest.
#
# The digests come from the evidence records that hack/verify-release-image.sh
# wrote, never from the caller, so a digest without scan, signature and
# attestation evidence cannot be promoted. Both the dry run and the published
# tag must contain exactly those two digests.
set -euo pipefail

usage() {
  echo 'usage: hack/promote-release-index.sh --image IMAGE --tag TAG' \
    '--component NAME --evidence-dir DIR --identity URL --issuer URL' >&2
  exit 2
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --image) image=${2:?}; shift 2 ;;
    --tag) tag=${2:?}; shift 2 ;;
    --component) component=${2:?}; shift 2 ;;
    --evidence-dir) evidence=${2:?}; shift 2 ;;
    --identity) identity=${2:?}; shift 2 ;;
    --issuer) issuer=${2:?}; shift 2 ;;
    *) usage ;;
  esac
done
[[ -n ${image:-} && -n ${tag:-} && -n ${component:-} && -n ${evidence:-} \
  && -n ${identity:-} && -n ${issuer:-} ]] || usage
[[ $tag =~ ^[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$ ]] || usage

digests=()
for arch in amd64 arm64; do
  record="$evidence/$component-$arch.json"
  [[ -f $record ]] || {
    echo "missing evidence for $component/$arch: $record" >&2
    exit 1
  }
  # Every claim must describe this component, platform and signing identity.
  jq -e --arg component "$component" --arg image "$image" --arg arch "$arch" \
    --arg identity "$identity" --arg issuer "$issuer" '
    .component == $component and .image == $image and .platform == ("linux/" + $arch)
    and (.digest | test("^sha256:[0-9a-f]{64}$"))
    and .scan.result == "passed"
    and .sbom.format == "CycloneDX"
    and .signature.verified == true and .attestation.verified == true
    and .signature.subject == .digest and .attestation.subject == .digest
    and .attestation.sbom_sha256 == .sbom.sha256
    and .signature.identity == $identity
    and .signature.issuer == $issuer
  ' "$record" >/dev/null || {
    echo "evidence for $component/$arch is incomplete or describes another image" >&2
    exit 1
  }
  sbom="$evidence/$(jq -r .sbom.file "$record")"
  [[ -f $sbom && $(sha256sum "$sbom" | cut -d' ' -f1) == "$(jq -r .sbom.sha256 "$record")" ]] || {
    echo "attested SBOM for $component/$arch is missing or changed" >&2
    exit 1
  }
  digests+=("$(jq -r .digest "$record")")
done
amd=${digests[0]}
arm=${digests[1]}
[[ $amd != "$arm" ]] || {
  echo "both platforms resolve to $amd" >&2
  exit 1
}

check() {
  jq -e --arg amd "$amd" --arg arm "$arm" '
    (.manifests | length == 2) and
    any(.manifests[]; .digest == $amd and .platform.os == "linux" and .platform.architecture == "amd64") and
    any(.manifests[]; .digest == $arm and .platform.os == "linux" and .platform.architecture == "arm64")
  ' >/dev/null
}
docker buildx imagetools create --dry-run "$image@$amd" "$image@$arm" | check \
  || { echo "the staged index would not hold exactly $amd and $arm" >&2; exit 1; }
# Resolve a non-release reference, then use only the immutable digest for signing and promotion.
stage="stage-$(printf '%s\n' "$amd" "$arm" | sha256sum | cut -d' ' -f1)"
[[ $stage != "$tag" ]] || usage
docker buildx imagetools create --tag "$image:$stage" "$image@$amd" "$image@$arm" >&2
inspect() { docker buildx imagetools inspect "$1" --format '{{json .Manifest}}'; }
manifest=$(inspect "$image:$stage")
check <<<"$manifest" \
  || { echo "$image:$stage does not hold exactly $amd and $arm" >&2; exit 1; }
index=$(jq -r '.digest | select(test("^sha256:[0-9a-f]{64}$"))' <<<"$manifest")
[[ $index =~ ^sha256:[0-9a-f]{64}$ && $index != "$amd" && $index != "$arm" ]] || {
  echo "$image:$stage does not resolve to an index of $amd and $arm" >&2
  exit 1
}
cosign sign --yes "$image@$index" >&2
cosign verify --certificate-identity "$identity" --certificate-oidc-issuer "$issuer" "$image@$index" >&2

# Never replace a different approved release on rerun. Fail closed on registry errors.
if current=$(inspect "$image:$tag" 2>&1); then
  [[ $(jq -r '.digest' <<<"$current") == "$index" ]] || {
    echo "refusing to replace existing $image:$tag" >&2; exit 1
  }
else
  case "$current" in
    *'manifest unknown'*|*'MANIFEST_UNKNOWN'*|*': not found') ;;
    *) echo "cannot check $image:$tag: $current" >&2; exit 1 ;;
  esac
  # A single index source is copied verbatim by imagetools, not rebuilt from its children.
  docker buildx imagetools create --tag "$image:$tag" "$image@$index" >&2
fi
published=$(inspect "$image:$tag")
check <<<"$published"
[[ $(jq -r '.digest' <<<"$published") == "$index" ]] || {
  echo "$image:$tag differs from signed index $index" >&2; exit 1
}
echo "$index"
