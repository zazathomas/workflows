// Run after installing UI dependencies:
//   node --test hack/tests/release-gates.test.js
// Deterministic release-gate simulations: docker and cosign are stubbed, so
// nothing is pushed, pulled or signed.
const assert = require('node:assert/strict');
const {mkdtempSync, mkdirSync, rmSync, writeFileSync, existsSync, readFileSync, appendFileSync} = require('node:fs');
const {spawnSync} = require('node:child_process');
const {tmpdir} = require('node:os');
const path = require('node:path');
const test = require('node:test');

const hack = path.resolve(__dirname, '..');
const image = 'ghcr.io/example/workflows';
const identity = 'https://github.com/example/workflows/.github/workflows/release.yaml@refs/tags/4.1.6';
const issuer = 'https://token.actions.githubusercontent.com';
const hex = char => `sha256:${char.repeat(64)}`;
const amd64 = hex('a');
const arm64 = hex('b');
const index = hex('c');

// One state file drives every stub, so each test describes the simulated
// registry or tool failure it exercises.
const DOCKER = `#!/usr/bin/env bash
state() { jq -r "$1" "$RELEASE_GATE_STATE"; }
hex() { printf '%s' "$1" | sed 's/.*sha256://'; }
log() { printf '%s\n' "$*" >> "$RELEASE_GATE_LOG"; }
[[ -z "$(state '.platform // empty')" ]] || platform=$(state '.platform')
case "$*" in
  'buildx imagetools create --dry-run '*)
    log "$*"
    if [[ -n "$(state '.dryRun // empty')" ]]; then state '.dryRun'
    else jq -n --arg amd "$(hex "$5")" --arg arm "$(hex "$6")" '{manifests: [
      {digest: "sha256:" + $amd, platform: {os: "linux", architecture: "amd64"}},
      {digest: "sha256:" + $arm, platform: {os: "linux", architecture: "arm64"}}]}'
    fi ;;
  'buildx imagetools create --tag '*) log "$*" ;;
  'buildx imagetools inspect '*)
    log "$*"
    [[ -z "$(state '.indexError // empty')" ]] || { echo 'manifest unknown' >&2; exit 1; }
    if [[ -n "$(state '.index // empty')" ]]; then state '.index'
    else jq -n --arg i "$(hex "$index")" --arg amd "$(hex "$amd64")" --arg arm "$(hex "$arm64")" \
      '{digest: "sha256:" + $i, manifests: [
        {digest: "sha256:" + $amd, platform: {os: "linux", architecture: "amd64"}},
        {digest: "sha256:" + $arm, platform: {os: "linux", architecture: "arm64"}}]}'
    fi ;;
  'pull '*) log "$*" ;;
  'image inspect '*)
    if [[ "$*" == *'{{.Os}}/{{.Architecture}}'* ]]; then
      echo "\${platform:-linux/$RELEASE_GATE_ARCH}"
    else
      pulled=$(state '.pulled // empty')
      jq -n --arg p "\${pulled:-$image@$RELEASE_GATE_DIGEST}" '[$p]'
    fi ;;
  'run '*)
    log "$*"
    if [[ "$*" == *'--exit-code 1'* ]]; then exit "$(state '.scanExit // 0')"; fi
    # Resolve the container's /artifacts mount back to the evidence directory.
    out=; while [[ $# -gt 0 ]]; do
      [[ $1 == --output ]] && out=$2
      [[ $1 == *:/artifacts ]] && artifacts=$(printf '%s' "$1" | sed 's#:/artifacts$##')
      shift
    done
    [[ -z $out || -z $artifacts ]] || printf '{"bomFormat":"CycloneDX"}\n' > "$artifacts/$(basename "$out")" ;;
  *) echo "unexpected docker call: $*" >&2; exit 99 ;;
esac
`;

const COSIGN = `#!/usr/bin/env bash
state() { jq -r "$1" "$RELEASE_GATE_STATE"; }
hex() { printf '%s' "$1" | sed 's/.*sha256://'; }
log() { printf '%s\n' "$*" >> "$RELEASE_GATE_LOG"; }
log "$*"
digest=$(hex "\${!#}")
case "$1" in
  sign|attest) exit 0 ;;
  verify)
    subject=$(state '.signatureSubject // empty')
    jq -cn --arg d "$(hex "\${subject:-$digest}")" \
      '[{critical: {image: {"docker-manifest-digest": "sha256:" + $d}}}]' ;;
  verify-attestation)
    subject=$(state ".attestationSubject.$RELEASE_GATE_ARCH // empty")
    type=$(state '.attestationType // "https://cyclonedx.org/bom"')
    stmt=$(jq -cn --arg d "\${subject:-$digest}" --arg t "$type" \
      '{subject: [{digest: {sha256: $d}}], predicateType: $t}')
    jq -cn --arg p "$stmt" '{payload: ($p | @base64), payloadType: "application/vnd.in-toto+json", signatures: []}' ;;
  *) echo "unexpected cosign call: $*" >&2; exit 99 ;;
esac
`;

function fixture(t) {
  const dir = mkdtempSync(path.join(tmpdir(), 'release-gate-'));
  t.after(() => rmSync(dir, {recursive: true, force: true}));
  const bin = path.join(dir, 'bin');
  mkdirSync(bin);
  const log = path.join(dir, 'calls.log');
  const stateFile = path.join(dir, 'state.json');
  writeFileSync(path.join(bin, 'docker'), DOCKER, {mode: 0o755});
  writeFileSync(path.join(bin, 'cosign'), COSIGN, {mode: 0o755});
  writeFileSync(log, '');
  writeFileSync(stateFile, '{}');
  const env = {
    PATH: `${bin}:${process.env.PATH}`,
    RELEASE_GATE_LOG: log,
    RELEASE_GATE_STATE: stateFile,
    RELEASE_GATE_ARCH: 'amd64',
    RELEASE_GATE_DIGEST: amd64,
    // The stubs simulate a registry holding these objects.
    image, index, amd64, arm64
  };
  const run = (script, args, extra = {}) => spawnSync('bash', [path.join(hack, script), ...args], {
    env: {...env, ...extra}, encoding: 'utf8'
  });
  const state = patch => writeFileSync(stateFile, JSON.stringify(patch));
  const calls = () => readFileSync(log, 'utf8').split('\n').filter(Boolean);
  const evidence = path.join(dir, 'artifacts');
  const verify = (arch = 'amd64', digest = amd64) => run('verify-release-image.sh', [
    '--image', image, '--component', 'server', '--arch', arch, '--digest', digest,
    '--identity', identity, '--issuer', issuer, '--evidence-dir', evidence
  ], {RELEASE_GATE_ARCH: arch, RELEASE_GATE_DIGEST: digest});
  const promote = (extraArgs = []) => run('promote-release-index.sh', [
    '--image', image, '--tag', '4.1.6', '--component', 'server',
    '--evidence-dir', evidence, '--identity', identity, '--issuer', issuer, ...extraArgs
  ]);
  const staged = () => {
    for (const [arch, digest] of [['amd64', amd64], ['arm64', arm64]]) {
      const result = verify(arch, digest);
      assert.equal(result.status, 0, `${arch} verification: ${result.stderr}`);
    }
  };
  return {dir, bin, log, state, calls, evidence, run, verify, promote, staged};
}

test('six checks run per digest and only then is the index promoted and signed', t => {
  const f = fixture(t);
  f.staged();
  for (const [arch, digest] of [['amd64', amd64], ['arm64', arm64]]) {
    const record = JSON.parse(readFileSync(path.join(f.evidence, `server-${arch}.json`), 'utf8'));
    assert.deepEqual(
      {platform: record.platform, digest: record.digest, scan: record.scan.result},
      {platform: `linux/${arch}`, digest, scan: 'passed'}
    );
    assert.equal(record.signature.subject, digest);
    assert.equal(record.attestation.subject, digest);
    assert.equal(record.signature.identity, identity);
    assert.equal(record.signature.issuer, issuer);
  }
  const result = f.promote();
  assert.equal(result.status, 0, [result.stderr, result.stdout, ...f.calls()].join('\n'));
  const calls = f.calls();
  const tagged = calls.findIndex(call => call.startsWith('buildx imagetools create --tag '));
  for (const digest of [amd64, arm64]) {
    for (const mark of ['--exit-code 1', '--format cyclonedx', `sign --yes ${image}@${digest}`,
      `attest --yes`, `verify -o json`, 'verify-attestation -o json']) {
      const at = calls.findIndex(call => call.includes(mark) && call.includes(digest));
      assert.ok(at >= 0 && at < tagged, `${mark} for ${digest} precedes promotion`);
    }
  }
  assert.equal(calls.filter(call => call.startsWith('buildx imagetools create --tag ')).length, 1);
  assert.ok(calls.some(call => call.includes('create --dry-run')));
});

test('a failed scan stops verification before signing and blocks promotion', t => {
  const f = fixture(t);
  f.state({scanExit: 1});
  const result = f.verify();
  assert.notEqual(result.status, 0);
  assert.match(result.stderr, /scan exit 1/);
  assert.equal(existsSync(path.join(f.evidence, 'server-amd64.json')), false);
  assert.equal(f.calls().some(call => call.startsWith('sign')), false);
  f.state({});
  assert.equal(f.verify('arm64', arm64).status, 0);
  const blocked = f.promote();
  assert.notEqual(blocked.status, 0);
  assert.match(blocked.stderr, /missing evidence for server\/amd64/);
  assert.equal(f.calls().some(call => call.startsWith('buildx imagetools create --tag ')), false);
});

test('a digest pulled as another platform or by another reference is rejected', t => {
  const f = fixture(t);
  f.state({platform: 'linux/arm64'});
  let result = f.verify();
  assert.notEqual(result.status, 0);
  assert.match(result.stderr, /is linux\/arm64, not linux\/amd64/);
  f.state({pulled: `ghcr.io/example/workflows@${arm64}`});
  result = f.verify();
  assert.notEqual(result.status, 0);
  assert.match(result.stderr, /not pulled by its own digest/);
  f.state({platform: 'linux/amd64'});
  assert.equal(f.verify().status, 0);
  assert.equal(f.calls().filter(call => call.includes('--exit-code 1')).length, 1);
});

test('a verified signature or attestation for another subject is rejected', t => {
  const f = fixture(t);
  f.state({signatureSubject: arm64});
  let result = f.verify();
  assert.notEqual(result.status, 0);
  assert.match(result.stderr, /no verified signature/);
  f.state({attestationSubject: {amd64: arm64.replace('sha256:', '')}});
  result = f.verify();
  assert.notEqual(result.status, 0);
  assert.match(result.stderr, /no verified CycloneDX attestation/);
  f.state({attestationType: 'https://slsa.dev/provenance/v1'});
  result = f.verify();
  assert.notEqual(result.status, 0);
  assert.equal(existsSync(path.join(f.evidence, 'server-amd64.json')), false);
});

test('missing, altered or foreign evidence cannot be promoted', t => {
  const f = fixture(t);
  f.staged();
  const recordPath = path.join(f.evidence, 'server-amd64.json');
  const original = readFileSync(recordPath, 'utf8');
  const rejects = (change, message) => {
    writeFileSync(recordPath, original);
    change();
    const result = f.promote();
    assert.notEqual(result.status, 0, 'promotion must fail');
    assert.match(result.stderr, message);
  };
  rejects(() => rmSync(recordPath), /missing evidence/);
  rejects(() => writeFileSync(recordPath, JSON.stringify({...JSON.parse(original), digest: index})),
    /incomplete or describes another image/);
  rejects(() => writeFileSync(recordPath, JSON.stringify({...JSON.parse(original), platform: 'linux/arm64'})),
    /incomplete or describes another image/);
  rejects(() => writeFileSync(recordPath, JSON.stringify({...JSON.parse(original), component: 'runner'})),
    /incomplete or describes another image/);
  rejects(() => writeFileSync(recordPath, JSON.stringify({
    ...JSON.parse(original),
    scan: {result: 'failed'},
    signature: {...JSON.parse(original).signature, verified: false},
    attestation: {...JSON.parse(original).attestation, verified: false, subject: index}
  })), /incomplete or describes another image/);
  rejects(() => appendFileSync(path.join(f.evidence, 'sbom-server-amd64.cdx.json'), '\n'),
    /SBOM .* is missing or changed/);
  writeFileSync(recordPath, original);
  const foreign = f.promote(['--identity', 'https://github.com/other/workflows/.github/workflows/release.yaml@refs/tags/4.1.6']);
  assert.notEqual(foreign.status, 0);
  assert.match(foreign.stderr, /incomplete or describes another image/);
  assert.equal(f.calls().some(call => call.startsWith('buildx imagetools create --tag ')), false);
});

test('an index with a foreign, missing or swapped platform digest is not promoted or published', t => {
  const f = fixture(t);
  f.staged();
  const entries = digests => ({manifests: digests.map(([digest, architecture]) => ({
    digest, platform: {os: 'linux', architecture}}))});
  const dryRun = manifests => ({dryRun: {schemaVersion: 2, mediaType: 'application/vnd.oci.image.index.v1+json', ...manifests}});
  for (const manifest of [
    entries([[amd64, 'amd64']]),
    entries([[amd64, 'amd64'], [arm64, 'arm64'], [index, 'unknown']]),
    entries([[amd64, 'arm64'], [arm64, 'amd64']]),
    entries([[index, 'amd64'], [arm64, 'arm64']])
  ]) {
    f.state(dryRun(manifest));
    const result = f.promote();
    assert.notEqual(result.status, 0);
    assert.equal(f.calls().some(call => call.startsWith('buildx imagetools create --tag ')), false);
  }
  // The tag no longer holds the verified index once it is created.
  f.state({dryRun: entries([[amd64, 'amd64'], [arm64, 'arm64']]).dryRun,
    index: {digest: index, ...entries([[index, 'amd64'], [arm64, 'arm64']])}});
  const result = f.promote();
  assert.notEqual(result.status, 0);
  assert.equal(result.stdout, '');
  f.state({indexError: true});
  assert.notEqual(f.promote().status, 0);
  f.state({index: {digest: amd64, ...entries([[amd64, 'amd64'], [arm64, 'arm64']])}});
  assert.match(f.promote().stderr, /does not resolve to an index/);
  f.state({index: {manifests: entries([[amd64, 'amd64'], [arm64, 'arm64']]).manifests}});
  assert.notEqual(f.promote().status, 0);
});

test('the server entry point promotes with the same evidence gate', t => {
  const f = fixture(t);
  f.staged();
  const result = f.run('promote-server-index.sh', [image, '4.1.6', f.evidence, identity, issuer]);
  assert.equal(result.status, 0, [result.stderr, result.stdout, ...f.calls()].join('\n'));
  // The server entry point needs the evidence directory and the expected identity.
  assert.notEqual(f.run('promote-server-index.sh', [image, '4.1.6', f.evidence]).status, 0);
  assert.notEqual(f.run('promote-release-index.sh', [
    '--image', image, '--tag', '4.1.6', '--component', 'server', '--evidence-dir', f.evidence
  ]).status, 0);
  assert.notEqual(f.run('promote-release-index.sh', ['--image', image, '--tag', 'bad tag',
    '--component', 'server', '--evidence-dir', f.evidence]).status, 0);
  assert.notEqual(f.verify('amd64', 'sha256:short').status, 0);
});
