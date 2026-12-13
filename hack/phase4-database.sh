#!/usr/bin/env bash
# Only the throwaway database created by phase4-lab.sh may be promoted.
set -euo pipefail
[[ ${CLUSTER:-} =~ ^p4lab-[a-f0-9]+$ && ${KUBECONFIG:-} == /lab/config ]]
[[ $(kubectl config current-context) == "kind-$CLUSTER" ]]
[[ $(kubectl get nodes -o name) == "node/$CLUSTER-control-plane" ]]
[[ $(kubectl get ns database -o jsonpath='{.metadata.uid}') == "${LAB_DATABASE_UID:?}" ]]
db() { kubectl --context "kind-$CLUSTER" -n database "$@"; }
primary=postgres
sql() { db exec -i "$primary" -- psql -X -Atq -U postgres -v ON_ERROR_STOP=1 "$@"; }
[[ $(sql -c "SELECT count(*) FROM runner_broker_jobs WHERE scope='builds-pilot/pilot' AND result->>'phase'='Succeeded'") == 1 ]]
cidr=$(kubectl get node -o jsonpath='{.items[0].spec.podCIDR}')
[[ $cidr =~ ^10\.[0-9]+\.[0-9]+\.[0-9]+/[0-9]+$ ]]
db exec postgres -- sh -ec 'printf "host replication postgres %s scram-sha-256\n" "$1" >>"$PGDATA/pg_hba.conf"' -- "$cidr"
sql -c 'SELECT pg_reload_conf()' >/dev/null
# Keep all replication traffic on the disposable Kind pod network. The
# credentials and data directory disappear with this cluster.
sed "s|postgres:17.4-alpine|$CLUSTER-postgres:local|" <<'YAML' | db create -f -
apiVersion: v1
kind: Pod
metadata:
  name: standby
  labels: {run: standby}
spec:
  automountServiceAccountToken: false
  restartPolicy: Never
  securityContext: {runAsUser: 70, runAsGroup: 70, runAsNonRoot: true}
  containers:
    - name: standby
      image: postgres:17.4-alpine
      imagePullPolicy: Never
      env:
        - name: PGPASSWORD
          valueFrom: {secretKeyRef: {name: fixture, key: password}}
      command: [sh, -ec]
      args:
        - |
          pg_basebackup -h postgres.database.svc -U postgres -D /tmp/standby -R -X stream -w
          exec postgres -D /tmp/standby -c listen_addresses='*'
      readinessProbe:
        exec: {command: [pg_isready, -h, 127.0.0.1, -U, postgres]}
        periodSeconds: 2
YAML
db wait --for=condition=Ready pod/standby --timeout=120s
[[ $(db exec standby -- psql -XAtq -U postgres -c 'SELECT pg_is_in_recovery()') == t ]]
sql -c "ALTER SYSTEM SET synchronous_standby_names='*'"
sql -c 'SELECT pg_reload_conf()' >/dev/null
for _ in $(seq 1 30); do
  synced=$(sql -c "SELECT count(*) FROM pg_stat_replication WHERE state='streaming' AND sync_state='sync'")
  [[ $synced == 1 ]] && break
  sleep 1
done
[[ $synced == 1 ]]
# Use a separate scope so the synthetic records cannot be claimed. No real
# submissions, credential values, request bodies or production logs are copied.
sql <<'SQL'
SET statement_timeout='90s';
SET synchronous_commit='remote_apply';
BEGIN;
INSERT INTO runner_broker_jobs (id,scope,request,fingerprint,capabilities,deadline,interest,attempt,result,finished,worker_reported)
SELECT 'fixture-'||n,'lab/history',jsonb_build_object('node','fixture.'||n,'padding',repeat(md5(n::text),32)),
 md5(n::text),'{}',now(),now(),1,'{"phase":"Succeeded"}',now(),true FROM generate_series(1,100000) n;
INSERT INTO runner_broker_attempts(job,scope,execution_id,attempt,worker,ended,outcome)
SELECT id,scope,execution_id,1,'test-worker',now(),'Succeeded' FROM runner_broker_jobs WHERE scope='lab/history';
COMMIT;
SQL
snapshot() {
  sql -d "$1" <<'SQL'
SELECT count(*),md5(string_agg(md5(to_jsonb(j)::text),'' ORDER BY j.id)) FROM runner_broker_jobs j;
SELECT count(*),md5(string_agg(md5(to_jsonb(a)::text),'' ORDER BY a.seq)) FROM runner_broker_attempts a;
SELECT count(*),md5(string_agg(md5(to_jsonb(c)::text),'' ORDER BY c.scope,c.name)) FROM runner_broker_credentials c;
SQL
}
expected=$(snapshot postgres)
[[ $(sql -c 'SELECT count(*) FROM runner_broker_jobs') == 100001 ]]
[[ $(sql -c 'SELECT count(*) FROM runner_broker_attempts') == 100001 ]]
[[ $(db exec standby -- psql -U postgres -Atq -c 'SELECT count(*) FROM runner_broker_jobs') == 100001 ]]
echo 'PASS remote_apply replicated 100001 jobs and 100001 attempts including the signed pilot result'
# Fence the old primary before promotion. This is deliberately manual, not
# automatic leader election. Neither the standby nor the old primary restarts.
start=$SECONDS
db delete pod postgres --wait=true --timeout=45s
primary=standby
db exec standby -- pg_ctl -D /tmp/standby -w -t 30 promote
db patch service postgres --type=merge -p '{"spec":{"selector":{"run":"standby"}}}'
for _ in $(seq 1 30); do
  if db exec standby -- psql -XAtq -h postgres.database.svc -U postgres -v ON_ERROR_STOP=1 -c 'CREATE TABLE IF NOT EXISTS lab_reconnected(id integer)' 2>/dev/null; then
    break
  fi
  sleep 1
done
db exec standby -- psql -XAtq -h postgres.database.svc -U postgres -v ON_ERROR_STOP=1 -c 'INSERT INTO lab_reconnected VALUES(1)'
elapsed=$((SECONDS-start))
(( elapsed <= 60 ))
[[ $(snapshot postgres) == "$expected" ]]
echo "PASS promoted standby through unchanged Service DNS in ${elapsed}s; row counts and digests match"
# Stream the backup directly into a separate empty database without ever
# storing the dump on the host or mounting any Transit key material.
db exec standby -- createdb -U postgres lab_restore
start=$SECONDS
db exec standby -- pg_dump -U postgres -Fc -d postgres | db exec -i standby -- pg_restore -U postgres -d lab_restore --no-owner --exit-on-error
[[ $(snapshot lab_restore) == "$expected" ]]
elapsed=$((SECONDS-start))
(( elapsed <= 300 ))
echo "PASS restored 100001 jobs and 100001 attempts plus encrypted credentials in ${elapsed}s"
