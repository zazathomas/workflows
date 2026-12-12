#!/bin/sh
# Measure the cost of the Job conflict read (docs/job-concurrency.md) inside
# the pinned Go container: a seeded long history of one Job is read in one
# response, as the server read it before pagination, and page by page, for
# on-conflict=reject and on-conflict=replace.
#
# Usage:
#   hack/phase2-jobs/run.sh smoke [results-dir]
#   hack/phase2-jobs/run.sh full [results-dir]
#
# smoke measures a 1,000-run history; full adds a 10,000-run history. The
# measurement fails on a correctness violation, never on a timing. Without a
# results directory the results go to a temporary directory removed at exit;
# give one to keep them, as `run.sh full hack/phase2-jobs/results` does to
# renew the committed reference.
#
# Needs Docker. Nothing is installed on the host: the repository is mounted
# read-only and only the two named Go module and build caches persist.
# PHASE2_JOBS_KEEP=1 keeps temporary results for inspection.

set -eu

mode=${1:-smoke}
case $mode in
smoke | full) ;;
*)
	echo "usage: $0 smoke|full [results-dir]" >&2
	exit 2 ;;
esac

repo=$(cd -- "$(dirname -- "$0")/../.." && pwd)
# The Go image is the server image's builder stage, digest included, as the
# Phase 1 baseline pins it.
go_image=$(grep -E '^FROM --platform=\$BUILDPLATFORM golang:[^@ ]+@sha256:[0-9a-f]{64} AS builder$' "$repo/Dockerfile" | awk '{print $3}' | head -n 1)
if [ -z "$go_image" ]; then
	echo 'Dockerfile no longer names a digest-pinned golang builder image' >&2
	exit 1
fi

cpu_limit=${PHASE2_JOBS_CPU_LIMIT:-4}
memory_bytes=${PHASE2_JOBS_MEMORY_BYTES:-4294967296}
seed=${PHASE2_JOBS_SEED:-20261212}
mod_volume=${PHASE2_JOBS_GO_MOD_CACHE:-workflows-go-mod}
build_volume=${PHASE2_JOBS_GO_BUILD_CACHE:-workflows-go-cache}

results=${2:-}
if [ -n "$results" ]; then
	mkdir -p "$(dirname -- "$results")"
	parent=$(cd -- "$(dirname -- "$results")" && pwd)
	out_dir="$parent/$(basename -- "$results")"
	mkdir -p "$out_dir"
else
	out_dir=$(mktemp -d "${TMPDIR:-/tmp}/phase2-jobs-$mode.XXXXXX")
fi

cleanup() {
	if [ -z "$results" ] && [ "${PHASE2_JOBS_KEEP:-}" != 1 ]; then
		rm -rf "$out_dir"
	fi
}
trap cleanup EXIT

# What the measurement reports about itself: the commit, whether the tree
# differs from it, and a digest of the production code it exercised.
revision=$(git -C "$repo" rev-parse HEAD)
tree=clean
if [ -n "$(git -C "$repo" status --porcelain)" ]; then
	tree=dirty
fi

docker run --rm --name "phase2-jobs-$$" --network none \
	--cpus "$cpu_limit" --memory "$memory_bytes" \
	--mount "type=bind,src=$repo,dst=/src,readonly" \
	--mount "type=volume,src=$mod_volume,dst=/go/pkg/mod" \
	--mount "type=volume,src=$build_volume,dst=/root/.cache/go-build" \
	--mount "type=bind,src=$out_dir,dst=/results" \
	-w /src \
	-e HOME=/root -e GOTOOLCHAIN=local -e CGO_ENABLED=0 \
	-e GOFLAGS="-mod=readonly -tags=kubernetes_protomessage_one_more_release -p=$cpu_limit" \
	-e GOMAXPROCS="$cpu_limit" \
	-e PHASE2_JOBS_OUT=/results -e PHASE2_JOBS_PROFILE="$mode" -e PHASE2_JOBS_SEED="$seed" \
	-e PHASE2_JOBS_IMAGE="$go_image" -e PHASE2_JOBS_CPU_LIMIT="$cpu_limit" \
	-e PHASE2_JOBS_MEMORY_BYTES="$memory_bytes" \
	-e PHASE2_JOBS_REVISION="$revision" -e PHASE2_JOBS_TREE="$tree" \
	"$go_image" sh -c '
		set -eu
		PHASE2_JOBS_SUBJECT_DIGEST=sha256:$(sha256sum server/workflow/job_concurrency.go | cut -d" " -f1)
		export PHASE2_JOBS_SUBJECT_DIGEST
		go test -count=1 -p 1 -v -timeout 3600s -run "^TestJobConflictHistoryCost$" ./server/workflow
	'

if [ ! -f "$out_dir/job-conflict-cost.json" ]; then
	echo "the $mode measurement wrote no report; results are in $out_dir" >&2
	exit 1
fi
echo "results: $out_dir"
