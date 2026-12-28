import { test } from 'node:test';
import assert from 'node:assert/strict';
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
