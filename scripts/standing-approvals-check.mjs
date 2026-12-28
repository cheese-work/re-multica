// Read-only: node scripts/standing-approvals-check.mjs <doc-id> <owner-member-id>
import { spawnSync } from 'node:child_process';
import { pathToFileURL } from 'node:url';
export const read = (...args) => {
 const r = spawnSync(process.env.MULTICA_CLI_PATH || 'multica', [...args, '--output', 'json'], {encoding:'utf8', maxBuffer:32*1024*1024});
 if(r.error || r.status!==0 || /truncat/i.test(r.stderr)) throw Error(r.error?.message || r.stderr);
 return JSON.parse(r.stdout);
};
const collapseWhitespace = text => (text || '').replace(/\s+/gu,' ').trim();
export function checkLine(line, member, comment) {
 const parts = line.split(' · ');
 if (parts.length !== 3) throw Error('Expected quote · date · comment link');
 const [quote,date,link] = parts;
 if (!quote.trim() || !/^\d{4}-\d{2}-\d{2}$/.test(date) || !link.includes('#comment-'+comment.id)) throw Error('Invalid source');
 const text = (quote+' '+(comment.content || '')).normalize('NFD').replace(/\p{M}/gu,'').toLowerCase();
 if (/permission|access|secret|token|password|credential|api.?key|spend|budget|payment|cost|irreversible|migration|\bhold\b|quyen|bi mat|chi tieu|chi phi|ngan sach|kinh phi|thanh toan|khong.*(dao|hoan).*tac|di (tru|doi)|giu lai|tam dung|mat khau|khoa bi mat/.test(text)) throw Error('Excluded approval');
 if (comment.author_type !== 'member' || comment.author_id !== member || /mcp|token/i.test(comment.actor_source || '') || collapseWhitespace(comment.content) !== collapseWhitespace(quote)) throw Error('Not an owner-authored quote');
 if (comment.created_at.slice(0,10) !== date) throw Error('Source date differs (UTC)');
 return true;
}
export function checkDoc(content, member, reader=read) {
 let count=0;
 for (const line of content.split('\n').filter(x=>x.trim() && !x.startsWith('#'))) {
  const link=line.split(' · ')[2] || '';
  const match=link.match(/\/issues\/([^/#?]+)#comment-([0-9a-f-]{36})/i);
  if (!match) throw Error('Expected issue comment URL');
  const comments=reader('issue','comment','list',match[1],'--thread',match[2],'--tail','30','--compact');
  const source=comments.find(c=>c.id===match[2]);
  if (!source) throw Error('Source comment unavailable');
  checkLine(line,member,source); count++;
 }
 return count;
}
if (process.argv[1] && import.meta.url===pathToFileURL(process.argv[1]).href) {
 const [, ,doc,member]=process.argv;
 if (!doc || !member) throw Error('Usage: standing-approvals-check.mjs <doc-id> <owner-member-id>');
 console.log(JSON.stringify({verified:checkDoc(read('doc','get',doc).content,member)}));
}
