// Read-only CLI: night [project-id] | report <rollout-ISO> [project-id]. UTC windows, ICT night.
import {pathToFileURL} from 'node:url';
import {read} from './standing-approvals-check.mjs';
const ms = x => Date.parse(x);
const day=86400000;
export const isNight = x => (new Date(ms(x)+7*3600000)).getUTCHours()<6;
const cards = issue => issue.timeline.filter(c=>c.question);
function nightStart(now) {
 const hour=3600000;
 let start=Math.floor((now+7*hour)/day)*day-7*hour;
 if(now<start+6*hour)start-=day;
 return start;
}
export function night(issues,now=Date.now()) {
 const start=nightStart(now),end=start+6*3600000;
 return issues.flatMap(i=>i.priority==='urgent'?[]:cards(i).filter(c=>!c.question_answered_at && !c.question_dismissed && ms(c.created_at)>=start && ms(c.created_at)<end).map(c=>`${i.identifier} #comment-${c.id} · ${c.created_at} · ${c.question.questions.map(q=>q.title.replace(/[\r\n]/g,' ')).join('; ')}`));
}
const median = a => { a.sort((x,y)=>x-y); return a.length ? (a[Math.floor(a.length/2)]+a[Math.floor((a.length-1)/2)])/2 : null; };
export function measure(issues,start,end,now=Date.now()) {
 let idle=0,count=0,finished=0,finishedQuestions=0; const waits=[];
 for(const issue of issues) {
  const changes=issue.timeline.filter(e=>e.action==='status_changed').sort((a,b)=>ms(a.created_at)-ms(b.created_at));
  let status=changes[0]?.details.from || issue.status, at=Math.max(start,ms(issue.created_at));
  const running=issue.runs.filter(r=>r.started_at).map(r=>[ms(r.started_at),r.completed_at?ms(r.completed_at):now]);
  const add=(a,b)=>{
   if(status!=='cheese_decision' || b<=a)return;
   let cursor=a,busy=0;
   for(const [x,y] of running.toSorted((a,b)=>a[0]-b[0])) { const lo=Math.max(cursor,x),hi=Math.min(b,y); if(hi>lo){busy+=hi-lo;cursor=hi;} }
   idle+=(b-a-busy)/3600000;
  };
  for(const e of changes){ const t=ms(e.created_at); if(t<start){status=e.details.to;continue;} if(t>=end)break; add(at,t);at=t;status=e.details.to; }
  add(at,Math.min(end,now));
  const qs=cards(issue).filter(c=>ms(c.created_at)>=start && ms(c.created_at)<end);
  count+=qs.length;
  const done=changes.some(e=>ms(e.created_at)>=start && ms(e.created_at)<end && e.details.to==='done');
  if(done){finished++;finishedQuestions+=cards(issue).filter(c=>ms(c.created_at)<end).length;}
  for(const c of qs) if(isNight(c.created_at) && c.question_answered_at && !c.question_dismissed && ms(c.question_answered_at)<=Math.min(end,now)) waits.push((ms(c.question_answered_at)-ms(c.created_at))/3600000);
 }
 return {start:new Date(start).toISOString(),end:new Date(end).toISOString(),complete:now>=end,idle_hours:idle,cards:count,idle_hours_per_card:count?idle/count:null,finished,questions_per_finished_issue:finished?finishedQuestions/finished:null,night_answered:waits.length,median_night_wait_hours:median(waits)};
}
export function report(issues,pivot,now=Date.now()) {
 const t=ms(pivot); if(!Number.isFinite(t))throw Error('Invalid rollout date');
 const before=measure(issues,t-7*day,t,now),after=measure(issues,t,t+7*day,now);
 const reduction=after.complete && before.idle_hours_per_card>0 && after.idle_hours_per_card!==null ? 1-after.idle_hours_per_card/before.idle_hours_per_card : null;
 return {before,after,reduction,pass:after.complete && before.complete && reduction!==null ? reduction>=0.3 : null};
}
export function collect(project,includeRuns=true,now=Date.now(),reader=read) {
 const issues=[];
 for(let offset=0;;){
  const page=reader('issue','list','--include-closed','--limit','100','--offset',String(offset),'--fields','id,identifier,status,priority,created_at,last_activity_at',...(project?['--project',project]:[]));
  issues.push(...page.issues);offset+=page.issues.length;
  if(!page.has_more)break;
  if(!page.issues.length)throw Error('Empty paginated response');
 }
 // Missing or malformed activity dates cannot safely rule out a night card.
 const active=includeRuns?issues:issues.filter(i=>!Number.isFinite(ms(i.last_activity_at)) || ms(i.last_activity_at)>=nightStart(now));
 return active.map(i=>({...i,timeline:reader('issue','timeline',i.id),runs:includeRuns?reader('issue','runs',i.id):[]}));
}
if(process.argv[1] && import.meta.url===pathToFileURL(process.argv[1]).href){
 const [mode,arg,project]=process.argv.slice(2);
 if(!['night','report'].includes(mode))throw Error('Usage: question-wait-report.mjs night [project] | report <rollout-ISO> [project]');
 const now=Date.now();
 const issues=collect(mode==='night'?arg:project,mode==='report',now);
 console.log(mode==='night'?night(issues,now).join('\n'):JSON.stringify(report(issues,arg,now),null,2));
}
