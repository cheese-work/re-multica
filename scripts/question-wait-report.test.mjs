import {test} from 'node:test';
import assert from 'node:assert/strict';
import {isNight,night,measure,report} from './question-wait-report.mjs';
const card={id:'c',created_at:'2026-12-20T17:00:00Z',question:{questions:[{title:'Continue?'}]}};
const issue={id:'i',identifier:'TEST-1',priority:'high',status:'in_progress',created_at:'2026-12-20T00:00:00Z',timeline:[card],runs:[]};
test('ICT night half-open bounds; open only, urgent excluded, decision included',()=>{
 for(const [d,want] of [['16:59:59',false],['17:00:00',true],['22:59:59',true],['23:00:00',false]])assert.equal(isNight('2026-12-20T'+d+'Z'),want);
 assert.equal(night([{...issue,status:'cheese_decision'}],Date.parse('2026-12-21T02:00:00Z')).length,1);
 for(const c of [{question_answered_at:'2026-12-21'},{question_dismissed:true}])assert.equal(night([{...issue,timeline:[{...card,...c}]}],Date.parse('2026-12-21T02:00:00Z')).length,0);
 assert.equal(night([{...issue,priority:'urgent'}],Date.parse('2026-12-21T02:00:00Z')).length,0);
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
