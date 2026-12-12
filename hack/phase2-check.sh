#!/bin/sh
# Validate the Phase 2 work with the repository's pinned containers.
#
# Usage: hack/phase2-check.sh [compatibility|ui|e2e|all]
#
#   compatibility  Build the UI bundle, fetch the registered upstream tags,
#                  run make compatibility and make test-hack, run the
#                  persistence tests and the disposable PostgreSQL broker suite.
#   ui             Run the UI unit tests and lint in a throwaway copy, so
#                  eslint --fix cannot change your tracked sources.
#   e2e            Run the mock-backed Playwright suite against a UI dev server
#                  on a private Docker network, over HTTPS so browser APIs that
#                  need a secure context work. The sources are copied into a
#                  writable directory, because Docker cannot create the
#                  node_modules mountpoint inside the read-only checkout.
#   all            Run every mode in that order (the default).
#
# Nothing is installed on the host and no tracked file is changed. The Go
# module and build caches, the UI node_modules volume and the Yarn cache are
# reused between runs. Images are pinned: Go and Node come from the Dockerfile
# with their digests, and the Playwright image tag is the exact @playwright/test
# version in ui/yarn.lock. Override only for a deliberate upgrade:
#   PHASE2_PLAYWRIGHT_IMAGE=mcr.microsoft.com/playwright:vX.Y.Z
# Containers and the E2E network are removed on exit; PHASE2_KEEP=1 keeps the
# E2E dev-server container and network for inspection (the kept dev server
# serves the source copy it took at start, not later edits).

set -eu

repo=$(cd -- "$(dirname -- "$0")/.." && pwd)
mode=${1:-all}
case "$mode" in
	compatibility | ui | e2e | all) ;;
	*)
		echo "usage: $0 [compatibility|ui|e2e|all]" >&2
		exit 2
		;;
esac

go_image=$(grep -E '^FROM --platform=\$BUILDPLATFORM golang:[^@ ]+@sha256:[0-9a-f]{64} AS builder$' "$repo/Dockerfile" | awk '{print $3}' | head -n 1)
node_image=$(grep -E '^FROM --platform=\$BUILDPLATFORM node:[^@ ]+@sha256:[0-9a-f]{64} AS argo-ui$' "$repo/Dockerfile" | awk '{print $3}' | head -n 1)
playwright_version=$(sed -n '/^"@playwright\/test@/{n;s/^  version "\(.*\)"$/\1/p;q;}' "$repo/ui/yarn.lock")
if [ -z "$go_image" ] || [ -z "$node_image" ] || [ -z "$playwright_version" ]; then
	echo 'could not read the pinned Go, Node or Playwright version from the repository' >&2
	exit 1
fi
playwright_image=${PHASE2_PLAYWRIGHT_IMAGE:-mcr.microsoft.com/playwright:v$playwright_version}

mod_volume=${PHASE2_GO_MOD_CACHE:-workflows-go-mod}
build_volume=${PHASE2_GO_BUILD_CACHE:-workflows-go-cache}
ui_modules=${PHASE2_UI_MODULE_VOLUME:-workflows-ui-nm}
e2e_modules=${PHASE2_E2E_MODULE_VOLUME:-workflows-ui-e2e-nm}
yarn_cache=${PHASE2_YARN_CACHE:-workflows-ui-yarn}
go_jobs=${PHASE2_GO_JOBS:-3}
e2e_ready_limit=${PHASE2_E2E_READY_LIMIT:-180}

# A linked worktree stores .git as a file that points at the main checkout, so
# mount that metadata at the same absolute path inside the container. A normal
# clone keeps both paths under the already-mounted checkout.
git_mounts_ro=''
git_mounts_rw=''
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
		git_mounts_rw="$git_mounts_rw --mount type=bind,src=$git_dir,dst=$git_dir"
	fi
	if [ -n "$common_dir" ] && [ "$common_dir" != "$git_dir" ]; then
		git_mounts_ro="$git_mounts_ro --mount type=bind,src=$common_dir,dst=$common_dir,readonly"
		git_mounts_rw="$git_mounts_rw --mount type=bind,src=$common_dir,dst=$common_dir"
	fi
fi

tracked_state() {
	if command -v git >/dev/null 2>&1 && git -C "$repo" rev-parse --is-inside-work-tree >/dev/null 2>&1; then
		git -C "$repo" status --porcelain --untracked-files=no
	fi
}

initial_state=$(tracked_state)
e2e_network=''
e2e_dev=''

cleanup() {
	status=$?
	trap - EXIT
	if [ "${PHASE2_KEEP:-}" = 1 ] && [ -n "$e2e_dev$e2e_network" ]; then
		echo "keeping E2E container ${e2e_dev:-none} and network ${e2e_network:-none}"
	else
		if [ -n "$e2e_dev" ]; then
			docker rm -f "$e2e_dev" >/dev/null 2>&1 || :
		fi
		if [ -n "$e2e_network" ]; then
			docker network rm "$e2e_network" >/dev/null 2>&1 || :
		fi
	fi
	if [ "$status" -eq 0 ]; then
		current_state=$(tracked_state)
		if [ "$current_state" != "$initial_state" ]; then
			echo 'a check changed tracked files; review before committing:' >&2
			printf '%s\n' "$current_state" >&2
			status=1
		fi
	fi
	exit "$status"
}
trap cleanup EXIT

build_ui() {
	echo '[1/4] building the UI bundle in the pinned Node image'
	docker run --rm --name "phase2-ui-build-$$" \
		--mount "type=bind,src=$repo,dst=/src" \
		--mount "type=volume,src=$ui_modules,dst=/src/ui/node_modules" \
		--mount "type=volume,src=$yarn_cache,dst=/root/.cache/yarn" \
		-w /src "$node_image" \
		sh -ec 'apk add --no-cache git >/dev/null && yarn --cwd ui install --frozen-lockfile && yarn --cwd ui build'
}

fetch_upstream_tags() {
	missing=''
	for tag in $(sed -n 's/.*"tag": *"\([^"]*\)".*/\1/p' "$repo/hack/upstream-versions.json"); do
		if ! git -C "$repo" rev-parse --verify --quiet "refs/tags/$tag" >/dev/null 2>&1; then
			missing="$missing $tag"
		fi
	done
	if [ -z "$missing" ]; then
		echo 'all registered upstream tags are present'
		return
	fi
	echo "fetching upstream tags:$missing"
	docker run --rm --name "phase2-tags-$$" \
		--mount "type=bind,src=$repo,dst=/src" $git_mounts_rw \
		-w /src "$go_image" \
		sh -ec 'apk add --no-cache git python3 >/dev/null
			git config --global --add safe.directory /src
			python3 hack/fetch-upstream-versions.py'
}

run_compatibility() {
	build_ui

	echo '[2/4] checking upstream tags and the API contract'
	fetch_upstream_tags

	echo '[3/4] running make compatibility and make test-hack'
	docker run --rm --name "phase2-compatibility-$$" \
		--tmpfs /tmp:rw,exec,size=2g \
		--mount "type=bind,src=$repo,dst=/src,readonly" $git_mounts_ro \
		--mount "type=volume,src=$mod_volume,dst=/go/pkg/mod" \
		--mount "type=volume,src=$build_volume,dst=/root/.cache/go-build" \
		-w /src \
		-e GOFLAGS="-mod=readonly -tags=kubernetes_protomessage_one_more_release -p=$go_jobs" \
		-e GOMAXPROCS="$go_jobs" -e GOTOOLCHAIN=local -e CGO_ENABLED=0 \
		"$go_image" sh -ec '
			set -eu
			apk add --no-cache git make python3 bash ca-certificates >/dev/null
			git config --global --add safe.directory /src
			make compatibility
			make test-hack
			go test -count=1 ./persist/sqldb/...
		'

	echo '[4/4] running the broker suite against a disposable PostgreSQL'
	sh "$repo/hack/test-broker-postgres.sh"
}

run_ui() {
	echo '[1/2] running UI unit tests in a throwaway copy'
	# eslint --fix must not touch the checkout, so copy the sources (never the
	# host node_modules) and run both targets against the copy.
	docker run --rm --name "phase2-ui-$$" \
		--mount "type=bind,src=$repo,dst=/src,readonly" \
		--mount "type=volume,src=$ui_modules,dst=/work/ui/node_modules" \
		--mount "type=volume,src=$yarn_cache,dst=/root/.cache/yarn" \
		-w /work "$node_image" sh -ec '
			set -eu
			mkdir -p /work
			(cd /src && tar -cf - --exclude=./ui/node_modules --exclude=./ui/dist --exclude=./.git .) | (cd /work && tar -xf -)
			apk add --no-cache git make bash >/dev/null
			yarn --cwd ui install --frozen-lockfile
			make test-ui
			make lint
		'
	echo '[2/2] UI unit tests and lint passed'
}

run_e2e() {
	e2e_network="phase2-e2e-$$"
	e2e_dev="phase2-ui-$$"
	docker network create "$e2e_network" >/dev/null

	# The dev server and the browser run in the Playwright image, so both see
	# the same libc and browser build. This volume is separate from the Alpine
	# UI volume because native modules are not portable between them.
	#
	# Docker cannot create a mountpoint inside the read-only checkout, so each
	# container copies the sources to /work and mounts the node_modules volume
	# there. That also keeps the dev server and the tests from writing to the
	# checkout, as the UI unit-test mode does.
	echo '[1/3] installing UI dependencies in the pinned Playwright image'
	docker run --rm --name "${e2e_dev}-install" \
		--mount "type=bind,src=$repo,dst=/src,readonly" \
		--mount "type=volume,src=$e2e_modules,dst=/work/ui/node_modules" \
		--mount "type=volume,src=$yarn_cache,dst=/root/.cache/yarn" \
		-w /work/ui "$playwright_image" \
		sh -ec 'mkdir -p /work && (cd /src && tar -cf - --exclude=./ui/node_modules --exclude=./ui/dist --exclude=./.git .) | (cd /work && tar -xf -)
			if ! command -v git >/dev/null 2>&1; then apt-get update >/dev/null && apt-get install -y --no-install-recommends git ca-certificates >/dev/null; fi
			npm install --global yarn@1.22.22 >/dev/null && yarn install --frozen-lockfile'

	echo '[2/3] starting the mock UI server on the private network'
	# The dev server serves HTTPS with a generated certificate, so the browser
	# sees a secure context: clipboard access and other restricted APIs are
	# unavailable on a plain-HTTP origin that is not localhost. Playwright
	# ignores the certificate error because the mock suite intercepts the API.
	docker run -d --rm --name "$e2e_dev" --network "$e2e_network" \
		--mount "type=bind,src=$repo,dst=/src,readonly" \
		--mount "type=volume,src=$e2e_modules,dst=/work/ui/node_modules" \
		--mount "type=volume,src=$yarn_cache,dst=/root/.cache/yarn" \
		-w /work/ui -e ARGO_UI_SECURE=true "$playwright_image" \
		sh -ec 'mkdir -p /work && (cd /src && tar -cf - --exclude=./ui/node_modules --exclude=./ui/dist --exclude=./.git .) | (cd /work && tar -xf -)
			exec node_modules/.bin/webpack-dev-server --host 0.0.0.0 --allowed-hosts all' >/dev/null

	i=0
	until docker exec -e NODE_TLS_REJECT_UNAUTHORIZED=0 "$e2e_dev" node -e 'fetch("https://127.0.0.1:8080/").then(r => process.exit(r.ok ? 0 : 1)).catch(() => process.exit(1))' >/dev/null 2>&1; do
		i=$((i + 1))
		if [ "$(docker inspect -f '{{.State.Running}}' "$e2e_dev" 2>/dev/null || echo false)" != true ]; then
			echo 'the UI dev server exited before it was ready; last output:' >&2
			docker logs --tail 40 "$e2e_dev" >&2 || :
			exit 1
		fi
		if [ "$i" -ge "$e2e_ready_limit" ]; then
			echo "the UI dev server was not ready within ${e2e_ready_limit} checks; last output:" >&2
			docker logs --tail 40 "$e2e_dev" >&2 || :
			exit 1
		fi
		sleep 2
	done

	echo '[3/3] running the mock-backed Playwright suite'
	docker run --rm --name "${e2e_dev}-playwright" --network "$e2e_network" --init --ipc=host --shm-size=1g \
		--mount "type=bind,src=$repo,dst=/src,readonly" \
		--mount "type=volume,src=$e2e_modules,dst=/work/ui/node_modules" \
		--mount "type=volume,src=$yarn_cache,dst=/root/.cache/yarn" \
		-w /work/ui \
		-e CI=true -e PLAYWRIGHT_SKIP_BROWSER_DOWNLOAD=1 \
		-e ARGO_UI_BASE_URL="https://$e2e_dev:8080" \
		"$playwright_image" sh -ec '
			set -eu
			mkdir -p /work && (cd /src && tar -cf - --exclude=./ui/node_modules --exclude=./ui/dist --exclude=./.git .) | (cd /work && tar -xf -)
			node <<-'"'"'JS'"'"'
			const assert = require("node:assert/strict");
			const fs = require("node:fs");
			const image = JSON.parse(fs.readFileSync("/ms-playwright/.docker-info", "utf8"));
			const pkg = require("./node_modules/@playwright/test/package.json");
			assert.equal(pkg.version, image.driverVersion, "update the Playwright image to match ui/yarn.lock");
			JS
			exec node_modules/.bin/playwright test -c playwright.mock.config.ts --output=/tmp/playwright-results
		'
	echo 'the mock-backed Playwright suite passed'
}

case "$mode" in
	compatibility) run_compatibility ;;
	ui) run_ui ;;
	e2e) run_e2e ;;
	all)
		run_compatibility
		run_ui
		run_e2e
		;;
esac

echo "phase 2 $mode check passed"
