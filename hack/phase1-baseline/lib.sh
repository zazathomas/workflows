#!/bin/sh
# Shared container setup of the Phase 1 baseline (docs/phase1-baseline.md).
#
# Nothing is installed on the host and nothing is left behind: the repository
# is mounted read-only, the results go to a directory the caller chose, and
# only the two named Go caches persist. The Go image is the server image's
# builder stage, digest included, so the two cannot drift apart; the database
# image is the pin of the pull-request CI.

repo=$(cd -- "$(dirname -- "$0")/../.." && pwd)
baseline_dir="$repo/hack/phase1-baseline"

go_image=$(grep -E '^FROM --platform=\$BUILDPLATFORM golang:[^@ ]+@sha256:[0-9a-f]{64} AS builder$' "$repo/Dockerfile" | awk '{print $3}' | head -n 1)
if [ -z "$go_image" ]; then
	echo 'Dockerfile no longer names a digest-pinned golang builder image' >&2
	exit 1
fi
pg_image='postgres:17.4-alpine@sha256:7062a2109c4b51f3c792c7ea01e83ed12ef9a980886e3b3d380a7d2e5f6ce3f5'

# Resource limits: the same on every machine that runs the harness, so results
# are comparable. The Go process sees GOMAXPROCS and both limits are recorded.
cpu_limit=${PHASE1_BASELINE_CPU_LIMIT:-4}
memory_bytes=${PHASE1_BASELINE_MEMORY_BYTES:-4294967296}
db_cpu_limit=${PHASE1_BASELINE_DATABASE_CPU_LIMIT:-2}
db_memory_bytes=${PHASE1_BASELINE_DATABASE_MEMORY_BYTES:-1073741824}
mod_volume=${PHASE1_BASELINE_GO_MOD_CACHE:-workflows-go-mod}
build_volume=${PHASE1_BASELINE_GO_BUILD_CACHE:-workflows-go-cache}

# revision records what the workloads measure: the commit, whether the tree
# differs from it, and a digest of the production code under test, so two
# results are known to have measured the same code whatever their commits say.
# The variables are exported: the container receives them by name.
revision() {
	PHASE1_BASELINE_REVISION=$(git -C "$repo" rev-parse HEAD)
	PHASE1_BASELINE_TREE=clean
	if [ -n "$(git -C "$repo" status --porcelain)" ]; then
		PHASE1_BASELINE_TREE=dirty
	fi
	PHASE1_BASELINE_SUBJECT='server/workflow runner/broker persist/sqldb workflow/hydrator workflow/packer'
	export PHASE1_BASELINE_REVISION PHASE1_BASELINE_TREE PHASE1_BASELINE_SUBJECT
}

# Keep the source read-only. Only measurement runs need a writable output.
go_container() {
	name=$1
	shift
	set -- "$go_image" "$@"
	if [ -n "${out_dir:-}" ]; then
		set -- --mount "type=bind,src=$out_dir,dst=/results" "$@"
	fi
	docker run --rm --name "$name" --network "${baseline_network:-none}" \
		--cpus "$cpu_limit" --memory "$memory_bytes" \
		--mount "type=bind,src=$repo,dst=/src,readonly" \
		--mount "type=volume,src=$mod_volume,dst=/go/pkg/mod" \
		--mount "type=volume,src=$build_volume,dst=/root/.cache/go-build" \
		-w /src \
		-e HOME=/root -e GOTOOLCHAIN=local -e CGO_ENABLED=0 \
		-e GOFLAGS="-mod=readonly -tags=kubernetes_protomessage_one_more_release -p=$cpu_limit" \
		-e GOMAXPROCS="$cpu_limit" \
		-e PHASE1_BASELINE_IMAGE="$go_image" -e PHASE1_BASELINE_CPU_LIMIT="$cpu_limit" \
		-e PHASE1_BASELINE_MEMORY_BYTES="$memory_bytes" \
		-e PHASE1_BASELINE_DATABASE_IMAGE="$pg_image" -e PHASE1_BASELINE_DATABASE_CPU_LIMIT="$db_cpu_limit" \
		-e PHASE1_BASELINE_DATABASE_MEMORY_BYTES="$db_memory_bytes" \
		-e PHASE1_BASELINE_REVISION -e PHASE1_BASELINE_TREE -e PHASE1_BASELINE_SUBJECT \
		-e PHASE1_BASELINE_PROFILE -e PHASE1_BASELINE_OUT -e PHASE1_BASELINE_SEED -e PHASE1_BASELINE_RUN_LIMIT \
		-e BROKER_TEST_DATABASE_URL \
		"$@"
}
