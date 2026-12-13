"""Negative gates for recovery evidence and released wire compatibility."""

import hashlib
import json
import os
import runpy
import subprocess
import tempfile
import unittest
from pathlib import Path

HERE = Path(__file__).resolve().parents[1]
check_versions = runpy.run_path(str(HERE / 'check-fork-versions.py'))['check']
recovery = runpy.run_path(str(HERE / 'phase4-evidence.py'))['recovery']


class ContractHistoryTest(unittest.TestCase):
    def setUp(self):
        work = tempfile.TemporaryDirectory()
        self.addCleanup(work.cleanup)
        self.addCleanup(os.chdir, Path.cwd())
        os.chdir(work.name)
        self.root = Path('hack/fork-contracts')
        for directory in ('baseline', 'extensions', 'transitions'):
            (self.root / directory).mkdir(parents=True)
        self.write_version(1)
        self.git('init', '-q')
        self.git('add', '.')
        self.git('-c', 'user.name=test', '-c', 'user.email=test@example.com', 'commit', '-qm', 'baseline')
        self.base = self.git('rev-parse', 'HEAD').strip()

    def git(self, *args):
        return subprocess.check_output(['git', *args], text=True)

    def write_version(self, v, field='allowedHosts'):
        directory = self.root / f'v{v}'
        directory.mkdir(exist_ok=True)
        raw = json.dumps({'version': v, 'field': field}).encode()
        (directory / 'policy.json').write_bytes(raw)
        (self.root / f'baseline/v{v}.json').write_text(json.dumps({
            'version': v, 'fixtures': {'policy': hashlib.sha256(raw).hexdigest()}}))
        (self.root / f'extensions/v{v}.json').write_text('{}')
        (self.root / 'versions.json').write_text(json.dumps({'current': v, 'supported': list(range(1, v+1))}))

    def test_rehash_does_not_authorize_in_place_change(self):
        self.assertEqual(check_versions(self.base), [1])
        self.write_version(1, 'renamedHosts')
        with self.assertRaisesRegex(ValueError, 'released fixture changed'):
            check_versions(self.base)

    def test_transition_requires_notes_and_both_versions(self):
        self.write_version(2)
        with self.assertRaisesRegex(ValueError, 'upgrade and rollback'):
            check_versions(self.base)
        (self.root / 'transitions/v2.md').write_text('Upgrade and rollback instructions')
        self.assertEqual(check_versions(self.base), [1, 2])
        (self.root / 'versions.json').write_text('{"current":2,"supported":[2]}')
        with self.assertRaisesRegex(ValueError, 'retain the previous version'):
            check_versions(self.base)


class RecoveryEvidenceTest(unittest.TestCase):
    def test_missing_and_lost_writes_fail(self):
        measures = {'acknowledged_writes': 3, 'recovered_writes': 3,
                    'fleet_acknowledged_writes': 2, 'fleet_recovered_writes': 2,
                    'stale_lease_fenced': 1, 'uncertain_outcomes_visible': 1,
                    'restart_during_execution': 1, 'revocation_cleanup': 1,
                    'fleet_revocation_cleanup': 1, 'restore_tables_verified': 10, 'backup_bytes': 500}

        def report():
            return recovery('\n'.join(f'RECOVERY_METRIC {k}={v} unit=count' for k, v in measures.items()))

        self.assertEqual(report()['missing'], 0)
        measures['recovered_writes'] -= 1
        with self.assertRaises(ValueError):
            report()
        del measures['recovered_writes']
        with self.assertRaises(KeyError):
            report()
