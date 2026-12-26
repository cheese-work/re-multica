import { test } from 'node:test';
import { execFileSync } from 'node:child_process';
test('issue estimates reject future information and score matured outcomes', () => {
  execFileSync('python3', ['scripts/issue-estimate.test.py'], { stdio: 'pipe' });
});
