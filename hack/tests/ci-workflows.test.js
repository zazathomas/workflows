// Run after installing UI dependencies: node --test hack/tests/ci-workflows.test.js
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');
const yaml = require('../../ui/node_modules/yaml');

const root = path.resolve(__dirname, '../..');
const workflow = name => yaml.parse(fs.readFileSync(path.join(root, '.github/workflows', name), 'utf8'));
const ci = workflow('ci-build.yaml');
const compatibility = workflow('compatibility.yaml');
const release = workflow('release.yaml');
const actionSteps = (job, action) => (job.steps || []).filter(step => step.uses?.startsWith(`${action}@`));
const commands = job => job.steps.filter(step => step.run).map(step => step.run).join('\n');
const dependencies = job => [job.needs || []].flat().sort();
const clusterCondition = "github.event_name != 'pull_request' && inputs.scope != 'contract'";

// These checks exercise workflow wiring that actionlint cannot validate:
// artifact producer/consumer identity, retained test commands, and event scope.
test('one CI invocation owns change filtering, contracts, runner checks, and main-branch clusters', () => {
    assert.deepEqual(Object.keys(ci.on).sort(), ['pull_request', 'push']);
    assert.deepEqual(ci.on.push.branches, ['main']);
    assert.ok(ci.jobs.changes);
    assert.deepEqual(Object.keys(ci.jobs.changes.outputs).sort(), ['contract', 'image', 'runner', 'server', 'ui']);
    assert.equal(ci.jobs.compatibility.uses, './.github/workflows/compatibility.yaml');
    assert.equal(ci.jobs.compatibility.with.contract, "${{ needs.changes.outputs.contract == 'true' }}");
    assert.equal(ci.jobs.compatibility.with['runner-tests'], "${{ needs.changes.outputs.runner == 'true' }}");
    assert.equal(ci.jobs.compatibility.with.scope, "${{ github.event_name == 'push' && 'full' || 'contract' }}");
    assert.equal(compatibility.on.pull_request, undefined);
    assert.equal(compatibility.on.push, undefined);
    assert.deepEqual(compatibility.on.schedule, [{cron: '45 3 * * 0'}]);
    assert.deepEqual(compatibility.on.workflow_dispatch.inputs.scope.options, ['full', 'contract']);
    assert.equal(compatibility.on.workflow_dispatch.inputs.scope.default, 'full');
    assert.equal(compatibility.on.workflow_call.inputs.scope.default, 'full');
    assert.equal(compatibility.on.workflow_call.inputs.contract.default, true);
    assert.equal(compatibility.on.workflow_call.inputs['runner-tests'].default, false);
    assert.equal(compatibility.on.workflow_call.inputs['pair-tests'].default, false);
    // Called workflows inherit github.workflow; distinct prefixes avoid
    // cancelling the caller when compatibility starts.
    assert.notEqual(compatibility.concurrency.group, ci.concurrency.group);
    assert.notEqual(compatibility.concurrency.group, release.concurrency.group);
    // Single required check aggregates every conditional job.
    assert.deepEqual(dependencies(ci.jobs['ci-gate']), ['changes', 'compatibility', 'image', 'server', 'ui', 'ui-e2e']);
    assert.equal(ci.jobs['ci-gate'].if, 'always()');
    const publish = ci.jobs['publish-main-images'];
    assert.deepEqual(dependencies(publish), ['ci-gate']);
    assert.equal(publish.if, "github.event_name == 'push' && github.ref == 'refs/heads/main'");
    const publishBuilds = actionSteps(publish, 'docker/build-push-action');
    assert.equal(publishBuilds.length, 1);
    assert.deepEqual(
        publish.strategy.matrix.include.map(item => item.file),
        ['Dockerfile', 'Dockerfile.runner', 'Dockerfile.runner-broker']
    );
    assert.equal(publishBuilds[0].with.platforms, 'linux/amd64,linux/arm64');
    assert.equal(publishBuilds[0].with.push, true);
    assert.match(publishBuilds[0].with.tags, /\$\{\{ github\.ref_name \}\}/);
    assert.match(commands(publish), /cosign sign --yes/);
});

test('one contract job still fetches and checks every registered release', () => {
    const contract = compatibility.jobs.contract;
    assert.equal(contract.strategy, undefined);
    assert.equal(contract.if, "github.event_name != 'workflow_call' || inputs.contract");
    assert.match(commands(contract), /^make upstream-versions$/m);
    assert.match(commands(contract), /^make upstream-contract$/m);
});

test('fork-only changes reach the pair gate without requesting upstream contracts', () => {
    // A server-only change still calls the reusable workflow, otherwise the
    // pair lane would be skipped together with the contract job.
    assert.match(ci.jobs.compatibility.if, /needs\.changes\.outputs\.server == 'true'/);
    assert.equal(ci.jobs.compatibility.with['pair-tests'],
        "${{ needs.changes.outputs.server == 'true' || needs.changes.outputs.runner == 'true' }}");
    assert.equal(ci.jobs.compatibility.with.contract, "${{ needs.changes.outputs.contract == 'true' }}");
    assert.equal(ci.jobs.compatibility.with['runner-tests'], "${{ needs.changes.outputs.runner == 'true' }}");
    // The aggregate required check consumes the called workflow, so a failing
    // pair lane blocks a server-only change even when contract is skipped.
    assert.ok(dependencies(ci.jobs['ci-gate']).includes('compatibility'));
    const gate = ci.jobs['ci-gate'].steps[0];
    assert.equal(gate.env.COMPAT_RESULT, '${{ needs.compatibility.result }}');
    assert.match(gate.run, /"compatibility:\$COMPAT_RESULT"/);
});

test('pair harness keeps the pinned fork history and recovery runs on schedule and dispatch', () => {
    const pairs = compatibility.jobs.pairs;
    assert.deepEqual(dependencies(pairs), []);
    assert.equal(pairs.if,
        "inputs.pair-tests || (github.event_name != 'pull_request' && inputs.scope != 'contract')");
    assert.equal(pairs['timeout-minutes'], 45);
    const pairCheckouts = actionSteps(pairs, 'actions/checkout');
    assert.equal(pairCheckouts.length, 1);
    // hack/phase4-pairs.sh archives the pinned previous fork commit.
    assert.equal(pairCheckouts[0].with['fetch-depth'], 0);
    assert.match(commands(pairs), /^sh hack\/phase4-pairs\.sh$/m);

    const recovery = compatibility.jobs.recovery;
    assert.deepEqual(dependencies(recovery), []);
    assert.equal(recovery.if,
        "(github.event_name == 'pull_request' && inputs.pair-tests) || github.event_name == 'schedule' || github.event_name == 'workflow_dispatch'");
    assert.equal(recovery['timeout-minutes'], 45);
    const contracts = ci.jobs.server.steps.find(step => step.run?.includes('make fork-contract'));
    assert.match(contracts.env.FORK_CONTRACT_BASE, /github.event.pull_request.base.sha/);
    assert.equal(actionSteps(ci.jobs.server, 'actions/checkout')[0].with['fetch-depth'], 0);
    for (const lane of ['pairs', 'recovery']) {
        const evidence = actionSteps(compatibility.jobs[lane], 'actions/upload-artifact');
        assert.equal(evidence.length, 1);
        assert.equal(evidence[0].with.path, 'dist/phase4/' + lane + '.json');
        assert.equal(evidence[0].with['if-no-files-found'], 'error');
    }
    const recoveryCheckouts = actionSteps(recovery, 'actions/checkout');
    assert.equal(recoveryCheckouts.length, 1);
    // The drill builds from the working tree, so it needs no extra history.
    assert.equal((recoveryCheckouts[0].with || {})['fetch-depth'], undefined);
    assert.match(commands(recovery), /^sh hack\/phase4-recovery\.sh$/m);

    // A harness failure fails the run: no step may swallow its exit status.
    for (const job of [pairs, recovery]) {
        assert.equal(job['continue-on-error'], undefined);
        assert.ok(job.steps.every(step => step['continue-on-error'] === undefined));
        assert.ok(job.steps.every(step => !String(step.run || '').includes('|| true')));
    }
});

test('each image has one producer, gzip artifacts are not recompressed, and PRs do not write build cache', () => {
    const expected = {
        'server-image': ['workflows-image', 'Dockerfile'],
        'runner-image': ['workflows-runner-image', 'Dockerfile.runner'],
        'broker-image': ['workflows-runner-broker-image', 'Dockerfile.runner-broker']
    };
    for (const [jobName, [artifact, dockerfile]] of Object.entries(expected)) {
        const job = compatibility.jobs[jobName];
        // Image builders must not wait for the registry job.
        assert.deepEqual(dependencies(job), []);
        const builds = actionSteps(job, 'docker/build-push-action');
        assert.equal(builds.length, 1);
        assert.equal(builds[0].with.file || 'Dockerfile', dockerfile);
        assert.equal(builds[0].with.platforms, 'linux/amd64');
        const uploads = actionSteps(job, 'actions/upload-artifact');
        assert.equal(uploads.length, 1);
        assert.equal(uploads[0].with.name, artifact);
        assert.equal(uploads[0].with.path, `${artifact}.tar.gz`);
        assert.equal(uploads[0].with['compression-level'], 0);
        assert.equal(uploads[0].with['if-no-files-found'], 'error');
    }
    const runnerBuilds = [...Object.values(ci.jobs), ...Object.values(compatibility.jobs)]
        .flatMap(job => actionSteps(job, 'docker/build-push-action'))
        .filter(step => step.with.file === 'Dockerfile.runner');
    assert.equal(runnerBuilds.length, 1);
    const compatibilityRunnerBuild = runnerBuilds[0];
    assert.match(compatibilityRunnerBuild.with['cache-to'], /github\.event_name != 'pull_request'/);
    const prImageBuild = actionSteps(ci.jobs.image, 'docker/build-push-action')[0];
    assert.equal(prImageBuild.with['cache-to'], undefined);
});

test('runner tests run directly on the built runner image and conformance reuses that artifact', () => {
    assert.equal(compatibility.jobs.runner, undefined);
    const runnerImage = compatibility.jobs['runner-image'];
    const exportStep = runnerImage.steps.find(step => step.name === 'Export the shared runner image');
    const uploadStep = actionSteps(runnerImage, 'actions/upload-artifact')[0];
    assert.equal(exportStep.if, clusterCondition);
    assert.equal(uploadStep.if, clusterCondition);

    const conformance = compatibility.jobs['runner-conformance'];
    assert.ok(dependencies(conformance).includes('runner-image'));
    const downloads = actionSteps(conformance, 'actions/download-artifact')
        .filter(step => step.with.name === 'workflows-runner-image');
    assert.equal(downloads.length, 1);
    assert.equal(downloads[0].with['run-id'], undefined);
    assert.match(commands(conformance), /docker load < workflows-runner-image\.tar\.gz/);
    assert.match(commands(conformance), /workflows-runner:compatibility/);
});

test('cluster suites wait only for the images they actually consume', () => {
    assert.equal(compatibility.jobs.registry.if, clusterCondition);
    assert.deepEqual(dependencies(compatibility.jobs.conformance), ['registry', 'server-image']);
    assert.deepEqual(dependencies(compatibility.jobs['runner-conformance']), ['broker-image', 'registry', 'runner-image']);
    for (const jobName of ['conformance', 'runner-conformance']) {
        const job = compatibility.jobs[jobName];
        assert.equal(job.if, clusterCondition);
        assert.equal(job.strategy['fail-fast'], false);
        assert.equal(job.strategy.matrix.version, '${{ fromJSON(needs.registry.outputs.cluster_versions) }}');
    }
    for (const jobName of ['server-image', 'broker-image']) {
        assert.equal(compatibility.jobs[jobName].if, clusterCondition);
    }
    assert.equal(compatibility.jobs['runner-image'].if, `inputs.runner-tests || (${clusterCondition})`);
});

test('Go, database, runner integration, and security checks remain enabled', () => {
    assert.match(commands(ci.jobs.server), /^go test -p 4 \.\/\.\.\.$/m);
    assert.ok(ci.jobs.server.services['broker-postgres']);
    const goTest = ci.jobs.server.steps.find(step => step.name === 'Test every Go package');
    assert.equal(goTest.env.BROKER_TEST_DATABASE_URL,
        "postgres://broker:broker-ci-only@127.0.0.1:${{ job.services.broker-postgres.ports['5432'] }}/broker?sslmode=disable");
    const runnerImage = compatibility.jobs['runner-image'];
    const runnerIntegration = compatibility.jobs['runner-integration'];
    assert.deepEqual(dependencies(runnerIntegration), []);
    assert.equal(runnerIntegration.if, 'inputs.runner-tests');
    assert.equal(actionSteps(runnerIntegration, 'actions/setup-go').length, 1);
    assert.match(commands(runnerImage), /hack\/test-runner-dind\.sh workflows-runner:compatibility/);
    assert.match(commands(runnerIntegration), /RUNNER_DOCKER_INTEGRATION=1/);
    assert.match(commands(runnerIntegration), /-count=1/);
    const integrationArgs = commands(runnerIntegration).replace(/\\\n/g, ' ').match(/\bgo test\b[^\n]*/)?.[0].trim().split(/\s+/) || [];
    assert.ok(integrationArgs.includes('-run'));
    assert.equal(integrationArgs[integrationArgs.indexOf('-run') + 1], 'TestIntegration');
    assert.ok(integrationArgs.includes('./runner/'));
    assert.ok(integrationArgs.includes('./cmd/argo-runner/commands'));
    assert.match(commands(compatibility.jobs['server-image']), /fs --scanners vuln --include-dev-deps/);
    assert.match(commands(ci.jobs.image), /image --image-src docker --scanners vuln/);
    assert.match(commands(ci.jobs.image), /\$RUNNER_TEMP\/trivy-cache:\/root\/\.cache/);
});

test('UI unit/lint and Playwright browser tests run in parallel with matching container version', () => {
    const lock = fs.readFileSync(path.join(root, 'ui/yarn.lock'), 'utf8');
    const version = lock.match(/^"@playwright\/test@[^"\n]+":\n  version "([^"\n]+)"/m)?.[1];
    assert.ok(version);
    const ui = ci.jobs.ui;
    const uiE2e = ci.jobs['ui-e2e'];
    assert.equal(ui.container, undefined);
    assert.equal(ui.env.PLAYWRIGHT_SKIP_BROWSER_DOWNLOAD, '1');
    assert.equal(actionSteps(ui, 'actions/setup-node')[0].with['node-version'], '24');
    assert.match(commands(ui), /^yarn --cwd ui test --maxWorkers=4$/m);
    assert.match(commands(ui), /^yarn --cwd ui lint$/m);
    assert.doesNotMatch(commands(ui), /playwright install/);

    assert.equal(uiE2e.container.image, `mcr.microsoft.com/playwright:v${version}`);
    assert.equal(uiE2e.env.PLAYWRIGHT_SKIP_BROWSER_DOWNLOAD, '1');
    assert.equal(actionSteps(uiE2e, 'actions/setup-node')[0].with['node-version'], '24');
    assert.match(commands(uiE2e), /^yarn --cwd ui playwright test -c playwright\.mock\.config\.ts$/m);
    assert.doesNotMatch(commands(uiE2e), /playwright install/);
    assert.match(commands(uiE2e), /assert\.equal\(pkg\.version, image\.driverVersion/);
});

test('baseline CI matches both reference architectures and rejects incompatible comparisons', () => {
    const job = workflow('phase1-baseline.yaml').jobs.baseline;
    for (const profile of ['smoke', 'full']) {
        const ref = JSON.parse(fs.readFileSync(path.join(root, 'hack/phase2-baseline/results', profile, 'server-workflow.json'), 'utf8'));
        assert.equal(ref.environment.platform, 'linux/arm64');
        const compact = ref.workloads.filter(w => w.dimensions.fields?.startsWith('compact'));
        assert.ok(compact.length >= 3);
        for (const page of compact) {
            for (const [name, expected] of Object.entries({projection_reads: 1, full_row_reads: 0, offload_rows_decoded: 0})) {
                assert.equal(page.metrics.find(metric => metric.name === name).all.mean, expected);
            }
        }
    }
    assert.equal(job['runs-on'], 'ubuntu-24.04-arm');
    assert.ok(commands(job).includes('hack/phase2-baseline/results/'));
    assert.match(commands(job), /--require-comparable/);
});

test('release validates its tag before compatibility and stages every component the same way', () => {
    assert.deepEqual(dependencies(release.jobs.compatibility), ['guard']);
    assert.equal(release.jobs.compatibility.with.scope, 'full');
    // One matrix job replaces the three divergent release jobs.
    assert.deepEqual(Object.keys(release.jobs).sort(), ['compatibility', 'guard', 'image']);
    const job = release.jobs.image;
    assert.deepEqual(dependencies(job), ['compatibility', 'guard']);
    assert.equal(job.environment, 'production');
    assert.equal(job.strategy['fail-fast'], false);
    assert.deepEqual(job.strategy.matrix.include.map(item => [item.component, item.file, item.target, item.suffix, item.cache_scope]), [
        ['server', 'Dockerfile', 'server', '', 'server-image'],
        ['runner', 'Dockerfile.runner', '', '-runner', 'runner-image'],
        ['broker', 'Dockerfile.runner-broker', '', '-runner-broker', 'runner-broker-image']
    ]);
    const builds = actionSteps(job, 'docker/build-push-action');
    assert.equal(builds.length, 2);
    assert.deepEqual(job.steps.filter(step => step.id === 'amd64' || step.id === 'arm64').map(step => step.id), ['amd64', 'arm64']);
    for (const build of builds) {
        assert.equal(build.with.file, '${{ matrix.file }}');
        assert.equal(build.with.platforms, `linux/${build.id}`);
        // Untagged staging digests only; no attestation manifests join the index.
        assert.equal(build.with.provenance, false);
        assert.equal(build.with.sbom, false);
        assert.match(build.with.outputs, /push-by-digest=true,name-canonical=true,push=true/);
        assert.match(build.with['build-args'], /VERSION=\$\{\{ github\.ref_name \}\}/);
        assert.match(build.with['build-args'], /GIT_TREE_STATE=clean/);
        assert.match(build.with['build-args'], /BUILD_DATE=\$\{\{ steps\.meta\.outputs\.date \}\}/);
        const scope = build.id === 'amd64' ? '${{ matrix.cache_scope }}-amd64' : '${{ matrix.cache_scope }}-arm64';
        assert.equal(build.with['cache-from'].trim(), `type=gha,scope=${scope}\ntype=gha,scope=\${{ matrix.cache_scope }}`);
        assert.equal(build.with['cache-to'], `type=gha,mode=max,scope=${scope}`);
    }
    const run = commands(job);
    assert.match(run, /image=ghcr\.io\/\$\{REPOSITORY,,\}\$\{SUFFIX\}/);
    // Each architecture is verified before the index is created or signed.
    assert.match(run, /for arch in amd64 arm64/);
    // Each architecture maps to its own build output; no indirect expansion.
    assert.match(run, /amd64\) digest=\$AMD64 ;;\n\s+arm64\) digest=\$ARM64 ;;/);
    assert.doesNotMatch(run, /\$\{!/);
    assert.match(run, /hack\/verify-release-image\.sh --image "\$IMAGE" \\[\s\S]*--digest "\$digest"/);
    assert.match(run, /--scanner-cache "\$RUNNER_TEMP\/trivy-cache"/);
    assert.doesNotMatch(run, /cosign sign/);
    const uploads = actionSteps(job, 'actions/upload-artifact');
    assert.equal(uploads.length, 1);
    assert.equal(uploads[0].with.name, 'release-evidence-${{ matrix.component }}');
    assert.equal(uploads[0].with['if-no-files-found'], 'error');
    const promote = job.steps.find(step => step.name === 'Promote and sign the verified index');
    const order = [
        job.steps.indexOf(job.steps.find(step => step.name === 'Scan, sign and attest the exact platform digests')),
        job.steps.indexOf(uploads[0]),
        job.steps.indexOf(promote)
    ];
    assert.deepEqual(order, [...order].sort());
    assert.match(promote.run, /hack\/promote-release-index\.sh --image "\$IMAGE"/);
    assert.match(promote.run, /--component "\$COMPONENT" --evidence-dir artifacts/);
    assert.match(promote.run, /--identity "\$identity"/);
    assert.doesNotMatch(promote.run, /steps\.(amd64|arm64)\.outputs/);

    // The scan and signing gates live in one script for every component.
    const gate = fs.readFileSync(path.join(root, 'hack/verify-release-image.sh'), 'utf8');
    assert.match(gate, /aquasec\/trivy:0\.67\.2@sha256:\\\ne2b22eac[0-9a-f]{56}/);
    assert.match(gate, /--severity HIGH,CRITICAL --exit-code 1 "\$target"/);
    assert.match(gate, /--format cyclonedx/);
    assert.match(gate, /cosign verify -o json \\[\s\S]*--certificate-identity "\$identity" --certificate-oidc-issuer "\$issuer"/);
    assert.match(gate, /cosign verify-attestation -o json --type cyclonedx/);
    const promotion = fs.readFileSync(path.join(root, 'hack/promote-release-index.sh'), 'utf8');
    assert.doesNotMatch(promotion, /--digest/);
    assert.match(promotion, /\.scan\.result == "passed"/);
    assert.match(promotion, /\.signature\.subject == \.digest and \.attestation\.subject == \.digest/);
    assert.match(promotion, /create --dry-run/);
    assert.match(promotion, /cosign sign --yes/);
    assert.match(promotion, /cosign verify --certificate-identity/);
    assert.match(promotion, /\.manifests \| length == 2/);
    assert.match(run, /docker run --rm --entrypoint argo-runner "\$IMAGE\@\$AMD64" version/);
});
