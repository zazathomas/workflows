#!/usr/bin/env bash
# Promote the verified server platform digests. Print only the index digest.
# Thin server entry point; hack/promote-release-index.sh holds the procedure.
set -euo pipefail
image=${1:?image repository is required}
tag=${2:?destination tag is required}
evidence=${3:?evidence directory is required}
exec bash "$(dirname -- "$0")/promote-release-index.sh" \
  --image "$image" --tag "$tag" --component server --evidence-dir "$evidence"
