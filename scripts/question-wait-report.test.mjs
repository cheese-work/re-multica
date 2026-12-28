import {test} from 'node:test';
import assert from 'node:assert/strict';
import {isNight,night,measure,report,collect} from './question-wait-report.mjs';
const card={id:'c',created_at:'2026-12-20T17:00:00Z',question:{questions:[{title:'Continue?'}]}};
const issue={id:'i',identifier:'TEST-1',priority:'high',status:'in_progress',created_at:'2026-12-20T00:00:00Z',timeline:[card],runs:[]};
test('ICT night half-open bounds; open only, urgent excluded, decision included',()=>{
 for(const [d,want] of [['16:59:59',false],['17:00:00',true],['22:59:59',true],['23:00:00',false]])assert.equal(isNight('2026-12-20T'+d+'Z'),want);
 assert.equal(night([{...issue,status:'cheese_decision'}],Date.parse('2026-12-21T02:00:00Z')).length,1);
 for(const c of [{question_answered_at:'2026-12-21'},{question_dismissed:true}])assert.equal(night([{...issue,timeline:[{...card,...c}]}],Date.parse('2026-12-21T02:00:00Z')).length,0);
 assert.equal(night([{...issue,priority:'urgent'}],Date.parse('2026-12-21T02:00:00Z')).length,0);
});

test('night collection skips inactive issues before timeline reads, with conservative unknowns',()=>{
 const now=Date.parse('2026-12-21T02:00:00Z');
 const entries=[['stale','2026-12-20T16:59:59Z'],['boundary','2026-12-20T17:00:00Z'],['recent','2026-12-21T01:00:00Z'],['unknown',undefined],['invalid','invalid']].map(([id,last_activity_at])=>({...issue,id,last_activity_at}));
 const seen=[];
 const reader=(...args)=>{
  if(args[1]==='list'){
   assert.ok(args[args.indexOf('--fields')+1].includes('last_activity_at'));
   return args.includes('100') && args[args.indexOf('--offset')+1]==='0' ? {issues:entries.slice(0,2),has_more:true} : {issues:entries.slice(2),has_more:false};
  }
  seen.push(args.slice(1));return [card];
 };
 const result=collect('project',false,now,reader);
 assert.deepEqual(result.map(i=>i.id),['boundary','recent','unknown','invalid']);
 assert.deepEqual(seen,[['timeline','boundary'],['timeline','recent'],['timeline','unknown'],['timeline','invalid']]);
 seen.length=0;
 assert.equal(collect('project',true,now,reader).length,5);
 assert.ok(seen.some(a=>a[0]==='runs' && a[1]==='stale'));
 // Before 06:00 ICT the previous completed night must still be collected.
 assert.ok(collect('project',false,Date.parse('2026-12-20T22:59:59Z'),reader).some(i=>i.id==='stale'));
});
test('idle subtracts union of runs, clips windows and counts finished issues',()=>{
 const change=(at,from,to)=>({action:'status_changed',created_at:at,details:{from,to}});
 const i={...issue,timeline:[{...card,question_answered_at:'2026-12-20T19:00:00Z'},change('2026-12-20T17:00:00Z','in_progress','cheese_decision'),change('2026-12-20T21:00:00Z','cheese_decision','done')],runs:[{started_at:'2026-12-20T18:00:00Z',completed_at:'2026-12-20T20:00:00Z'},{started_at:'2026-12-20T19:00:00Z',completed_at:'2026-12-20T20:30:00Z'}]};
 const m=measure([i],Date.parse('2026-12-20T17:00:00Z'),Date.parse('2026-12-21T00:00:00Z'));
 assert.equal(m.idle_hours,1.5);assert.equal(m.questions_per_finished_issue,1);assert.equal(m.median_night_wait_hours,2);
 assert.equal(report([i],'2026-12-21T00:00:00Z',Date.parse('2026-12-21T01:00:00Z')).pass,null);
 assert.equal(measure([],0,1).idle_hours_per_card,null);
});

test('seven complete days on each side enforce the thirty percent threshold',()=>{
 const pivot='2026-12-21T00:00:00Z';
 const c=(at,from,to)=>({action:'status_changed',created_at:at,details:{from,to}});
 const i={...issue,created_at:'2026-12-14T00:00:00Z',timeline:[{...card,created_at:'2026-12-20T00:00:00Z'},{...card,id:'d',created_at:'2026-12-21T00:00:00Z'},c('2026-12-20T00:00:00Z','in_progress','cheese_decision'),c('2026-12-20T10:00:00Z','cheese_decision','in_progress'),c(pivot,'in_progress','cheese_decision'),c('2026-12-21T05:00:00Z','cheese_decision','in_progress')]};
 const r=report([i],pivot,Date.parse('2026-12-28T00:00:00Z'));
 assert.equal(r.reduction,0.5);assert.equal(r.pass,true);
});

test('night lists only the most recent completed ICT window',()=>{
 const i={...issue,timeline:['2026-12-19T17:00:00Z','2026-12-20T16:59:59Z','2026-12-20T17:00:00Z','2026-12-20T22:59:59Z','2026-12-20T23:00:00Z','2026-12-21T17:00:00Z'].map((created_at,n)=>({...card,id:String(n),created_at}))};
 const rows=night([i],Date.parse('2026-12-21T02:00:00Z'));
 assert.equal(rows.length,2);assert.ok(rows[0].includes('#comment-2'));assert.ok(rows[1].includes('#comment-3'));
 assert.equal(night([i],Date.parse('2026-12-22T02:00:00Z')).length,1);
 assert.equal(night([i],Date.parse('2026-12-21T22:59:59Z')).length,2);
 assert.equal(night([i],Date.parse('2026-12-21T23:00:00Z')).length,1);
});
