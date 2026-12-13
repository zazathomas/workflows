#!/bin/sh
# Exercise real current and previous runner-fleet peers against a disposable
# PostgreSQL broker, inside the repository's pinned Go container.
#
# Usage: sh hack/phase4-pairs.sh
#
# Two peers are tested at two boundaries:
#
#   argo-server runner-fleet handler -> broker admin API
#   runner client                   -> broker runner API
#
# Each boundary runs a same-version control at both revisions and both mixed
# directions, with the peers compiled separately from the current worktree and
# from the pinned previous fork revision. The previous tree comes from
# `git archive`, not from an upstream release, and the harness is copied into
# it so each binary really contains that revision's broker, handler and runner
# code.
#
# Nothing is installed on the host and no tracked file is changed. The linked
# worktree's git metadata is mounted read-only so `git archive` works without a
# writable checkout. Every database schema, container and temporary file is
# removed on exit. The run fails when a peer cannot start, a value the peer
# decodes does not match the submission, a control request succeeds, or a
# binary has no compiled revision.
#
# Environment overrides are for deliberate reruns only:
#   PHASE4_PREVIOUS_REV       previous fork revision (default 4.1.7 at 3dc589d)
#   PHASE4_GO_MOD_CACHE       Go module cache volume (default workflows-go-mod)
#   PHASE4_GO_BUILD_CACHE     Go build cache volume (default workflows-go-cache)
#   PHASE4_GO_JOBS            compiler parallelism (default 4)
#   PHASE4_PULL               set to 0 to use local images only

set -eu

if [ "${1:-}" = '--inside' ]; then
	# Runs in the Go container. PHASE4_DATABASE_URL points at the disposable
	# PostgreSQL service on the private network.
	cd /src
	: "${PHASE4_DATABASE_URL:?PHASE4_DATABASE_URL is required}"
	: "${PHASE4_PREVIOUS_REV:?PHASE4_PREVIOUS_REV is required}"

	# The pinned images have no git; the archive of the previous tree and the
	# current revision both need it. This only changes the container.
	apk add --no-cache git >/dev/null
	git config --global --add safe.directory '*'

	if ! current_rev=$(git -C /src rev-parse --verify 'HEAD^{commit}' 2>/dev/null); then
		echo 'the current checkout has no readable git HEAD; run this from a git checkout' >&2
		exit 1
	fi
	requested_previous=$PHASE4_PREVIOUS_REV
	case "$requested_previous" in
		HEAD | HEAD[*~^:]* | @ | @[*~^:]*)
			echo "PHASE4_PREVIOUS_REV must name a commit other than HEAD; got $requested_previous" >&2
			exit 1
			;;
	esac
	# Resolve the configured value to the full commit before comparing,
	# archiving or linking it, so a branch or tag alias cannot stand in for a
	# different revision than the one recorded in the evidence.
	if ! previous_rev=$(git -C /src rev-parse --verify "${requested_previous}^{commit}" 2>/dev/null); then
		echo "the previous fork revision $requested_previous is not present; fetch the fork history first" >&2
		exit 1
	fi
	if [ "$previous_rev" = "$current_rev" ]; then
		echo "the previous revision resolves to the current revision ($current_rev); there is no skew to test" >&2
		exit 1
	fi

	work=$(mktemp -d /tmp/phase4-pairs.XXXXXX)
	bin_dir=$work/bin
	mkdir -p "$bin_dir" "$work/run"
	pids=''
	passes=0

	cleanup() {
		status=$?
		trap - EXIT INT TERM
		for pid in $pids; do
			kill "$pid" >/dev/null 2>&1 || :
		done
		for pid in $pids; do
			wait "$pid" >/dev/null 2>&1 || :
		done
		rm -rf "$work"
		exit "$status"
	}
	trap cleanup EXIT INT TERM

	fail() {
		echo "$*" >&2
		exit 1
	}

	# Build one peer binary from one tree. The revision is linked into the
	# binary, so the harness can refuse a binary whose provenance is missing
	# or different from the revision the caller names.
	build_peer() {
		tree=$1
		rev=$2
		out=$3
		(
			cd "$tree"
			GOFLAGS="-mod=readonly -tags=kubernetes_protomessage_one_more_release -p=${PHASE4_GO_JOBS:-4}" \
				go build -buildvcs=false -trimpath -ldflags "-X main.buildRevision=$rev" -o "$out" ./hack/phase4-pairs
		)
	}

	echo "[1/5] building the current peer from $current_rev"
	build_peer /src "$current_rev" "$bin_dir/current"

	echo "[2/5] building the previous peer from $previous_rev (git archive)"
	mkdir -p "$work/previous"
	git -C /src archive -o "$work/previous.tar" "$previous_rev"
	tar -xf "$work/previous.tar" -C "$work/previous"
	rm -f "$work/previous.tar"
	# The previous tree predates this harness, so carry the same peer source
	# into it and compile it against that revision's packages.
	rm -rf "$work/previous/hack/phase4-pairs"
	cp -R /src/hack/phase4-pairs "$work/previous/hack/phase4-pairs"
	build_peer "$work/previous" "$previous_rev" "$bin_dir/previous"

	[ "$("$bin_dir/current" revision)" = "$current_rev" ] || fail 'the current peer lost its compiled revision'
	[ "$("$bin_dir/previous" revision)" = "$previous_rev" ] || fail 'the previous peer lost its compiled revision'

	admin_token=$(head -c 32 /dev/urandom | od -An -tx1 | tr -d ' \n')
	plugin_token=$(head -c 32 /dev/urandom | od -An -tx1 | tr -d ' \n')
	wrong_token=$(head -c 32 /dev/urandom | od -An -tx1 | tr -d ' \n')
	image='docker.io/library/busybox@sha256:a7dbc319b1438115a207e11930dc4bb3e643dcb3ec0bdd694bb36cd8fad289ec'

	# One deliberate configuration incompatibility is pinned here rather than
	# inferred: the current server accepts the "mode" field, and the previous
	# parser rejects unknown fields. An upgrade may add "mode"; a rollback to
	# the previous server must remove it.
	echo '[3/5] checking the broker configuration contract'
	mode_config=$(printf '[{"namespace":"phase4","pool":"modeprobe","url":"https://127.0.0.1:1","token":"%s","writeToken":"%s","mode":"managed"}]' "$admin_token" "$wrong_token")
	"$bin_dir/current" configcheck -config "$mode_config" -revision "$current_rev"
	if "$bin_dir/previous" configcheck -config "$mode_config" -revision "$previous_rev" >"$work/mode-config.log" 2>&1; then
		fail 'the previous revision unexpectedly accepted the current broker configuration'
	fi
	if ! grep -F 'unknown field "mode"' "$work/mode-config.log" >/dev/null 2>&1; then
		echo 'the previous revision rejected the broker configuration for a reason other than the unsupported mode field:' >&2
		cat "$work/mode-config.log" >&2 2>/dev/null || :
		exit 1
	fi
	echo 'PASS config contract: current accepts mode; previous rejects only the unsupported mode field'

	rev_of() {
		case $1 in
			current) printf '%s' "$current_rev" ;;
			previous) printf '%s' "$previous_rev" ;;
			*) fail "unknown peer $1" ;;
		esac
	}

	# start_peer runs a peer in the background and sets started_pid. It is not
	# called through command substitution, so the pid list stays in this shell.
	start_peer() {
		log=$1
		shift
		"$@" >"$log" 2>&1 &
		started_pid=$!
		pids="$pids $started_pid"
	}

	stop_peer() {
		kill "$1" >/dev/null 2>&1 || :
		wait "$1" >/dev/null 2>&1 || :
	}

	# wait_file bounds every readiness wait, so a stalled peer names the step
	# instead of hanging the lane.
	wait_file() {
		file=$1
		pid=$2
		log=$3
		label=$4
		i=0
		while [ ! -s "$file" ]; do
			i=$((i + 1))
			if [ "$i" -gt 30 ]; then
				echo "timed out waiting for $label; last output:" >&2
				tail -n 60 "$log" >&2 2>/dev/null || :
				exit 1
			fi
			if ! kill -0 "$pid" >/dev/null 2>&1; then
				echo "$label exited before it was ready; last output:" >&2
				tail -n 60 "$log" >&2 2>/dev/null || :
				exit 1
			fi
			sleep 1
		done
	}

	# The server fleet handler talks to a broker; the broker must already hold
	# one queued job so the handler's ActiveJob decoding is exercised too.
	server_lane() {
		peer=$1
		broker_peer=$2
		label=$3
		dir=$work/run/server-$label
		mkdir -p "$dir/broker" "$dir/server" "$dir/bad"
		ns=phase4
		pool=s$label
		workflow=wf-$label
		uid=uid-$label
		node=$workflow.remote
		dsn=$("$bin_dir/current" dbinit -dsn "$PHASE4_DATABASE_URL" -schema "pairs_server_$label")

		start_peer "$dir/broker/peer.log" "$bin_dir/$broker_peer" broker \
			-dsn "$dsn" -namespace "$ns" -pool "$pool" \
			-admin-token "$admin_token" -plugin-token "$plugin_token" -concurrency 2 \
			-revision "$(rev_of "$broker_peer")" -state-dir "$dir/broker" \
			-submit -workflow-uid "$uid" -workflow-name "$workflow" -node "$node" \
			-image "$image" -output-param pairs
		broker_pid=$started_pid
		wait_file "$dir/broker/broker.submitted" "$broker_pid" "$dir/broker/peer.log" "broker $label"

		start_peer "$dir/server/peer.log" "$bin_dir/$peer" server \
			-broker-url "$(cat "$dir/broker/broker.url")" -token "$admin_token" \
			-ca "$dir/broker/broker.ca" -namespace "$ns" -pool "$pool" \
			-revision "$(rev_of "$peer")" -state-dir "$dir/server"
		server_pid=$started_pid
		wait_file "$dir/server/server.url" "$server_pid" "$dir/server/peer.log" "server $label"

		"$bin_dir/current" fleetcheck -url "$(cat "$dir/server/server.url")" \
			-namespace "$ns" -pool "$pool" -revision "$current_rev" \
			-expect-concurrency 2 -expect-workers 0 -expect-active-jobs 1 \
			-expect-workflow-uid "$uid" -expect-workflow-name "$workflow" -expect-node "$node" || {
			echo 'server fleet check failed; peer output:' >&2
			tail -n 80 "$dir/server/peer.log" >&2 2>/dev/null || :
			tail -n 40 "$dir/broker/peer.log" >&2 2>/dev/null || :
			exit 1
		}

		# Control: the handler must surface a rejected admin token rather than
		# show an unauthenticated snapshot as healthy.
		start_peer "$dir/bad/peer.log" "$bin_dir/$peer" server \
			-broker-url "$(cat "$dir/broker/broker.url")" -token "$wrong_token" \
			-ca "$dir/broker/broker.ca" -namespace "$ns" -pool "$pool" \
			-revision "$(rev_of "$peer")" -state-dir "$dir/bad"
		bad_pid=$started_pid
		wait_file "$dir/bad/server.url" "$bad_pid" "$dir/bad/peer.log" "bad-token server $label"
		"$bin_dir/current" fleetcheck -url "$(cat "$dir/bad/server.url")" \
			-namespace "$ns" -pool "$pool" -revision "$current_rev" -expect-error || {
			echo 'rejected-token check failed; peer output:' >&2
			tail -n 80 "$dir/bad/peer.log" >&2 2>/dev/null || :
			exit 1
		}

		stop_peer "$bad_pid"
		stop_peer "$server_pid"
		stop_peer "$broker_pid"
		passes=$((passes + 1))
		echo "PASS server->broker peer=$(rev_of "$peer") broker=$(rev_of "$broker_peer") control=auth"
	}

	# The runner client enrolls, claims, heartbeats and completes against the
	# broker; the stored result and the fleet are checked with independent
	# decoders.
	runner_lane() {
		peer=$1
		broker_peer=$2
		label=$3
		dir=$work/run/runner-$label
		mkdir -p "$dir/broker" "$dir/runner"
		ns=phase4
		pool=r$label
		workflow=wf-$label
		uid=uid-$label
		node=$workflow.remote
		message="phase4-pairs $label completion"
		dsn=$("$bin_dir/current" dbinit -dsn "$PHASE4_DATABASE_URL" -schema "pairs_runner_$label")

		start_peer "$dir/broker/peer.log" "$bin_dir/$broker_peer" broker \
			-dsn "$dsn" -namespace "$ns" -pool "$pool" \
			-admin-token "$admin_token" -plugin-token "$plugin_token" -concurrency 2 \
			-revision "$(rev_of "$broker_peer")" -state-dir "$dir/broker" \
			-submit -workflow-uid "$uid" -workflow-name "$workflow" -node "$node" \
			-image "$image" -output-param pairs
		broker_pid=$started_pid
		wait_file "$dir/broker/broker.submitted" "$broker_pid" "$dir/broker/peer.log" "broker $label"

		if ! "$bin_dir/$peer" runner \
			-broker-url "$(cat "$dir/broker/broker.url")" -ca "$dir/broker/broker.ca" \
			-join-token "$(cat "$dir/broker/join-token")" -namespace "$ns" -pool "$pool" \
			-workflow-uid "$uid" -workflow-name "$workflow" -node "$node" -image "$image" \
			-output-param pairs -output-value pairs-ok -message "$message" \
			-revision "$(rev_of "$peer")" -id-out "$dir/runner/id" \
			>"$dir/runner/peer.log" 2>&1; then
			echo "runner $label failed; last output:" >&2
			tail -n 60 "$dir/runner/peer.log" >&2 2>/dev/null || :
			exit 1
		fi

		"$bin_dir/current" jobcheck -dsn "$dsn" -namespace "$ns" -pool "$pool" \
			-revision "$current_rev" -workflow-uid "$uid" -expect-phase Succeeded \
			-expect-message "$message" -expect-output pairs=pairs-ok \
			-expect-worker "$(cat "$dir/runner/id")" || {
			echo 'stored completion check failed; peer output:' >&2
			tail -n 80 "$dir/runner/peer.log" >&2 2>/dev/null || :
			tail -n 40 "$dir/broker/peer.log" >&2 2>/dev/null || :
			exit 1
		}
		"$bin_dir/current" brokercheck -url "$(cat "$dir/broker/broker.url")" \
			-admin-token "$admin_token" -ca "$dir/broker/broker.ca" \
			-namespace "$ns" -pool "$pool" -revision "$current_rev" \
			-completed-uid "$uid" -completed-node "$node" -previous="$(if [ "$broker_peer" = previous ]; then echo true; else echo false; fi)" \
			-expect-concurrency 2 -expect-workers 1 \
			-expect-worker-version "$(rev_of "$peer")" -expect-active-jobs 0 || {
			echo 'broker fleet check failed; peer output:' >&2
			tail -n 80 "$dir/broker/peer.log" >&2 2>/dev/null || :
			exit 1
		}
		# Control: an unauthenticated admin read must be refused by the broker.
		"$bin_dir/current" brokercheck -url "$(cat "$dir/broker/broker.url")" \
			-admin-token "$wrong_token" -ca "$dir/broker/broker.ca" \
			-namespace "$ns" -pool "$pool" -revision "$current_rev" -expect-status 401

		# Bind this server and broker revision to a real enrolled worker.
		mkdir -p "$dir/server"
		start_peer "$dir/server/peer.log" "$bin_dir/$peer" server \
			-broker-url "$(cat "$dir/broker/broker.url")" -token "$admin_token" \
			-ca "$dir/broker/broker.ca" -namespace "$ns" -pool "$pool" \
			-revision "$(rev_of "$peer")" -state-dir "$dir/server"
		server_pid=$started_pid
		wait_file "$dir/server/server.url" "$server_pid" "$dir/server/peer.log" "lifecycle server $label"
		"$bin_dir/current" fleetcheck -url "$(cat "$dir/server/server.url")" \
			-namespace "$ns" -pool "$pool" -revision "$current_rev" \
			-lifecycle "$(cat "$dir/runner/id")"
		stop_peer "$server_pid"
		stop_peer "$broker_pid"
		passes=$((passes + 1))
		echo "PASS broker->runner runner=$(rev_of "$peer") broker=$(rev_of "$broker_peer") controls=join-token,unsigned-proof"
	}

	echo "[4/5] running server->broker lanes"
	server_lane current current cc
	server_lane current previous cp
	server_lane previous current pc
	server_lane previous previous pp

	echo "[5/5] running broker->runner lanes"
	runner_lane current current cc
	runner_lane current previous cp
	runner_lane previous current pc
	runner_lane previous previous pp

	[ "$passes" -eq 8 ] || fail "expected 8 peer lanes, recorded $passes"

	echo
	dsn=$("$bin_dir/current" dbinit -dsn "$PHASE4_DATABASE_URL" -schema pairs_routed)
	"$bin_dir/current" routed -dsn "$dsn" -image "$image"
	echo 'phase 4 version pairs passed'
	echo "  current revision:  $current_rev"
	echo "  previous revision: $previous_rev"
	echo '  server->broker: c/c, c/p, p/c, p/p (fleet read, active job decode, auth control)'
	echo '  broker->runner: c/c, c/p, p/c, p/p (enroll, rotate, credential injection, logs, artifacts, signed completion, lifecycle)'
	echo '  config contract: current accepts mode; previous rejects only the unsupported mode field'
	echo '  coverage is limited to these operations; see docs/runner-version-skew.md'
	exit 0
fi

repo=$(cd -- "$(dirname -- "$0")/.." && pwd)

# The Go image is the server image's builder stage, digest included.
go_image=$(grep -E '^FROM --platform=\$BUILDPLATFORM golang:[^@ ]+@sha256:[0-9a-f]{64} AS builder$' "$repo/Dockerfile" | awk '{print $3}' | head -n 1)
if [ -z "$go_image" ]; then
	echo 'Dockerfile no longer names a digest-pinned golang builder image' >&2
	exit 1
fi
# The same PostgreSQL pin as hack/test-broker-postgres.sh.
pg_image='postgres:17.4-alpine@sha256:7062a2109c4b51f3c792c7ea01e83ed12ef9a980886e3b3d380a7d2e5f6ce3f5'

previous_rev=${PHASE4_PREVIOUS_REV:-3dc589d07bc87e93a0f83e7275ebd7e64cadf82d}
mod_volume=${PHASE4_GO_MOD_CACHE:-workflows-go-mod}
build_volume=${PHASE4_GO_BUILD_CACHE:-workflows-go-cache}
jobs=${PHASE4_GO_JOBS:-4}
pull=''
if [ "${PHASE4_PULL:-1}" = 1 ]; then
	pull='--pull=missing'
fi

# A linked worktree stores .git as a file that points at the main checkout, so
# mount that metadata at the same absolute path inside the container.
git_mounts_ro=''
if command -v git >/dev/null 2>&1; then
	git_dir=$(git -C "$repo" rev-parse --path-format=absolute --git-dir 2>/dev/null || :)
	common_dir=$(git -C "$repo" rev-parse --path-format=absolute --git-common-dir 2>/dev/null || :)
	case "$git_dir" in
		"$repo" | "$repo"/*) git_dir='' ;;
	esac
	case "$common_dir" in
		"$repo" | "$repo"/*) common_dir='' ;;
	esac
	if [ -n "$git_dir" ]; then
		git_mounts_ro="$git_mounts_ro --mount type=bind,src=$git_dir,dst=$git_dir,readonly"
	fi
	if [ -n "$common_dir" ] && [ "$common_dir" != "$git_dir" ]; then
		git_mounts_ro="$git_mounts_ro --mount type=bind,src=$common_dir,dst=$common_dir,readonly"
	fi
fi

started=$(date +%s)
export started
pair_log=$(mktemp)
run="phase4-pairs-$$"
network="$run-net"
pg="$run-postgres"
go="$run-go"

cleanup() {
	rm -f "$pair_log"
	docker rm -f "$go" >/dev/null 2>&1 || :
	docker rm -f "$pg" >/dev/null 2>&1 || :
	docker network rm "$network" >/dev/null 2>&1 || :
}
trap cleanup EXIT INT TERM

password=$(head -c 24 /dev/urandom | od -An -tx1 | tr -d ' \n')
docker network create "$network" >/dev/null
docker run -d --rm --name "$pg" --network "$network" \
	--tmpfs /var/lib/postgresql/data \
	-e POSTGRES_USER=broker -e POSTGRES_PASSWORD="$password" -e POSTGRES_DB=broker \
	"$pg_image" >/dev/null
i=0
until docker exec "$pg" pg_isready -U broker -d broker >/dev/null 2>&1; do
	i=$((i + 1))
	if [ "$i" -ge 60 ]; then
		echo 'PostgreSQL did not accept connections within 60s; last output:' >&2
		docker logs --tail 20 "$pg" >&2 || :
		exit 1
	fi
	sleep 1
done

# The repository is read-only. The build tree for the previous revision, the
# peer binaries and all run state live in the container's RAM-backed /tmp and
# are removed when the container exits.
if ! docker run --rm --name "$go" --network "$network" $pull \
	--tmpfs /tmp:rw,exec,size=3g \
	--mount "type=bind,src=$repo,dst=/src,readonly" $git_mounts_ro \
	--mount "type=volume,src=$mod_volume,dst=/go/pkg/mod" \
	--mount "type=volume,src=$build_volume,dst=/root/.cache/go-build" \
	-w /src \
	-e PHASE4_DATABASE_URL="postgres://broker:$password@$pg:5432/broker?sslmode=disable" \
	-e PHASE4_PREVIOUS_REV="$previous_rev" \
	-e "PHASE4_GO_JOBS=$jobs" \
	-e GOMAXPROCS="$jobs" -e GOTOOLCHAIN=local -e CGO_ENABLED=0 \
	"$go_image" sh /src/hack/phase4-pairs.sh --inside >"$pair_log"; then
	cat "$pair_log" >&2
	exit 1
fi
cat "$pair_log"
. "$repo/hack/phase4-evidence.sh"
write_evidence pairs < "$pair_log"
