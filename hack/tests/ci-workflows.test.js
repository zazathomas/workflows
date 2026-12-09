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
    assert.deepEqual(Object.keys(ci.on).sort(), ['pull_request', 'push', 'schedule']);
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
    assert.deepEqual(publishBuilds.map(step => step.with.file), [undefined, 'Dockerfile.runner', 'Dockerfile.runner-broker']);
    for (const build of publishBuilds) {
        assert.equal(build.with.platforms, 'linux/amd64,linux/arm64');
        assert.equal(build.with.push, true);
        assert.match(build.with.tags, /\$\{\{ github\.ref_name \}\}/);
    }
    assert.match(commands(publish), /cosign sign --yes/);
});

test('one contract job still fetches and checks every registered release', () => {
    const contract = compatibility.jobs.contract;
    assert.equal(contract.strategy, undefined);
    assert.equal(contract.if, "github.event_name != 'workflow_call' || inputs.contract");
    assert.match(commands(contract), /^make upstream-versions$/m);
    assert.match(commands(contract), /^make upstream-contract$/m);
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
    assert.equal(runnerBuilds.length, 2);
    const compatibilityRunnerBuild = runnerBuilds.find(step =>
        step.with.tags === 'workflows-runner:compatibility');
    assert.match(compatibilityRunnerBuild.with['cache-to'], /github\.event_name != 'pull_request'/);
    const prImageBuild = actionSteps(ci.jobs.image, 'docker/build-push-action')[0];
    assert.match(prImageBuild.with['cache-to'], /github\.event_name != 'pull_request'/);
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
    assert.match(commands(ci.jobs.server), /TestAPIFixturesExist/);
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
    assert.match(commands(ci.jobs.image), /fs --scanners vuln --include-dev-deps/);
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
    assert.match(commands(ui), /^yarn --cwd ui test --maxWorkers=2$/m);
    assert.match(commands(ui), /^yarn --cwd ui lint$/m);
    assert.doesNotMatch(commands(ui), /playwright install/);

    assert.equal(uiE2e.container.image, `mcr.microsoft.com/playwright:v${version}`);
    assert.equal(uiE2e.env.PLAYWRIGHT_SKIP_BROWSER_DOWNLOAD, '1');
    assert.equal(actionSteps(uiE2e, 'actions/setup-node')[0].with['node-version'], '24');
    assert.match(commands(uiE2e), /^yarn --cwd ui playwright test -c playwright\.mock\.config\.ts$/m);
    assert.doesNotMatch(commands(uiE2e), /playwright install/);
    assert.match(commands(uiE2e), /assert\.equal\(pkg\.version, image\.driverVersion/);
});

test('release validates its tag before compatibility and keeps architecture caches', () => {
    assert.deepEqual(dependencies(release.jobs.compatibility), ['guard']);
    assert.equal(release.jobs.compatibility.with.scope, 'full');
    assert.deepEqual(dependencies(release.jobs.release), ['compatibility', 'guard']);
    assert.deepEqual(dependencies(release.jobs['runner-image']), ['compatibility', 'guard']);
    const broker = release.jobs['runner-broker-image'];
    assert.deepEqual(dependencies(broker), ['compatibility', 'guard']);
    const brokerBuild = broker.steps.find(step => step.id === 'publish-broker');
    assert.equal(brokerBuild.with.file, 'Dockerfile.runner-broker');
    assert.equal(brokerBuild.with.platforms, 'linux/amd64,linux/arm64');
    assert.equal(brokerBuild.with.push, true);
    assert.match(brokerBuild.with.tags, /\$\{\{ steps\.meta\.outputs\.image \}\}:\$\{\{ github\.ref_name \}\}/);
    assert.match(commands(broker), /cosign sign --yes/);
    for (const arch of ['amd64', 'arm64']) {
        const build = release.jobs.release.steps.find(step => step.id === arch);
        assert.equal(build.with['cache-from'].trim(),
            `type=gha,scope=server-image-${arch}\ntype=gha,scope=server-image`);
        assert.equal(build.with['cache-to'], `type=gha,mode=max,scope=server-image-${arch}`);
        assert.match(build.with['build-args'], /VERSION=\$\{\{ github.ref_name \}\}/);
    }
    assert.match(commands(release.jobs.release), /for arch in amd64 arm64/);
    assert.match(commands(release.jobs.release), /--severity HIGH,CRITICAL --exit-code 1/);
    assert.match(commands(release.jobs.release), /\$RUNNER_TEMP\/trivy-cache:\/root\/\.cache/);
    assert.match(commands(release.jobs.release), /cosign attest/);
    assert.match(commands(release.jobs['runner-image']), /\$RUNNER_TEMP\/trivy-cache:\/root\/\.cache/);
    assert.match(commands(release.jobs['runner-image']), /cosign attest/);
});
