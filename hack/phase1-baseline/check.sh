#!/bin/sh
# Check the Phase 1 baseline without measuring anything (docs/phase1-baseline.md):
# the harness's own tests, that the committed results are well-formed and that
# the tool reads them. Everything runs in the pinned Go container; no database
# is needed. A pull request and the scheduled run both run this after a run.

set -eu

. "$(cd -- "$(dirname -- "$0")" && pwd)/lib.sh"

go_container phase1-baseline-check sh -c '
	set -eu
	go test -count=1 ./hack/phase1-baseline/...
	for profile in full smoke; do
		for reference in phase1-baseline phase2-baseline; do
			go run ./hack/phase1-baseline/tool validate --profile "$profile" "hack/$reference/results/$profile"
		done
	done
'
