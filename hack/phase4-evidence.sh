# Sourced by the two drivers. Never publish raw logs or temporary key volumes.
write_evidence() {
    lane=$1
    tree=clean
    if [ -n "$(git -C "$repo" status --porcelain)" ]; then tree=dirty; fi
    out="$repo/dist/phase4"
    mkdir -p "$out"
    docker run -i --rm --network none -v "$repo:/src:ro" -w /src \
        python:3.13-alpine@sha256:9ef1a599f863231c3d91e941389bfdc4a2d6070557243d54df1a4e57015b960e \
        python3 -B hack/phase4-evidence.py "$lane" "$(git -C "$repo" rev-parse HEAD)" "$tree" "$started" "$go_image" "$pg_image" > "$out/$lane.json.tmp" || return 1
    mv "$out/$lane.json.tmp" "$out/$lane.json"
    echo "Verified evidence: dist/phase4/$lane.json"
}
