#!/usr/bin/env bash
# Explicit opt-in only: Kind runs a privileged node; the tools container controls
# the local Docker daemon. Never use a shared daemon or an untrusted checkout.
set -euo pipefail
if [[ $# != 1 || $1 != --disposable ]]; then
  echo 'Usage: bash hack/phase4-lab.sh --disposable (local Docker, privileged Kind)' >&2
  exit 2
fi
cd "$(dirname "$0")/.."
[[ -z ${DOCKER_HOST:-} || $DOCKER_HOST == unix://* ]] || exit 2
[[ $(docker context inspect --format '{{.Endpoints.docker.Host}}') == unix://* ]] || exit 2
umask 077
started=$(date +%s)
revision=$(git rev-parse HEAD)
tree=clean
if [[ -n $(git status --porcelain) ]]; then tree=dirty; fi
node=kindest/node:v1.34.0@sha256:7416a61b42b1662ca6ca89f02028ac133a309a2a30ba309614e8ec94d976dc5a
pg=postgres:17.4-alpine@sha256:7062a2109c4b51f3c792c7ea01e83ed12ef9a980886e3b3d380a7d2e5f6ce3f5
vault=hashicorp/vault:1.20.4@sha256:268bb80aa9c6d13d65fcfa05c0c268caca068952240a8087291a6ce0b66e3a10
go_image=$(awk '/^FROM --platform=\$BUILDPLATFORM golang:.*@sha256:.* AS build$/ {print $3}' Dockerfile.runner-broker)
runtime=$(awk '/^FROM gcr.io\/distroless\/static.*@sha256:/ {print $2}' Dockerfile.runner-broker)
[[ $go_image == golang:*@sha256:* && $runtime == gcr.io/distroless/*@sha256:* ]]
case $(docker info --format '{{.Architecture}}') in
  aarch64|arm64) arch=arm64; checksum=7ea2de9d2d190022ed4a8a4e3ac0636c8a455e460b9a13ccf19f15d07f4f00eb ;;
  x86_64|amd64) arch=amd64; checksum=517ab7fc89ddeed5fa65abf71530d90648d9638ef0c4cde22c2c11f8097b8889 ;;
  *) echo 'Unsupported Docker architecture' >&2; exit 2 ;;
esac
run=p4lab-$(od -An -N8 -tx1 /dev/urandom | tr -d ' ')
work=$(mktemp -d)
tools="$run-tools"
cleanup() {
  status=$?
  trap - EXIT
  set +e
  docker exec "$tools" kind delete cluster --name "$run" >/dev/null 2>&1
  docker rm -fv "$run-control-plane" "$tools" "$run-vault" "$run-build" >/dev/null 2>&1
  docker network rm "$run" >/dev/null 2>&1
  docker volume rm "$run-bin" >/dev/null 2>&1
  docker image rm "$tools:local" "$run-broker:local" "$run-worker:local" "$run-postgres:local" >/dev/null 2>&1
  rm -rf "$work"
  if [[ -n $(docker ps -aq --filter "name=$run") ]]; then
    echo "Inspect leftover resources for $run" >&2
    exit 1
  fi
  exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT TERM

echo "Building isolated lab $run ($revision, $tree, linux/$arch)"
docker network create "$run" >/dev/null
docker build --provenance=false -q -t "$tools:local" --build-arg "ARCH=$arch" --build-arg "CHECKSUM=$checksum" - <<'DOCKER'
FROM registry.k8s.io/kubectl:v1.34.1@sha256:59bafa07ff3a6d4b417e7633ddb9d79a9606ca98bf64bac080b3e65748669250 AS client
FROM docker:28-cli@sha256:625d9431a9f54c5a2bc90f24f0e1c3d55b1349fd857dd85035f98c2c9acbdd4d
COPY --from=client /bin/kubectl /usr/local/bin/kubectl
ARG ARCH
ARG CHECKSUM
RUN apk add --no-cache bash curl jq openssl python3 && \
    wget -q -O /usr/local/bin/kind "https://kind.sigs.k8s.io/dl/v0.30.0/kind-linux-$ARCH" && \
    echo "$CHECKSUM  /usr/local/bin/kind" | sha256sum -c - && chmod +x /usr/local/bin/kind
DOCKER
# Compile once with the repository's named caches. No host binary or
# duplicate BuildKit module cache is required.
docker run --rm --name "$run-build" -v "$PWD:/src:ro" -w /src \
  -v workflows-go-mod:/go/pkg/mod -v workflows-go-cache:/root/.cache/go-build \
  -v "$run-bin:/out" --tmpfs /tmp:exec,size=2g -e CGO_ENABLED=0 -e GOMAXPROCS=4 \
  "$go_image" go build -mod=readonly -trimpath -o /out/ ./cmd/argo-runner-broker ./hack/phase4-worker
for role in broker worker; do
  bin=argo-runner-broker
  if [[ $role == worker ]]; then bin=phase4-worker; fi
  docker run --rm -i -v "$run-bin:/out:ro" "$go_image" sh -ec '
    mkdir /tmp/pkg; cp "/out/$1" /tmp/pkg; cp /dev/stdin /tmp/pkg/Dockerfile
    tar -C /tmp/pkg -cf - .' -- "$bin" <<DOCKER | docker build --provenance=false -q -t "$run-$role:local" -
FROM $runtime
COPY $bin /usr/local/bin/$bin
USER 65532:65532
ENTRYPOINT ["/usr/local/bin/$bin"]
DOCKER
done
for image in "$pg" "$node" "$vault"; do
  docker image inspect "$image" >/dev/null 2>&1 || docker pull "$image" >/dev/null
done
docker run -d --name "$tools" --network "$run" -v /var/run/docker.sock:/var/run/docker.sock \
  -v "$PWD:/src:ro" --tmpfs /lab:mode=0700,size=256m -w /src -e KUBECONFIG=/lab/config \
  -e CLUSTER="$run" -e KIND_EXPERIMENTAL_DOCKER_NETWORK="$run" -e KIND_EXPERIMENTAL_PROVIDER=docker \
  "$tools:local" sleep infinity >/dev/null
docker exec "$tools" kind create cluster --name "$run" --image "$node" --kubeconfig /lab/config
docker exec "$tools" bash -ec '
  kind get kubeconfig --name "$CLUSTER" --internal >/lab/internal
  mv /lab/internal /lab/config
  kubectl wait --for=condition=Ready nodes --all --timeout=100s
  kubectl create namespace builds'
# Import only the selected platform, even on a multi-platform containerd store.
docker tag "$pg" "$run-postgres:local"
docker save --platform "linux/$arch" "$run-broker:local" "$run-worker:local" "$run-postgres:local" |
  docker exec -i "$run-control-plane" ctr -n k8s.io images import - >/dev/null
docker exec "$tools" bash hack/conformance-broker-profiles.sh "$run" "$run-broker:local" "$run-postgres:local" | tee "$work/profiles"
# Dev Vault is memory-only. Do not publish any ports or log its startup output.
docker run -d --name "$run-vault" --network "$run" --tmpfs /run/lab:mode=0700,size=32m \
  -e HOME=/run/lab -e VAULT_ADDR=https://127.0.0.1:8200 -e VAULT_CACERT=/run/lab/vault-ca.pem \
  --entrypoint sh "$vault" -ec 'exec vault server -dev -dev-tls -dev-tls-cert-dir=/run/lab \
    -dev-tls-san="$(hostname -i | cut -d" " -f1)" -dev-listen-address=0.0.0.0:8200 >/dev/null 2>&1' >/dev/null
uid=$(docker exec "$tools" kubectl get ns database -o jsonpath='{.metadata.uid}')
docker exec -e LAB_DATABASE_UID="$uid" "$tools" bash hack/phase4-pilot.sh | tee "$work/pilot"
mkdir -p dist/phase4
# Retain only explicit pass markers and pinned build provenance, never raw logs.
grep -hE '^(PASS |ClusterIP client completed)' "$work/profiles" "$work/pilot" |
  docker exec -i "$tools" jq -Rn --arg revision "$revision" --arg tree "$tree" --arg arch "$arch" \
    --arg node "$node" --arg postgres "$pg" --arg vault "$vault" --arg go "$go_image" \
    --arg broker "$(docker image inspect "$run-broker:local" --format '{{.Id}}')" \
    --arg worker "$(docker image inspect "$run-worker:local" --format '{{.Id}}')" \
    --argjson started "$started" --argjson finished "$(date +%s)" \
    '{revision:$revision,tree:$tree,arch:$arch,images:{node:$node,postgres:$postgres,vault:$vault,go:$go,broker:$broker,worker:$worker},startedUnix:$started,finishedUnix:$finished,checks:[inputs]}' >"$work/lab.json"
mv "$work/lab.json" dist/phase4/lab.json
echo 'Verified evidence: dist/phase4/lab.json'
