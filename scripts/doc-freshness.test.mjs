import { test } from 'node:test';
import assert from 'node:assert/strict';
import { createHash } from 'node:crypto';
import { execFileSync, spawnSync } from 'node:child_process';
import { mkdtempSync, writeFileSync, mkdirSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join, resolve } from 'node:path';

const script = resolve('scripts/doc-freshness.mjs');
test('source history flags changes but ignores unrelated commits', () => {
  const dir = mkdtempSync(join(tmpdir(), 'doc-freshness-'));
  const git = (...args) => execFileSync('git', args, { cwd: dir, encoding: 'utf8', stdio: 'pipe' }).trim();
  const commit = (name) => {
    git('-c', 'user.name=Test', '-c', 'user.email=test@example.invalid', 'commit', '-am', name);
    git('push', 'origin', 'main');
  };
  try {
    git('init', '-b', 'main');
    git('init', '--bare', '-b', 'main', 'origin.git');
    git('remote', 'add', 'origin', join(dir, 'origin.git'));
    mkdirSync(join(dir, 'src'));
    writeFileSync(join(dir, 'src/source.txt'), 'original');
    git('add', 'src'); commit('baseline');
    const sha = git('rev-parse', 'HEAD');
    const tick = String.fromCharCode(96);
    const doc = (line = sha, path = 'src') => '## Nguồn\nĐã kiểm: 2026-12-28 · example/repo@' + line + '\n- notes outside ignored: ' + tick + path + tick + '\n';
    const run = (body = doc()) => {
      writeFileSync(join(dir, 'doc.md'), body);
      return spawnSync(process.execPath, [script, '--repo', dir, join(dir, 'doc.md')], { encoding: 'utf8' });
    };
    writeFileSync(join(dir, 'unrelated.txt'), 'unrelated');
    git('add', 'unrelated.txt'); commit('unrelated');
    assert.equal(run().status, 0);
    writeFileSync(join(dir, 'src/source.txt'), 'changed'); commit('source changed');
    const changed = git('rev-parse', 'HEAD');
    const result = run();
    assert.equal(result.status, 1);
    assert.match(result.stdout, /doc.md.*src.*source changed/);
    assert.ok(result.stdout.includes(changed));
    assert.equal(run(doc(changed)).status, 0);
    assert.equal(run(doc(changed, 'src/')).status, 0);
    assert.equal(run(doc(sha, 'src/')).status, 1);
    assert.match(run(doc('0'.repeat(40))).stdout, /unknown/);
    assert.match(run(doc(changed, 'missing')).stdout, /missing/);
    assert.match(run('## Nguồn\nĐã kiểm: yesterday\n- ' + tick + 'src' + tick).stdout, /malformed/);
    assert.match(run(doc(changed, '../outside')).stdout, /invalid path/);
    assert.match(run('## Nguồn').stdout, /malformed/);
    assert.equal(run(doc(changed) + '## Other\n- ' + tick + 'missing' + tick).status, 0);
    assert.match(run(doc(changed).replace('2026-12-28', '2026-02-30')).stdout, /malformed/);
    assert.match(run(doc(changed).replace('- notes outside ignored:', 'not a bullet:')).stdout, /no source paths/);
    // Literal paths cannot expand into Git pathspecs.
    writeFileSync(join(dir, 'src/[abc].txt'), 'literal');
    git('add', 'src'); commit('literal source');
    const literalSha = git('rev-parse', 'HEAD');
    assert.equal(run(doc(literalSha, 'src/[abc].txt')).status, 0);
    // A feature checkout must not become the freshness target.
    git('checkout', '-b', 'feature');
    writeFileSync(join(dir, 'src/source.txt'), 'feature only'); commit('feature');
    assert.equal(run(doc(literalSha)).status, 0);
    const featureSha = git('rev-parse', 'HEAD');
    const featureDoc = run(doc(featureSha, 'src/source.txt'));
    assert.equal(featureDoc.status, 1, featureDoc.stdout);
    assert.match(featureDoc.stdout, /source changed/);
    assert.ok(featureDoc.stdout.includes(changed));
    // A branch-only commit with identical listed content is still clean.
    assert.equal(run(doc(featureSha, 'src/[abc].txt')).status, 0);
    git('checkout', 'main');
    // Reverted changes still mean the source was edited since review.
    writeFileSync(join(dir, 'src/source.txt'), 'original'); commit('source reverted');
    assert.equal(run(doc()).status, 1);
    git('rm', 'src/source.txt'); commit('source deleted');
    assert.match(run(doc(sha, 'src/source.txt')).stdout, /missing path/);
    // Exercise the external CLI contract with an executable fixture.
    const fake = join(dir, 'cli.mjs');
    writeFileSync(fake, '#!/usr/bin/env node\n' +
      'const args = process.argv.slice(2);\n' +
      'if (args[0] !== "doc" || !args.includes("--output")) process.exit(2);\n' +
      'console.log(JSON.stringify(args[1] === "list" ? {docs:[{id:"doc-id"}]} : ' +
      JSON.stringify({title: 'CLI document', content: doc(literalSha, 'src/[abc].txt')}) + '));\n');
    execFileSync('chmod', ['+x', fake]);
    const fromDocs = (...ids) => spawnSync(process.execPath, [script, '--repo', dir, '--docs', ...ids],
      { encoding: 'utf8', env: {...process.env, MULTICA_CLI_PATH: fake} });
    assert.equal(fromDocs().status, 0);
    assert.equal(fromDocs('doc-id').status, 0);
  } finally { rmSync(dir, { recursive: true, force: true }); }
});

test('weekly check flags changed source receipts but ignores unrelated discussion', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'doc-freshness-'));
  const page = '00000000-0000-4000-8000-000000000001';
  const overview = '00000000-0000-4000-8000-000000000002';
  const source = '00000000-0000-4000-8000-000000000003';
  const anchor = '00000000-0000-4000-8000-000000000004';
  const pull = '00000000-0000-4000-8000-000000000006';
  const pullHead = 'a'.repeat(40);
  const baseline = join(dir, 'baseline.json');
  const fake = join(dir, 'cli.mjs');
  try {
    const sources = [
      { type: 'doc', id: source, alias: 'capability', revision: 2 },
      { type: 'issue', id: 'ZZ-1', alias: 'pixel-status', status: 'in_progress', descriptionRevision: 0 },
      { type: 'releases', id: 'example/private-catalog', alias: 'candidate-build', minimumVersion: '2.0.0', assetSuffix: '.apk', assets: [10] },
      { type: 'releases', id: 'example/private-catalog', alias: 'store-build', minimumVersion: '2.0.0', assetSuffix: '.aab', assets: [] },
      { type: 'comments', id: 'ZZ-1', alias: 'pixel-proof', anchor, pattern: "(?:hosted run:\\s*(?:passed|failed)|(?=[^\\n]*(?:https?://|\\n[ \\t]*(?:bằng chứng|proof)[^\\n]*https?://))(?=[^\\n]*(?:\\bpixel\\b|máy chủ chính thức|\\bcloudflare\\b))(?=[^\\n]*(?:\\bhosted\\b|máy chủ chính thức|\\bcloudflare\\b|\\bcài\\b|\\binstall(?:ed|ation)?\\b))[^\\n]*(?:\\bpassed\\b|\\bfailed\\b|\\bsuccessfully\\b|đã\\s+(?:đạt|cài|chạy|hoàn tất)|cài\\s+(?:thành công|xong)|thất bại|thành công))",
        records: [{ id: anchor, revision: 1 }] },
      { type: 'pull-requests', id: 'ZZ-1', alias: 'outcome-changes', records: [
        { id: pull, state: 'draft', headDigest: createHash('sha256').update(pullHead).digest('hex') },
      ] },
    ];
    const pages = [
      { id: page, title: 'Entrance', owner: 'Editor', checked: '2026-12-30', sources },
      { id: overview, title: 'Build overview', owner: 'Editor', checked: '2026-12-30', sources: [sources[1], sources[4]] },
    ];
    writeFileSync(baseline, JSON.stringify({ pages }));
    writeFileSync(fake, `#!/usr/bin/env node
const [domain, command, action] = process.argv.slice(2);
const change = process.env.FRESHNESS_TEST_CHANGE;
const added = { id: '00000000-0000-4000-8000-000000000005', revision: 1 };
if (change === 'missing' && action === '${source}') {
  console.error('private-cli-diagnostics');
  process.exit(1);
}
const apk = id => ({ id, name: 'fixture.apk', state: 'uploaded' });
const releases = [
  { tag_name: '2.0.0-rc01', assets: [apk(10)] },
  { tag_name: '2.0.0-rc02', assets: change === 'candidate' ? [apk(11)] : [] },
  { tag_name: '2.0.1-rc01', assets: change === 'candidate-patch' ? [apk(13)] : [] },
  { tag_name: '2.1.0-rc01', assets: change === 'candidate-minor' ? [{ ...apk(14), name: 'fixture.aab' }] : [] },
  { tag_name: '1.0.0', assets: [apk(12)] },
];
const response = domain === 'api' && command.endsWith('/pulls/1')
  ? { state: 'open', draft: true, merged: false, head: change === 'pr-head' ? 'b'.repeat(40) : '${pullHead}' }
  : domain === 'api' ? (process.argv.includes('--slurp') ? [releases.slice(0, 2), releases.slice(2)] : releases)
  : domain === 'issue' && command === 'pull-requests' ? { pull_requests: [
    { id: '${pull}', provider: 'github', repo_owner: 'example', repo_name: 'private-catalog', number: 1,
      state: 'draft', snapshot_available: true, mergeable_state: change === 'unrelated' ? 'blocked' : 'clean' },
  ] }
  : domain === 'doc' && command === 'list' ? { docs: [{ id: '${page}' }, { id: '${overview}' }] }
  : domain === 'doc' && action === '${source}' ? { id: action, revision: change === 'doc' ? 3 : 2 }
  : domain === 'doc' ? { id: action, title: 'Fixture', content: change === 'git-baseline'
    ? '## Nguồn\\nĐã kiểm: yesterday\\n- \x60src\x60' : '## Nguồn\\nHuman-readable prose' }
  : command === 'get' ? { identifier: action, status: change === 'status' ? 'done' : 'in_progress', description_revision: 0 }
  : [
    ...(change === 'missing-proof' ? [] : [{ id: '${anchor}', revision: 1, content: 'Temporary install passed.' }]),
    { ...added, content: {
      proof: 'hosted run: passed (private-proof-url)',
      'plain-proof': 'Bản hosted đã đạt trên Pixel. Bằng chứng: https://example.invalid/private-proof',
      'unrelated': 'Lịch họp bàn về Pixel trên máy hosted: https://example.invalid/private-meeting',
    }[change] ?? 'Lunch moved.' },
  ];
console.log(JSON.stringify(response));`);
    execFileSync('chmod', ['+x', fake]);
    const run = (change) => spawnSync(process.execPath, [script, '--docs', '--baseline', baseline], {
      cwd: dir, encoding: 'utf8', env: { ...process.env, MULTICA_CLI_PATH: fake, MULTICA_GH_PATH: fake, FRESHNESS_TEST_CHANGE: change },
    });
    for (const [change, expected, flag] of [
      ['unrelated', 0],
      ['doc', 1, /Entrance \| capability \| source changed/],
      ['status', 1, /Build overview \| pixel-status \| source changed/],
      ['candidate', 1, /Entrance \| candidate-build \| source changed/],
      ['candidate-patch', 1, /Entrance \| candidate-build \| source changed/],
      ['candidate-minor', 1, /Entrance \| store-build \| source changed/],
      ['plain-proof', 1, /Build overview \| pixel-proof \| source changed/],
      ['pr-head', 1, /Entrance \| outcome-changes \| source changed/],
      ['git-baseline', 1, /Entrance .*malformed check line/],
      ['proof', 1, /Build overview \| pixel-proof \| source changed/],
      ['missing', 1, /Entrance \| capability \| source unavailable/],
      ['missing-proof', 1, /Entrance \| pixel-proof \| source unavailable/],
    ]) {
      await t.test(change, () => {
        const result = run(change);
        assert.equal(result.status, expected, result.stdout + result.stderr);
        if (flag) assert.match(result.stdout, flag);
        if (['proof', 'plain-proof', 'status'].includes(change)) assert.match(result.stdout, /FLAG Entrance/);
        assert.doesNotMatch(result.stdout + result.stderr, /ZZ-1|private-/);
      });
    }
    delete sources[0].revision;
    writeFileSync(baseline, JSON.stringify({ pages }));
    assert.match(run('unrelated').stdout, /Entrance \| capability \| malformed baseline/);
  } finally { rmSync(dir, { recursive: true, force: true }); }
});
