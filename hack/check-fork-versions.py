"""Guard released fixtures against a Git base, then run every supported wire suite."""
import argparse
import hashlib
import json
import os
import re
import subprocess
from pathlib import Path

ROOT = Path('hack/fork-contracts')
REGISTRY = ROOT / 'versions.json'
PACKAGES = ['hack/fork-contracts', 'server/parameter', 'server/runaction', 'server/workflow',
            'server/runnerfleet', 'runner/broker', 'pkg/runner/api']


def git(*args):
    return subprocess.check_output(['git', *args])


def versions(raw):
    manifest = json.loads(raw)
    current, supported = manifest['current'], manifest['supported']
    if (type(current) is not int or current < 1 or not supported or
            any(type(v) is not int or v < 1 for v in supported) or
            supported != sorted(set(supported)) or supported[-1] != current):
        raise ValueError('invalid fork contract version registry')
    return current, supported


def check(base=None):
    current, supported = versions(REGISTRY.read_bytes())
    if base:
        if not re.fullmatch('[a-f0-9]{40}', base):
            raise ValueError('expected a full trusted Git SHA')
        tracked = git('ls-tree', '-r', '--name-only', base, '--', str(ROOT)).decode().splitlines()
        # The original seven v1 fixtures predate versions.json.
        old, window = (versions(git('show', f'{base}:{REGISTRY}')) if str(REGISTRY) in tracked
                       else (1, [1]) if str(ROOT / 'baseline/v1.json') in tracked else (0, []))
        for name in tracked:
            path = Path(name)
            if path.suffix != '.json' or path == REGISTRY:
                continue
            if path.is_symlink() or not path.is_file() or path.read_bytes() != git('show', f'{base}:{path}'):
                raise ValueError(f'released fixture changed: {name}; add a new version instead')
        if current not in (old, old + 1) or (old and old not in supported):
            raise ValueError('retain the previous version and advance at most one version')
        if current != old and old and not (ROOT / f'transitions/v{current}.md').is_file():
            raise ValueError('new version requires upgrade and rollback notes')
        for v in set(window) - set(supported):
            if current != old or not (ROOT / f'transitions/retire-v{v}.md').is_file():
                raise ValueError('retire a version in a later release with a retirement record')
    for v in supported:
        fixture_dir = ROOT / f'v{v}'
        manifest = json.loads((ROOT / f'baseline/v{v}.json').read_bytes())
        fixtures = {p.stem: hashlib.sha256(p.read_bytes()).hexdigest() for p in fixture_dir.glob('*.json')}
        if not fixtures or manifest['version'] != v or manifest['fixtures'] != fixtures:
            raise ValueError(f'invalid v{v} inventory or digest')
        if not (ROOT / f'extensions/v{v}.json').is_file():
            raise ValueError(f'missing v{v} extension fixtures')
    return supported


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--base', default=os.environ.get('FORK_CONTRACT_BASE'))
    parser.add_argument('--check-only', action='store_true')
    args = parser.parse_args()
    for version in check(args.base):
        print(f'Checking supported fork contracts v{version}', flush=True)
        if not args.check_only:
            subprocess.run(['go', 'test', '-count=1', '-run', 'ForkContract', *('./'+p for p in PACKAGES)],
                           env=dict(os.environ, FORK_CONTRACT_VERSION=str(version)), check=True)
