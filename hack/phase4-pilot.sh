#!/usr/bin/env bash
# Inner drill for hack/phase4-lab.sh only. Everything in /lab is ephemeral.
set -euo pipefail
umask 077
[[ ${CLUSTER:-} =~ ^p4lab-[a-f0-9]+$ && ${KUBECONFIG:-} == /lab/config ]]
[[ $(kubectl config current-context) == "kind-$CLUSTER" ]]
[[ $(kubectl get nodes -o name) == "node/$CLUSTER-control-plane" ]]
[[ $(kubectl get ns database -o jsonpath='{.metadata.uid}') == "${LAB_DATABASE_UID:?}" ]]
k() { kubectl --context "kind-$CLUSTER" "$@"; }
rs() { k -n runner-system "$@"; }
db() { k -n database "$@"; }
primary=postgres
sql() { db exec -i "$primary" -- psql -X -qAt -v ON_ERROR_STOP=1 -U postgres -d postgres "$@"; }
vault="$CLUSTER-vault"
v() { docker exec -i "$vault" vault "$@"; }
image="$CLUSTER-broker:local"
worker="$CLUSTER-worker:local"
work=$(mktemp -d /lab/pilot.XXXXXXXX)
cd "$work"
cleanup() {
  if [[ -n ${forward:-} ]]; then kill "$forward" 2>/dev/null || :; fi
  if [[ $(docker inspect -f '{{.State.Paused}}' "$vault") == true ]]; then docker unpause "$vault" >/dev/null; fi
  rm -rf "$work"
}
trap cleanup EXIT
until_ok() {
  local deadline=$((SECONDS+60))
  until "$@"; do
    if (( SECONDS >= deadline )); then echo "Timed out: $1" >&2; return 1; fi
    sleep 1
  done
}

# No existing namespace, production role or externally supplied DSN is accepted.
k create namespace builds-pilot
password=$(openssl rand -hex 32)
printf "CREATE ROLE pilot LOGIN PASSWORD '%s'; GRANT USAGE ON SCHEMA public TO pilot; GRANT SELECT,INSERT,UPDATE,DELETE ON ALL TABLES IN SCHEMA public TO pilot; GRANT USAGE ON ALL SEQUENCES IN SCHEMA public TO pilot;\n" "$password" | sql
printf 'postgres://pilot:%s@postgres.database.svc/postgres?sslmode=disable' "$password" >url
unset password
rs create secret generic runner-broker-pilot-database --from-file=url
plugin=$(openssl rand -hex 32)
printf '%s' "$plugin" >token
rs create secret generic runner-broker-pilot-plugin --from-file=token
printf 'Authorization: Bearer %s\n' "$plugin" >plugin-header
unset plugin
admin=$(openssl rand -hex 32)
printf '[{"token":"%s","scopes":["fleet:read","credentials:write","tokens:write"]}]' "$admin" >tokens.json
printf 'Authorization: Bearer %s\n' "$admin" >admin-header
unset admin
rs create secret generic runner-broker-pilot-admin --from-file=tokens.json
openssl rand -base64 32 >key
rs create secret generic runner-broker-pilot-credential-key --from-file=key
for svc in issuer runner-broker-pilot; do
  dns="$svc.runner-system.svc"
  openssl req -x509 -newkey rsa:2048 -nodes -sha256 -days 1 -subj "/CN=$dns" \
    -addext "subjectAltName=DNS:$dns,IP:127.0.0.1" -keyout "$svc.key" -out "$svc.crt" 2>/dev/null
  rs create secret tls "${svc/issuer/runner-issuer}-tls" --cert="$svc.crt" --key="$svc.key"
done
openssl genpkey -algorithm ED25519 -out issuer.pem
rs create secret generic runner-issuer-signing --from-file=issuer.pem
printf 'pilot-1:' >keys
openssl pkey -in issuer.pem -pubout -outform DER | tail -c 32 | base64 >>keys
openssl rand -hex 32 >token
rs create secret generic runner-issuer-auth --from-file=token
rs create secret generic runner-broker-pilot-identity --from-file=keys --from-file=token --from-file=ca.crt=issuer.crt

# The independent fixture plan is fixed before any request reaches the broker.
# Sign-off is on the exact serialization, not a digest echoed by the issuer.
python3 - <<'PY'
import datetime, hashlib, json, pathlib
plan = dict(namespace='builds-pilot', name='release', uid='pilot-uid')
body = dict(workflow=plan, node='release.remote', operationKey='release-1', retry=0,
            timeoutSeconds=3600, task=dict(image='docker.io/library/busybox@sha256:' + '1'*64, command=['true']),
            credentials=['pilot'], serviceAccount='pilot', creator='lab', template='release')
raw = json.dumps(body, separators=(',', ':')).encode()
pathlib.Path('approved').write_bytes(raw)
pathlib.Path('unapproved').write_bytes(raw + b' ')
metadata = dict(namespace='builds-pilot', pool='pilot', challenge='', workflow=plan, node='release.remote',
                operation='release-1', retry=0, serviceAccount='pilot', creator='lab', template='release',
                digest=hashlib.sha256(raw).hexdigest())
expires = datetime.datetime.now(datetime.timezone.utc) + datetime.timedelta(hours=1)
pathlib.Path('records.json').write_text(json.dumps([dict(request=metadata, expires=expires.isoformat())]))
PY
rs create secret generic runner-issuer-approvals --from-file=records.json

# A real external Transit server on the lab bridge. Never pass its dev root
# token to a Pod. Only the two Transit operations are granted to the broker.
until_ok v status >/dev/null
v secrets enable transit >/dev/null
v write transit/keys/pilot derived=true >/dev/null
printf '%s\n' 'path "transit/encrypt/pilot" { capabilities=["update"] }' 'path "transit/decrypt/pilot" { capabilities=["update"] }' | v policy write pilot - >/dev/null
v token create -policy=pilot -ttl=1h -no-default-policy -field=token >vault-token
docker exec "$vault" tar -C /run/lab -cf - vault-ca.pem | tar -xf - vault-ca.pem
rs create secret generic runner-pilot-vault --from-file=vault-token --from-file=vault-ca.pem
ip=$(docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' "$vault")
[[ $ip =~ ^[0-9.]+$ ]]
render() { sed "s|registry.example.com/workflows-runner-broker:replace-me|$image|g" "/src/deploy/runner-broker/$1.yaml"; }
render identity-issuer | k apply -f -
rs rollout status deployment/runner-issuer --timeout=90s
# Patch the local copy before applying to avoid booting an unverified replica.
render identity-broker | awk -v ip="$ip" '
  /^          env:$/ {print; print "            - {name: BROKER_CREDENTIAL_KMS, value: \"vault://" ip ":8200/v1/transit/keys/pilot\"}"; print "            - {name: VAULT_TOKEN_FILE, value: /vault/vault-token}"; print "            - {name: VAULT_CACERT, value: /vault/vault-ca.pem}"; next}
  /^          volumeMounts:$/ {print; print "            - {name: vault, mountPath: /vault, readOnly: true}"; next}
  /^      volumes:$/ {print; print "        - name: vault"; print "          secret: {secretName: runner-pilot-vault}"; next}
  {print}' | k apply -f -
rs rollout status deployment/runner-broker-pilot --timeout=120s
connect() {
  if [[ -n ${forward:-} ]]; then kill "$forward" 2>/dev/null || :; wait "$forward" || :; fi
  rs port-forward "pod/$1" :8443 >forward.log 2>&1 &
  forward=$!
  for _ in $(seq 1 50); do
    port=$(awk '/Forwarding from 127.0.0.1:/ {split($3,p,":"); print p[2]; exit}' forward.log)
    [[ -n $port ]] && break
    sleep .2
  done
  [[ $port =~ ^[0-9]+$ ]]
  base="https://127.0.0.1:$port"
}
request() { curl -sS --max-time 18 --cacert runner-broker-pilot.crt -H 'Content-Type: application/json' "$@"; }
healthy() {
  request -f -H @admin-header "$base/v1/admin/health" | jq -e '.identity.mode=="required" and .identity.configuredKeys==1 and (.components|length==2 and all(.state=="ok"))' >/dev/null
}
submit() {
  local code
  code=$(request -o /dev/null -w '%{http_code}' -H @plugin-header --data-binary "@$1" "$base/v1/plugin/submit")
  [[ $code == "$2" ]] || { echo "submit: expected $2, got $code" >&2; return 1; }
}
credential() {
  request -o /dev/null -w '%{http_code}' -H @admin-header -X PUT --data '{"entries":[{"name":"PILOT_MARKER","value":"synthetic-only"}]}' "$base/v1/admin/credentials/pilot"
}
mapfile -t replicas < <(rs get pods -l app=runner-broker-pilot -o jsonpath='{range .items[*]}{.metadata.name}{"\n"}{end}')
[[ ${#replicas[@]} == 2 ]]
for pod in "${replicas[@]}"; do
  connect "$pod"
  until_ok healthy
  submit unapproved 403
done
echo 'PASS both replicas require identity, reject unapproved bytes and reach Vault'
rs scale deployment/runner-issuer --replicas=0
rs wait --for=delete pod -l app=runner-issuer --timeout=45s
submit approved 503
[[ $(sql -c "SELECT count(*) FROM runner_broker_jobs WHERE scope='builds-pilot/pilot'") == 0 ]]
rs scale deployment/runner-issuer --replicas=1
rs rollout status deployment/runner-issuer --timeout=90s
[[ $(credential) == 200 ]]
docker pause "$vault" >/dev/null
code=$(credential)
docker unpause "$vault" >/dev/null
[[ $code == 503 || $code == 500 ]] || { echo "unexpected KMS outage response $code" >&2; exit 1; }
[[ $(sql -c "SELECT version FROM runner_broker_credentials WHERE scope='builds-pilot/pilot' AND key_id='vault:transit/keys/pilot'") == 1 ]]
[[ $(credential) == 200 ]]
echo "PASS issuer outage 503, Transit outage $code, no unverified insert or partial credential write"
for pod in "${replicas[@]}"; do connect "$pod"; submit approved 200; done
[[ $(sql -c "SELECT count(*) FROM runner_broker_jobs WHERE scope='builds-pilot/pilot'") == 1 ]]
request -f -H @admin-header --data '{"ttl":"5m"}' "$base/v1/admin/tokens" | jq -er . >join
k -n builds-pilot create secret generic worker-probe --from-file=join --from-file=ca.crt=runner-broker-pilot.crt
k -n builds-pilot run worker --restart=Never --image="$worker" --overrides='{
 "apiVersion":"v1","spec":{"automountServiceAccountToken":false,
 "volumes":[{"name":"pilot","secret":{"secretName":"worker-probe"}}],
 "containers":[{"name":"worker","image":"'"$worker"'","imagePullPolicy":"Never",
 "volumeMounts":[{"name":"pilot","mountPath":"/pilot","readOnly":true}],
 "env":[{"name":"BROKER_CA_FILE","value":"/pilot/ca.crt"}]}]}}'
k -n builds-pilot wait --for=jsonpath='{.status.phase}'=Succeeded pod/worker --timeout=60s
k -n builds-pilot logs worker
[[ $(sql -c "SELECT result->>'phase' FROM runner_broker_jobs WHERE scope='builds-pilot/pilot'") == Succeeded ]]

# A promoted database is not enough: both original broker processes must
# return the acknowledged result without a restart or operator reconfiguration.
bash /src/hack/phase4-database.sh
primary=standby
stored_result() {
  request -f -H @plugin-header --data-binary @approved "$base/v1/plugin/submit" | jq -e '.result.phase=="Succeeded"' >/dev/null
}
for pod in "${replicas[@]}"; do
  connect "$pod"
  until_ok stored_result
  until_ok healthy
  [[ $(rs get pod "$pod" -o jsonpath='{.status.containerStatuses[0].restartCount}') == 0 ]]
done
[[ $(sql -c "SELECT count(*) FROM runner_broker_jobs WHERE scope='builds-pilot/pilot'") == 1 ]]
echo 'PASS both original brokers returned the persisted result after promotion, no restart or duplicate job'
