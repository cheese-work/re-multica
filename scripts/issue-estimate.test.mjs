import { test } from 'node:test';
import { execFileSync } from 'node:child_process';
test('issue estimates reject future information and score matured outcomes', () => {
  execFileSync('python3', ['scripts/issue-estimate.test.py'], { stdio: 'pipe' });
});

test('scheduled estimates select started and unscored issues safely', () => {
  execFileSync('python3', ['scripts/issue-estimate-batch.test.py'], { stdio: 'pipe' });
});
