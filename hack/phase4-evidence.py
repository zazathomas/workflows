"""Turn sanitized drill output into provenance and validated measurements."""
import hashlib
import json
import pathlib
import platform
import re
import sys
import time


def digest(paths):
    result = hashlib.sha256()
    for path in sorted(set(paths)):
        if path.is_symlink() or not path.is_file():
            raise ValueError(f"invalid source path {path}")
        result.update(str(path).encode() + b"\0" + hashlib.sha256(path.read_bytes()).digest())
    return result.hexdigest()


def recovery(output):
    values = {}
    for key, value, _unit in re.findall(r"^RECOVERY_METRIC (\w+)=([0-9]+(?:\.[0-9]+)?) unit=(count|s|bytes)$", output, re.M):
        if key in values:
            raise ValueError(f"duplicate measurement: {key}")
        values[key] = float(value)
    total = recovered = 0
    for prefix, expected in (("", 3), ("fleet_", 2)):
        ack = values[prefix + "acknowledged_writes"]
        found = values[prefix + "recovered_writes"]
        if ack != expected or found != ack:
            raise ValueError(f"{prefix}acknowledged {ack}, recovered {found}, expected {expected}")
        total += int(ack)
        recovered += int(found)
    for key in ("stale_lease_fenced", "uncertain_outcomes_visible", "restart_during_execution", "revocation_cleanup", "fleet_revocation_cleanup"):
        if values[key] != 1:
            raise ValueError(key)
    if values['restore_tables_verified'] != 10 or values['backup_bytes'] <= 0:
        raise ValueError('incomplete restore')
    return {"measurements": values, "acknowledged": total, "recovered": recovered, "missing": total-recovered}


def pairs(output, revision):
    rows = re.findall(r'^PASS (server->broker|broker->runner) (?:peer|runner)=([a-f0-9]{40}) broker=([a-f0-9]{40}) ', output, re.M)
    match = re.search(r'previous revision: ([a-f0-9]{40})', output)
    if not match:
        raise ValueError('missing previous revision')
    previous = match[1]
    versions = {revision, previous}
    expected = {(side, a, b) for side in ('server->broker', 'broker->runner') for a in versions for b in versions}
    if len(rows) != 8 or set(rows) != expected:
        raise ValueError('missing or duplicate peer combination')
    routed = re.search(r'^ROUTED_FAILOVER_SECONDS=([0-9.]+)$', output, re.M)
    if not routed or not 0 <= float(routed[1]) <= 60:
        raise ValueError('missing or over-budget routed failover')
    return {'previous': previous, 'routedFailoverSeconds': float(routed[1]),
            'pairs': [{'boundary': s, 'peer': a, 'broker': b} for s, a, b in rows]}


if __name__ == '__main__':
    lane, revision, tree, started, go, postgres = sys.argv[1:]
    output = sys.stdin.read()
    data: dict = recovery(output) if lane == 'recovery' else pairs(output, revision)
    paths = [p for root in ('runner', 'server/runnerfleet', 'pkg/runner') for p in pathlib.Path(root).rglob('*.go')]
    production = [p for p in paths if not p.name.endswith('_test.go')]
    harness = [p for p in paths if p.name.endswith('_test.go')]
    harness.extend(pathlib.Path('hack').glob('phase4-*.*'))
    harness.extend(pathlib.Path('hack/phase4-pairs').glob('*.go'))
    data.update(lane=lane, revision=revision, tree=tree, startedUnix=int(started), finishedUnix=int(time.time()),
                goImage=go, postgresImage=postgres, platform=platform.system()+'/'+platform.machine(),
                subjectSHA256=digest(production + [pathlib.Path('go.mod'),pathlib.Path('go.sum')]), harnessSHA256=digest(harness))
    print(json.dumps(data, sort_keys=True, indent=2))
