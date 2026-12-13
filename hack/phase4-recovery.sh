#!/bin/sh
# Rehearse the Phase 4 recovery objectives for the standalone runner broker
# and the Runner Fleet handlers.
#
# The drill is self-contained: it starts one disposable PostgreSQL container on
# a private Docker network, builds the broker and fleet test binaries in the
# repository's pinned Go image, and runs two real broker replicas with
# independent database connections plus two real Runner Fleet handlers. It
# races schema migrations, stops one replica, restarts it, interrupts database
# connectivity, fences stale leases, exposes an uncertain outcome, reloads
# admin tokens, rotates credential keys, revokes and cleans up, then takes a
# real pg_dump and restores it into a clean database. Keys live on a separate
# volume from the backup; the restored credential must open only with the
# authorized key.
#
# Agreed budgets, enforced below:
#   - failover from the first replica stopping to usable service: 60 seconds
#   - Runner Fleet failover and replica restart:                 60 seconds
#   - backup restore start to verified service:                300 seconds
#   - acknowledged writes lost:                                    0
#
# Usage: sh hack/phase4-recovery.sh
# Needs Docker. PHASE4_RECOVERY_KEEP=1 keeps the containers, volumes and logs
# for inspection. Only dist/phase4/recovery.json persists by default.
# Nothing is installed on the host: the source is mounted read-only and
# the Go caches are the same named volumes the other checks use.

set -eu

repo=$(cd -- "$(dirname -- "$0")/.." && pwd)

# The Go image is the server image's builder stage, digest included, so the
# drill cannot drift from the builds it verifies.
go_image=$(grep -E '^FROM --platform=\$BUILDPLATFORM golang:[^@ ]+@sha256:[0-9a-f]{64} AS builder$' "$repo/Dockerfile" | awk '{print $3}' | head -n 1)
if [ -z "$go_image" ]; then
	echo 'Dockerfile no longer names a digest-pinned golang builder image' >&2
	exit 1
fi
# The same PostgreSQL pin as the pull-request broker integration lane.
pg_image='postgres:17.4-alpine@sha256:7062a2109c4b51f3c792c7ea01e83ed12ef9a980886e3b3d380a7d2e5f6ce3f5'

mod_volume=${PHASE4_RECOVERY_GO_MOD_CACHE:-workflows-go-mod}
build_volume=${PHASE4_RECOVERY_GO_BUILD_CACHE:-workflows-go-cache}
jobs=${PHASE4_RECOVERY_GO_JOBS:-4}
build_limit=${PHASE4_RECOVERY_BUILD_LIMIT:-900}
suite_limit=${PHASE4_RECOVERY_SUITE_LIMIT:-240}
test_limit=${PHASE4_RECOVERY_TEST_LIMIT:-180}
ready_limit=${PHASE4_RECOVERY_READY_LIMIT:-60}

run="phase4-recovery-$$-$(head -c 4 /dev/urandom | od -An -tx1 | tr -d ' \n')"
network="$run-net"
pg="$run-pg"
bin_volume="$run-bin"
state_volume="$run-state"
dump_volume="$run-dump"
tmpdir=$(mktemp -d "${TMPDIR:-/tmp}/phase4-recovery.XXXXXX")

cleanup() {
	if [ "${PHASE4_RECOVERY_KEEP:-}" = 1 ]; then
		echo "keeping containers $pg, $run-build, $run-broker, $run-fleet, $run-restore, $run-restore-db, $run-dump"
		echo "keeping volumes $bin_volume, $state_volume, $dump_volume and logs in $tmpdir"
		return
	fi
	docker rm -f "$pg" "$run-build" "$run-broker" "$run-fleet" "$run-restore" "$run-restore-db" "$run-dump" >/dev/null 2>&1 || :
	docker network rm "$network" >/dev/null 2>&1 || :
	docker volume rm "$bin_volume" "$state_volume" "$dump_volume" >/dev/null 2>&1 || :
	rm -rf "$tmpdir"
}
trap cleanup EXIT INT TERM

started=$(date +%s)
phase() {
	echo "[$(date +%H:%M:%S)] $1 ($(( $(date +%s) - started ))s elapsed)"
}

# bounded runs a command for at most its first argument in seconds, so every
# wait in the drill says where it stopped instead of hanging silently.
bounded() {
	limit=$1
	shift
	"$@" &
	pid=$!
	i=0
	while kill -0 "$pid" 2>/dev/null && [ "$i" -lt "$limit" ]; do
		sleep 2
		i=$((i + 2))
	done
	if kill -0 "$pid" 2>/dev/null; then
		echo "command did not finish within ${limit}s" >&2
		kill "$pid" 2>/dev/null || :
		wait "$pid" 2>/dev/null || :
		return 1
	fi
	wait "$pid"
}

# metric prints the last value of a sanitized RECOVERY_METRIC line.
metric() {
	awk -v key="$1" '
		{
			marker = "RECOVERY_METRIC " key "="
			p = index($0, marker)
			if (p > 0) {
				s = substr($0, p + length(marker))
				split(s, parts, " ")
				value = parts[1]
			}
		}
		END { print value }' "$2"
}

# budget fails unless a measured value is present and no larger than its budget.
budget() {
	name=$1
	value=$2
	maximum=$3
	log=$4
	if [ -z "$value" ]; then
		echo "no $name measurement was published" >&2
		cat "$log" >&2 || :
		exit 1
	fi
	if ! awk -v v="$value" -v m="$maximum" 'BEGIN { exit !(v <= m) }'; then
		echo "$name measured ${value}s, budget is ${maximum}s" >&2
		exit 1
	fi
}

password=$(head -c 24 /dev/urandom | od -An -tx1 | tr -d ' \n')
app_password=$(head -c 18 /dev/urandom | od -An -tx1 | tr -d ' \n')
dsn="postgres://app:$app_password@$pg:5432/broker?sslmode=disable"
control_dsn="postgres://broker:$password@$pg:5432/broker?sslmode=disable"
restore_dsn="postgres://app:$app_password@$pg:5432/broker_restore?sslmode=disable"

# The database listens only on the private network. The network is not internal
# so a cold module cache can still reach the proxy, but no port is published.
docker network create "$network" >/dev/null
docker volume create "$bin_volume" >/dev/null
docker volume create "$state_volume" >/dev/null
docker volume create "$dump_volume" >/dev/null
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
# The tests connect as a non-superuser database owner so a database connection
# limit really refuses the broker's new connections. The superuser URL is used
# only for the control session that holds and releases the outage.
docker exec "$pg" psql -U broker -d broker -v ON_ERROR_STOP=1 \
	-c "CREATE ROLE app LOGIN PASSWORD '$app_password'" \
	-c 'ALTER DATABASE broker OWNER TO app' >/dev/null
# A random marker proves to the fault-injection test that both the broker and
# control URLs target this disposable database, never an operator's database.
marker=$(head -c 24 /dev/urandom | od -An -tx1 | tr -d ' \n')
docker exec "$pg" psql -U broker -d broker -v ON_ERROR_STOP=1 \
	-c 'CREATE TABLE IF NOT EXISTS runner_broker_recovery_marker (marker text NOT NULL)' \
	-c 'ALTER TABLE runner_broker_recovery_marker OWNER TO app' \
	-c "INSERT INTO runner_broker_recovery_marker(marker) VALUES ('$marker')" >/dev/null
phase 'PostgreSQL is ready on the private network'

# Compile the two test binaries once. The restore measurement must not include
# compilation, so pg_restore starts after these binaries already exist.
build_log="$tmpdir/build.log"
if ! bounded "$build_limit" docker run --rm --name "$run-build" --network "$network" \
	--tmpfs /tmp:rw,exec,size=2g \
	--mount "type=bind,src=$repo,dst=/src,readonly" \
	--mount "type=volume,src=$mod_volume,dst=/go/pkg/mod" \
	--mount "type=volume,src=$build_volume,dst=/root/.cache/go-build" \
	--mount "type=volume,src=$bin_volume,dst=/out" \
	-w /src \
	-e GOFLAGS="-mod=readonly -tags=kubernetes_protomessage_one_more_release,recoverydrill -p=$jobs" \
	-e GOMAXPROCS="$jobs" -e GOTOOLCHAIN=local -e CGO_ENABLED=0 \
	"$go_image" sh -c 'go test -c -o /out/broker.test ./runner/broker && go test -c -o /out/runnerfleet.test ./server/runnerfleet' >"$build_log" 2>&1; then
	cat "$build_log" >&2
	echo 'could not build the recovery test binaries' >&2
	exit 1
fi
phase 'recovery test binaries are built'

# run_recovery_binary executes one compiled test binary with a bounded timeout
# and refuses a missing or skipped case.
run_recovery_binary() {
	name=$1
	test_name=$2
	binary=$3
	pattern=$4
	log=$5
	shift 5
	if ! bounded "$suite_limit" docker run --rm --name "$run-$name" --network "$network" \
		--tmpfs /tmp:rw,exec,size=1g \
		--mount "type=bind,src=$repo,dst=/src,readonly" \
		--mount "type=volume,src=$bin_volume,dst=/out,readonly" \
		--mount "type=volume,src=$state_volume,dst=/state" \
		-w /src -e GOTOOLCHAIN=local -e CGO_ENABLED=0 \
		"$@" \
		"$go_image" "/out/$binary" -test.run "$pattern" -test.v -test.timeout "${test_limit}s" >"$log" 2>&1; then
		cat "$log" >&2
		echo "$test_name failed" >&2
		exit 1
	fi
	if ! grep -q -E "^--- PASS: $test_name " "$log"; then
		cat "$log" >&2
		echo "required recovery case did not pass: $test_name" >&2
		exit 1
	fi
	if grep -q -E '^--- SKIP:' "$log"; then
		cat "$log" >&2
		echo "a required recovery case was skipped" >&2
		exit 1
	fi
	grep -E '^(RECOVERY_METRIC|--- PASS:)' "$log" || :
}

broker_log="$tmpdir/broker.log"
run_recovery_binary broker TestRecoveryFailover broker.test '^TestRecoveryFailover$' "$broker_log" \
	-e "BROKER_TEST_DATABASE_URL=$dsn" \
	-e "RECOVERY_CONTROL_DATABASE_URL=$control_dsn" \
	-e "RECOVERY_DISPOSABLE_MARKER=$marker" \
	-e RECOVERY_STATE_DIR=/state
budget failover_seconds "$(metric failover_seconds "$broker_log")" 60 "$broker_log"
budget restart_seconds "$(metric restart_seconds "$broker_log")" 60 "$broker_log"
budget db_reconnect_seconds "$(metric db_reconnect_seconds "$broker_log")" 30 "$broker_log"
phase 'broker failover, fencing, rotation and cleanup passed'

fleet_log="$tmpdir/fleet.log"
run_recovery_binary fleet TestRecoveryFleetFailover runnerfleet.test '^TestRecoveryFleetFailover$' "$fleet_log" \
	-e "BROKER_TEST_DATABASE_URL=$dsn" \
	-e RECOVERY_STATE_DIR=/state
budget fleet_failover_seconds "$(metric fleet_failover_seconds "$fleet_log")" 60 "$fleet_log"
budget fleet_restart_seconds "$(metric fleet_restart_seconds "$fleet_log")" 60 "$fleet_log"
phase 'two handlers and two brokers passed failover and restart'

# A real dump into its own volume. The keyring lives on the separate state
# volume, so the backup never carries the key that opens its encrypted rows.
dump_log="$tmpdir/dump.log"
if ! bounded 120 docker run --rm --name "$run-dump" --network "$network" \
	-e PGPASSWORD="$app_password" \
	--mount "type=volume,src=$dump_volume,dst=/dump" \
	"$pg_image" sh -c "pg_dump -h $pg -U app -d broker -Fc -f /dump/broker.dump && pg_restore --list /dump/broker.dump >/dev/null && wc -c < /dump/broker.dump" >"$dump_log" 2>&1; then
	cat "$dump_log" >&2
	echo 'pg_dump or its integrity check failed' >&2
	exit 1
fi
phase "database backup verified ($(tail -n 1 "$dump_log") bytes)"

# Restore into a clean database and measure from the start of the restore to
# verified service, excluding compilation and dump creation.
docker exec "$pg" createdb -U broker -O app broker_restore
restore_started=$(date +%s)
restore_log="$tmpdir/restore.log"
if ! bounded 300 docker run --rm --name "$run-restore-db" --network "$network" \
	-e PGPASSWORD="$app_password" \
	--mount "type=volume,src=$dump_volume,dst=/dump,readonly" \
	"$pg_image" sh -c "pg_restore -h $pg -U app -d broker_restore --no-owner --exit-on-error /dump/broker.dump" >"$restore_log" 2>&1; then
	cat "$restore_log" >&2
	echo 'pg_restore failed' >&2
	exit 1
fi
verify_log="$tmpdir/verify.log"
run_recovery_binary restore TestRecoveryRestore broker.test '^TestRecoveryRestore$' "$verify_log" \
	-e "BROKER_RESTORE_DATABASE_URL=$restore_dsn" \
	-e RECOVERY_STATE_DIR=/state
restore_elapsed=$(( $(date +%s) - restore_started ))
budget restore_seconds "$restore_elapsed" 300 "$verify_log"
phase 'restored snapshot verified with authorized-only decryption'
. "$repo/hack/phase4-evidence.sh"
{
    grep -h '^RECOVERY_METRIC ' "$broker_log" "$fleet_log" "$verify_log"
    echo "RECOVERY_METRIC restore_seconds=$restore_elapsed unit=s"
    echo "RECOVERY_METRIC backup_bytes=$(tail -n 1 "$dump_log" | tr -d ' ') unit=bytes"
} | write_evidence recovery

echo
echo 'recovery drill passed'
echo "  failover:             $(metric failover_seconds "$broker_log")s (budget 60s)"
echo "  restarted replica:    $(metric restart_seconds "$broker_log")s (budget 60s)"
echo "  fleet failover:       $(metric fleet_failover_seconds "$fleet_log")s (budget 60s)"
echo "  fleet restart:        $(metric fleet_restart_seconds "$fleet_log")s (budget 60s)"
echo "  database reconnect:   $(metric db_reconnect_seconds "$broker_log")s (budget 30s)"
echo "  backup restore:       ${restore_elapsed}s (budget 300s)"
awk '/"missing":/ {print "  acknowledged writes lost: " int($2)}' "$repo/dist/phase4/recovery.json"
echo '  measurements:'
grep -h '^RECOVERY_METRIC ' "$broker_log" "$fleet_log" "$verify_log" | sed 's/^/    /'
echo
echo 'High availability stays provisional: this drill runs the real handlers and'
echo 'brokers in one process against disposable PostgreSQL, not a multi-node'
echo 'cluster. See docs/runner-recovery.md for the lab limits and the runbook.'
