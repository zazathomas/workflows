#!/bin/sh
# Run the Phase 1 baseline (docs/phase1-baseline.md) inside the pinned Go
# container against a disposable PostgreSQL database.
#
# Usage:
#   hack/phase1-baseline/run.sh smoke [results-dir]
#   hack/phase1-baseline/run.sh full [results-dir]
#   hack/phase1-baseline/run.sh compare <baseline-dir> <candidate-dir> [--strict]
#
# smoke measures the smallest fixture of every workload and is what a pull
# request runs; full measures 100, 1,000 and 10,000 retained workflows. Both
# validate the results they wrote: a correctness violation, a malformed result
# or a missing component fails the run. A timing never does. Without a results
# directory the results go to a temporary directory that is removed at exit;
# give one to keep them, as `run.sh full hack/phase1-baseline/results/full`
# does to renew the committed baseline.
#
# compare reports two measured runs against each other and fails only with
# --strict (see docs/phase1-baseline.md); it needs no database.
#
# Needs Docker. PHASE1_BASELINE_KEEP=1 keeps temporary results for inspection.

set -eu

. "$(cd -- "$(dirname -- "$0")" && pwd)/lib.sh"

mode=${1:-}
case $mode in
	smoke | full) ;;
	compare)
		shift
		if [ $# -lt 2 ]; then
			echo 'usage: run.sh compare <baseline-dir> <candidate-dir> [--strict]' >&2
			exit 2
		fi
		go_container phase1-baseline-compare go run ./hack/phase1-baseline/tool compare "$@"
		exit 0 ;;
	*)
		echo "usage: $0 smoke|full [results-dir] | compare <baseline-dir> <candidate-dir> [--strict]" >&2
		exit 2 ;;
esac

case $mode in
	smoke) export PHASE1_BASELINE_RUN_LIMIT=${PHASE1_BASELINE_RUN_LIMIT:-900} ;;
	full) export PHASE1_BASELINE_RUN_LIMIT=${PHASE1_BASELINE_RUN_LIMIT:-2400} ;;
esac
run_limit=$PHASE1_BASELINE_RUN_LIMIT

# The results are written to a host directory: the one given, or a temporary
# one removed at exit.
results=${2:-}
if [ -n "$results" ]; then
	mkdir -p "$(dirname -- "$results")"
	parent=$(cd -- "$(dirname -- "$results")" && pwd)
	out_dir="$parent/$(basename -- "$results")"
	mkdir -p "$out_dir"
else
	out_dir=$(mktemp -d "${TMPDIR:-/tmp}/phase1-baseline-$mode.XXXXXX")
fi

run="phase1-baseline-$$"
baseline_network="$run-net"
pg="$run-postgres"
go="$run-go"

cleanup() {
	docker rm -f "$pg" "$go" >/dev/null 2>&1 || :
	docker network rm "$baseline_network" >/dev/null 2>&1 || :
	if [ -z "$results" ] && [ "${PHASE1_BASELINE_KEEP:-}" != 1 ]; then
		rm -rf "$out_dir"
	fi
}
trap cleanup EXIT

started=$(date +%s)
phase() {
	echo "[$(date +%H:%M:%S)] $1 ($(( $(date +%s) - started ))s elapsed)"
}

# The database listens on the private network only: no port is published, and
# the password is drawn for this run alone.
password=$(head -c 24 /dev/urandom | od -An -tx1 | tr -d ' \n')
docker network create "$baseline_network" >/dev/null
docker run -d --rm --name "$pg" --network "$baseline_network" \
	--cpus "$db_cpu_limit" --memory "$db_memory_bytes" --tmpfs /var/lib/postgresql/data \
	-e POSTGRES_USER=broker -e POSTGRES_PASSWORD="$password" -e POSTGRES_DB=broker \
	"$pg_image" >/dev/null
i=0
until docker exec "$pg" pg_isready -U broker -d broker >/dev/null 2>&1; do
	i=$((i + 1))
	if [ "$i" -ge 60 ]; then
		echo 'PostgreSQL did not accept connections within 60s' >&2
		docker logs --tail 20 "$pg" >&2 || :
		exit 1
	fi
	sleep 1
done
phase 'PostgreSQL is ready'

# The three components run one after another, so none competes with another
# for the CPU the container is limited to.
export BROKER_TEST_DATABASE_URL="postgres://broker:$password@$pg:5432/broker?sslmode=disable"
export PHASE1_BASELINE_PROFILE=$mode
export PHASE1_BASELINE_OUT=/results
export PHASE1_BASELINE_SEED=${PHASE1_BASELINE_SEED:-20261212}
revision

status=0
go_container "$go" sh -c '
	set -eu -o pipefail
	# Include each file’s contents and repository-relative path, not just the names.
	PHASE1_BASELINE_SUBJECT_DIGEST=sha256:$(find $PHASE1_BASELINE_SUBJECT -name "*.go" ! -name "*_test.go" -print0 |
		LC_ALL=C sort -z | xargs -0 sha256sum | sha256sum | cut -d" " -f1)
	export PHASE1_BASELINE_SUBJECT_DIGEST
	# Verbose output streams each workload as it is measured, so a long run can be followed.
	go test -count=1 -p 1 -v -timeout "${PHASE1_BASELINE_RUN_LIMIT}s" -run "^TestPhase1Baseline$" \
		./server/workflow/store ./runner/broker ./server/workflow || exit 1
	go run ./hack/phase1-baseline/tool validate --profile "$PHASE1_BASELINE_PROFILE" "$PHASE1_BASELINE_OUT"
' &
pid=$!
i=0
while kill -0 "$pid" 2>/dev/null && [ "$i" -lt "$run_limit" ]; do
	sleep 2
	i=$((i + 2))
done
if kill -0 "$pid" 2>/dev/null; then
	echo "the $mode run did not finish within ${run_limit}s" >&2
	exit 1
fi
wait "$pid" || status=$?
if [ "$status" -ne 0 ]; then
	echo "the $mode run failed (exit $status); results so far are in $out_dir" >&2
	exit "$status"
fi
for component in server-workflow server-workflow-store runner-broker; do
	[ -f "$out_dir/$component.json" ] || { echo "missing result $component.json" >&2; exit 1; }
done
phase "$mode run finished"
echo "results: $out_dir"
