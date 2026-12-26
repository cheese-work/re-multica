import {test} from 'node:test';
import assert from 'node:assert/strict';
import {checkLine} from './standing-approvals-check.mjs';
const source={id:'abc',author_type:'member',author_id:'owner',content:'Proceed with review',created_at:'2026-12-25T01:00:00Z'};
const line=q=>`${q} · 2026-12-25 · https://example.test/issues/TEST-1#comment-abc`;
test('owner quote, exact date and origin required',()=>{
 assert.equal(checkLine(line(source.content),'owner',source),true);
 assert.throws(()=>checkLine(line(source.content),'owner',{...source,content:'Grant permissions. '+source.content}));
 for(const patch of [{author_type:'agent'},{author_id:'other'},{actor_source:'mcp'},{actor_source:'token'},{content:'Other'},{created_at:'2026-12-24'}]) assert.throws(()=>checkLine(line(source.content),'owner',{...source,...patch}));
});
test('excluded grants in English and Vietnamese',()=>{
 for(const q of ['permissions','secret','spend','irreversible migration','hold','cấp quyền','bí mật','chi phí','ngân sách','di trú','tạm dừng']) assert.throws(()=>checkLine(line(q),'owner',{...source,content:q}));
});

test('a substring cannot discard denial or conditions',()=>{
 for(const content of ['do not merge it','merge it only after review','If tests pass, merge it']) assert.throws(()=>checkLine(line('merge it'),'owner',{...source,content}));
 assert.equal(checkLine(line('  Proceed with review  '),'owner',{...source,content:'\nProceed with review\n'}),true);
});
