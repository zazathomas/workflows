#!/bin/sh
# Run the broker's PostgreSQL-backed test suite against a private, disposable
# database inside the pinned Go container.
#
# Nothing is installed on the host and nothing is left behind: the database
# container is removed on exit, the repository is mounted read-only, and only
# the two named Go caches persist between runs. The run fails when a test that
# needs the database is skipped, so a missing connection cannot pass silently.
#
# Usage: hack/test-broker-postgres.sh
# Needs Docker. BROKER_TEST_KEEP=1 keeps the database container for
# inspection (remove it by hand afterwards). Each phase prints a line with
# the time it ended, and every wait is bounded, so a stalled run says where
# it stopped instead of ending silently.

set -eu

if [ "${1:-}" = '--inside' ]; then
	# Runs in the Go container: BROKER_TEST_DATABASE_URL is set by the outer
	# half of this script.
	cd /src
	packages=${BROKER_TEST_PACKAGES:-./runner/broker}
	# Every test named TestPostgres* in the suite needs the disposable
	# database; each must run and pass, none may skip.
	required=$(grep -h -o -E '^func TestPostgres[A-Za-z0-9_]*' runner/broker/*_test.go | sed 's/^func //' | sort -u)
	if [ -z "$required" ]; then
		echo 'no PostgreSQL-backed test found in runner/broker' >&2
		exit 1
	fi
	log=$(mktemp)
	trap 'rm -f "$log"' EXIT
	# -count=1 discards cached results, so every test really runs, and
	# -timeout bounds the suite: a hung test fails with a goroutine dump
	# instead of running until the caller gives up. Each completed test is
	# printed as it ends; the exit status is the one of go test itself.
	status=0
	go test -count=1 -timeout 120s -v "$packages" >"$log" 2>&1 &
	pid=$!
	shown=0
	while kill -0 "$pid" 2>/dev/null; do
		total=$(grep -c -E '^--- (PASS|FAIL|SKIP): ' "$log" || true)
		if [ "$total" -gt "$shown" ]; then
			grep -E '^--- (PASS|FAIL|SKIP): ' "$log" | tail -n "$((total - shown))"
			shown=$total
		fi
		sleep 1
	done
	wait "$pid" || status=$?
	if [ "$status" -ne 0 ]; then
		cat "$log"
		echo "broker test suite failed (exit $status)" >&2
		exit "$status"
	fi
	missing=0
	for test in $required; do
		if grep -q -E "^--- PASS: $test " "$log"; then
			continue
		fi
		echo "required integration case did not pass: $test" >&2
		missing=1
	done
	if grep -q -E '^--- SKIP: TestPostgres' "$log"; then
		echo 'a PostgreSQL-backed test was skipped' >&2
		missing=1
	fi
	if [ "$missing" -ne 0 ]; then
		cat "$log"
		exit 1
	fi
	echo "broker suite passed against the disposable database"
	exit 0
fi

repo=$(cd -- "$(dirname -- "$0")/.." && pwd)

# The Go image is the server image's builder stage, digest included, so the
# two cannot drift apart.
go_image=$(grep -E '^FROM --platform=\$BUILDPLATFORM golang:[^@ ]+@sha256:[0-9a-f]{64} AS builder$' "$repo/Dockerfile" | awk '{print $3}' | head -n 1)
if [ -z "$go_image" ]; then
	echo 'Dockerfile no longer names a digest-pinned golang builder image' >&2
	exit 1
fi
# The same pin as the broker-postgres service of the pull-request CI.
pg_image='postgres:17.4-alpine@sha256:7062a2109c4b51f3c792c7ea01e83ed12ef9a980886e3b3d380a7d2e5f6ce3f5'

mod_volume=${BROKER_TEST_GO_MOD_CACHE:-workflows-go-mod}
# The build cache is the one the other Go checks of this repository share,
# so a run finds the standard library and the Kubernetes dependencies
# already compiled. Compilation runs with bounded parallelism: the broker
# suite is small and other containers share the machine.
build_volume=${BROKER_TEST_GO_BUILD_CACHE:-workflows-go-cache}
jobs=${BROKER_TEST_GO_JOBS:-4}
# Limits, in seconds: one for the database to accept connections and one for
# compiling and running the suite.
ready_limit=${BROKER_TEST_READY_LIMIT:-60}
suite_limit=${BROKER_TEST_SUITE_LIMIT:-240}

run="broker-pg-$$"
network="$run-net"
pg="$run-postgres"
go="$run-go"

cleanup() {
	if [ "${BROKER_TEST_KEEP:-}" = 1 ]; then
		echo "keeping database container $pg"
	else
		docker rm -f "$pg" >/dev/null 2>&1 || :
	fi
	docker rm -f "$go" >/dev/null 2>&1 || :
	docker network rm "$network" >/dev/null 2>&1 || :
}
trap cleanup EXIT

started=$(date +%s)
# phase marks the end of a step with the seconds elapsed since the start.
phase() {
	echo "[$(date +%H:%M:%S)] $1 ($(( $(date +%s) - started ))s elapsed)"
}

# The database listens on the private network only: no port is published,
# and the password is drawn for this run alone. The network itself is not
# internal, so a cold module cache can still be filled from the proxy.
password=$(head -c 24 /dev/urandom | od -An -tx1 | tr -d ' \n')
docker network create "$network" >/dev/null
docker run -d --rm --name "$pg" --network "$network" \
	--tmpfs /var/lib/postgresql/data \
	-e POSTGRES_USER=broker -e POSTGRES_PASSWORD="$password" -e POSTGRES_DB=broker \
	"$pg_image" >/dev/null
i=0
until docker exec "$pg" pg_isready -U broker -d broker >/dev/null 2>&1; do
	i=$((i + 1))
	if [ "$i" -ge "$ready_limit" ]; then
		echo "PostgreSQL did not accept connections within ${ready_limit}s; last output:" >&2
		docker logs --tail 20 "$pg" >&2 || :
		exit 1
	fi
	sleep 1
done
phase 'PostgreSQL is ready'

# The repository is read-only and the build is pinned to the container's own
# toolchain, so a missing dependency or a go.mod that needs updating is an
# error rather than a silent download or edit. The compiler's temporary files
# go to a RAM-backed /tmp, so a build never waits on Docker disk space.
docker run --rm --name "$go" --network "$network" --tmpfs /tmp:rw,exec,size=2g \
	--mount "type=bind,src=$repo,dst=/src,readonly" \
	--mount "type=volume,src=$mod_volume,dst=/go/pkg/mod" \
	--mount "type=volume,src=$build_volume,dst=/root/.cache/go-build" \
	-w /src \
	-e BROKER_TEST_DATABASE_URL="postgres://broker:$password@$pg:5432/broker?sslmode=disable" \
	-e BROKER_TEST_GO_JOBS="$jobs" \
	-e GOFLAGS="-mod=readonly -tags=kubernetes_protomessage_one_more_release -p=$jobs" \
	-e GOMAXPROCS="$jobs" \
	-e GOTOOLCHAIN=local -e CGO_ENABLED=0 \
	"$go_image" sh /src/hack/test-broker-postgres.sh --inside &
pid=$!
i=0
status=0
while kill -0 "$pid" 2>/dev/null && [ "$i" -lt "$suite_limit" ]; do
	sleep 2
	i=$((i + 2))
done
if kill -0 "$pid" 2>/dev/null; then
	echo "compiling and running the suite did not finish within ${suite_limit}s" >&2
	docker logs --tail 40 "$go" >&2 || :
	docker rm -f "$go" >/dev/null 2>&1 || :
	exit 1
fi
wait "$pid" || status=$?
if [ "$status" -ne 0 ]; then
	echo "the suite exited with $status" >&2
	exit "$status"
fi
phase 'broker suite finished'
