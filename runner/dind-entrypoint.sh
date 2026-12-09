#!/bin/sh
# Entry point of the containerised runner (Dockerfile.runner, docs/runners.md).
#
# Starts the inner Docker daemon in the operator-selected flavour, waits for
# it, then supervises the argo-runner command with DOCKER_HOST pointing at the
# inner socket. Job containers never see that socket: the executor only ever
# mounts the per-job workspace volume.
#
#   DIND_MODE=rootless    (default) dockerd under rootlesskit as uid 1000.
#                         Requires the host to allow unprivileged user
#                         namespaces for rootlesskit (Ubuntu 23.10+ hosts
#                         need an AppArmor profile or the sysctl; see
#                         docs/runners.md).
#   DIND_MODE=privileged  dockerd as root; start with --privileged -u 0
#                         --cgroupns=private. Refused unless explicitly
#                         selected because a container escape then reaches
#                         the host.
#   DIND_MODE=sysbox     dockerd as root inside a Sysbox container; start
#                         with --runtime=sysbox-runc (no --privileged).

set -eu

mode="${DIND_MODE:-rootless}"
uid="$(id -u)"

log() { echo "[argo-runner-dind] $*"; }

case "$mode" in
  rootless)
    ;;
  privileged)
    if [ "$uid" != "0" ]; then
      log "ERROR: DIND_MODE=privileged needs root; start with -u 0 --privileged --cgroupns=private."
      exit 1
    fi
    log "WARNING: DIND_MODE=privileged runs the inner dockerd as root with the"
    log "WARNING: container privileged. A job container escape can then reach the"
    log "WARNING: host. Prefer DIND_MODE=rootless, or DIND_MODE=sysbox with the"
    log "WARNING: sysbox-runc runtime; use --once on throwaway hosts."
    ;;
  sysbox)
    if [ "$uid" != "0" ]; then
      log "ERROR: DIND_MODE=sysbox needs root inside the Sysbox container; start with -u 0 --runtime=sysbox-runc."
      exit 1
    fi
    log "WARNING: DIND_MODE=sysbox runs dockerd as root inside the Sysbox VM-like"
    log "WARNING: container. Keep the runtime actually sysbox-runc: starting it"
    log "WARNING: without Sysbox degrades to a privileged container."
    ;;
  *)
    log "ERROR: unknown DIND_MODE '$mode' (use rootless, privileged, or sysbox)."
    exit 1
    ;;
esac

if [ "$mode" = rootless ]; then
  export XDG_RUNTIME_DIR="${XDG_RUNTIME_DIR:-/run/user/$uid}"
  missing=''
  need() { missing="$missing
  - $*"; }
  [ "$uid" = 1000 ] || need "uid 1000 (got $uid; start without -u)"
  sysctl=/proc/sys/kernel/apparmor_restrict_unprivileged_userns
  if [ -r "$sysctl" ] && [ "$(cat "$sysctl")" != 0 ]; then need 'host sysctl kernel.apparmor_restrict_unprivileged_userns=0'; fi
  for device in /dev/fuse /dev/net/tun; do [ -c "$device" ] || need "--device $device"; done
  if [ "$(cat /sys/module/apparmor/parameters/enabled 2>/dev/null || :)" = Y ] || [ -e /proc/self/attr/apparmor/current ]; then
    profile=/proc/self/attr/apparmor/current
    [ -r "$profile" ] || profile=/proc/self/attr/current
    case "$(cat "$profile" 2>/dev/null || :)" in unconfined*) ;; *) need '--security-opt apparmor=unconfined';; esac
  fi
  grep -Eq '^Seccomp:[[:space:]]+0$' /proc/self/status || need '--security-opt seccomp=unconfined'
  if awk '$5 ~ /^\/proc\/(kcore|keys|timer_list|asound|scsi|sys|sysrq-trigger)$/ {masked=1} END {exit !masked}' /proc/self/mountinfo; then need '--security-opt systempaths=unconfined (masked /proc paths prevent nested container init)'; fi
  if [ -n "$missing" ]; then log "ERROR: DIND_MODE=rootless cannot start. Missing:$missing"; exit 1; fi
  dockerSocket="$XDG_RUNTIME_DIR/docker.sock"
else
  dockerSocket=/var/run/docker.sock
  # The bundled dind helper enables cgroup v2 nesting below its current
  # cgroup mount. Refuse the host namespace before invoking it.
  if [ -f /sys/fs/cgroup/cgroup.controllers ] && ! grep -qx '0::/' /proc/self/cgroup; then
    log "ERROR: rootful DinD needs a private cgroup namespace. Use --cgroupns=private with Docker."
    exit 1
  fi
fi

if [ -e "$dockerSocket" ] || [ -L "$dockerSocket" ]; then
  /usr/local/bin/argo-runner dind-clean-socket "$dockerSocket"
fi

# The bundled entrypoint sets up rootlesskit or delegates cgroup controllers
# before starting dockerd. The explicit command and socket prevent the stock
# entrypoint from also opening a TCP listener.
export DOCKER_HOST="unix://$dockerSocket"
dockerd-entrypoint.sh dockerd --host="$DOCKER_HOST" &
daemon_pid=$!
runner_pid=''
shutdown() {
  trap '' INT TERM
  if [ -n "$runner_pid" ]; then kill -TERM "$runner_pid" 2>/dev/null || :; fi
  kill -TERM "$daemon_pid" 2>/dev/null || :
  if [ -n "$runner_pid" ]; then wait "$runner_pid" || :; fi
  wait "$daemon_pid" || :
}
trap 'exit 0' INT TERM
trap shutdown EXIT

log "waiting for the inner Docker daemon on $dockerSocket"
i=0
until docker -H "$DOCKER_HOST" info >/dev/null 2>&1; do
  if ! kill -0 "$daemon_pid" 2>/dev/null; then
    log "ERROR: the inner Docker daemon exited before it became ready; see its logs above"
    exit 1
  fi
  i=$((i + 1))
  if [ "$i" -ge 60 ]; then
    log "ERROR: the inner Docker daemon did not become ready; see its logs above"
    exit 1
  fi
  sleep 1
done
log "inner Docker daemon ready"

/usr/local/bin/argo-runner "$@" &
runner_pid=$!
wait "$runner_pid"
