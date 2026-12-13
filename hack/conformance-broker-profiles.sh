#!/usr/bin/env bash
# Run only in the ephemeral Kind cluster created by conformance-runner-version.sh.
set -euo pipefail
umask 077
cluster=${1:?Kind cluster name}
image=${2:?loaded broker image}
postgres=${3:?PostgreSQL image}
root=$(cd "$(dirname "$0")/.." && pwd)
[[ -n ${KUBECONFIG:-} && $(kubectl config current-context) == "kind-$cluster" ]]
k() { kubectl --context "kind-$cluster" "$@"; }
work=$(mktemp -d)
cleanup() {
  if [[ -n ${forward:-} ]]; then kill "$forward" 2>/dev/null || :; fi
  rm -rf "$work"
}
trap cleanup EXIT

# Create, never replace, the fixture namespaces. The parent destroys the cluster.
k create namespace database
k create namespace runner-system
password=$(openssl rand -hex 32)
printf '%s' "$password" > "$work/password"
printf 'postgres://postgres:%s@postgres.database.svc/postgres?sslmode=disable' "$password" > "$work/url"
k -n database create secret generic fixture --from-file="$work/password" --from-file="$work/url"
k -n database run postgres --image="$postgres" --restart=Never --port=5432 --overrides='{
  "apiVersion":"v1", "spec":{"automountServiceAccountToken":false,"containers":[{
    "name":"postgres","image":"'"$postgres"'","ports":[{"containerPort":5432}],
    "env":[{"name":"POSTGRES_PASSWORD","valueFrom":{"secretKeyRef":{"name":"fixture","key":"password"}}}],
    "readinessProbe":{"exec":{"command":["pg_isready","-h","127.0.0.1","-U","postgres"]},"periodSeconds":2}
  }]}}'
k -n database expose pod postgres --port=5432
k -n database wait --for=condition=Ready pod/postgres --timeout=180s
# Pod readiness can precede EndpointSlice and kube-proxy propagation. The
# migration process only pings once, so first exercise its actual Service DNS.
k -n database exec postgres -- sh -ec '
  for i in $(seq 1 30); do
    if pg_isready -t 2 -h postgres.database.svc -U postgres; then exit 0; fi
    sleep 1
  done
  exit 1'
k -n database run migrate --image="$image" --restart=Never --overrides='{
  "apiVersion":"v1", "spec":{"automountServiceAccountToken":false,"containers":[{
    "name":"migrate","image":"'"$image"'","imagePullPolicy":"Never","args":["migrate"],
    "env":[{"name":"BROKER_DATABASE_URL","valueFrom":{"secretKeyRef":{"name":"fixture","key":"url"}}}]
  }]}}'
k -n database wait --for=jsonpath='{.status.phase}'=Succeeded pod/migrate --timeout=90s

openssl req -x509 -newkey rsa:2048 -nodes -sha256 -days 1 -subj '/CN=runner-broker.runner-system.svc' \
  -addext 'subjectAltName=DNS:runner-broker.runner-system.svc,IP:127.0.0.1' \
  -keyout "$work/tls.key" -out "$work/tls.crt" 2>"$work/openssl.log"
openssl rand -hex 32 > "$work/token"
openssl rand -base64 32 > "$work/key"
admin=$(openssl rand -hex 32)
printf '[{"token":"%s","scopes":["fleet:read"]}]' "$admin" > "$work/tokens.json"
printf 'Authorization: Bearer %s\n' "$admin" > "$work/header"
k -n runner-system create secret tls runner-broker-tls --cert="$work/tls.crt" --key="$work/tls.key"
k -n runner-system create secret generic runner-broker-database --from-file="$work/url"
k -n runner-system create secret generic runner-broker-plugin --from-file="$work/token"
k -n runner-system create secret generic runner-broker-credential-key --from-file="$work/key"
k -n runner-system create secret generic runner-broker-admin --from-file="$work/tokens.json"

# Use the real CLI inside builds, via ClusterIP and verified TLS (not a
# port-forward bound to one pod). The Secret carries only the read token.
printf '%s' "$admin" > "$work/read-token"
k -n builds create secret generic profile-probe --from-file="$work/read-token" --from-file="$work/tls.crt"
service_probe() {
  local name="probe-$1"
  k -n builds run "$name" --restart=Never --image="$image" --overrides='{
    "apiVersion":"v1","spec":{"automountServiceAccountToken":false,
    "volumes":[{"name":"probe","secret":{"secretName":"profile-probe"}}],
    "containers":[{"name":"probe","image":"'"$image"'","imagePullPolicy":"Never",
      "args":["tokens","list"],"volumeMounts":[{"name":"probe","mountPath":"/probe","readOnly":true}],
      "env":[{"name":"BROKER_URL","value":"https://runner-broker.runner-system.svc:8443"},
             {"name":"BROKER_CA_FILE","value":"/probe/tls.crt"},
             {"name":"BROKER_ADMIN_TOKEN_FILE","value":"/probe/read-token"}]}]}}'
  k -n builds wait --for=jsonpath='{.status.phase}'=Succeeded "pod/$name" --timeout=60s
}

for profile in evaluation standard restricted; do
  echo "Testing $profile broker deployment"
  manifest="$work/$profile.yaml"
  sed "s|registry.example.com/workflows-runner-broker:replace-me|$image|g" \
    "$root/deploy/runner-broker/profiles/$profile/broker.yaml" > "$manifest"
  k apply -f "$manifest"
  k -n runner-system rollout status deployment/runner-broker --timeout=120s
  if [[ $profile != evaluation ]]; then
    k -n runner-system get networkpolicy/runner-broker resourcequota/runner-broker
  fi
  k -n runner-system port-forward service/runner-broker :8443 > "$work/forward" 2>&1 &
  forward=$!
  port=''
  for _ in $(seq 1 30); do
    port=$(awk '/Forwarding from 127.0.0.1:/ {split($3,p,":"); print p[2]; exit}' "$work/forward")
    [[ -n $port ]] && break
    sleep 1
  done
  [[ $port =~ ^[0-9]+$ ]]
  curl --fail --silent --show-error --max-time 15 --cacert "$work/tls.crt" -H "@$work/header" \
    "https://127.0.0.1:$port/v1/admin/health" | jq -e '
      [.components[] | select(.state=="ok") | .component] | sort == ["credential-provider","database"]'
  kill "$forward" 2>/dev/null || :
  wait "$forward" || :
  forward=''
  if [[ $profile == standard ]]; then
    k -n runner-system scale deployment/runner-broker --replicas=2
    k -n runner-system rollout status deployment/runner-broker --timeout=120s
    service_probe before
    victim=$(k -n runner-system get pods -l app=runner-broker -o jsonpath='{.items[0].metadata.name}')
    start=$SECONDS
    k -n runner-system delete pod "$victim" --wait=false
    k -n runner-system wait --for=delete "pod/$victim" --timeout=45s
    service_probe after
    elapsed=$((SECONDS-start))
    echo "ClusterIP client completed after broker replacement in ${elapsed}s"
    (( elapsed <= 60 ))
    k -n runner-system rollout status deployment/runner-broker --timeout=120s
  fi
  k delete -f "$manifest" --wait=true --timeout=90s
  k -n runner-system wait --for=delete pod -l app=runner-broker --timeout=90s
  echo "PASS $profile: deployment, probes, TLS, scoped health, database and keyring"
done
