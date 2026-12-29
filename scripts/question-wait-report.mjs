// Read-only CLI: night [project-id] | report <rollout-ISO> [project-id]
// | shadow [days] [project-id]. UTC windows, ICT night. Shadow answers nothing.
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
// Shadow mode: what a 2-hour default answer would have taken. Anything unknown is refused.
const WAIT=2*3600000;
// Matched after diacritics are stripped, so the lookalike words this also catches are refused too.
const NEVER={
 merge:'merg\\w*|squash\\w*|gop|sap nhap',hold:'hold\\w*',deploy:'\\w*deploy\\w*|trien khai|roll ?out|cut ?over',
 release:'publish\\w*|releas\\w*|phat hanh|xuat ban',access:'access\\w*|truy cap',permission:'permission\\w*|quyen|cap phep|ngoai le|exception\\w*',
 secret:'secrets?|tokens?|keys?|api ?keys?|khoa|password|mat khau|credentials?|bi mat',delete:'delet\\w*|remov\\w*|drop\\w*|purge\\w*|wipe\\w*|xoa|go bo',
 migration:'migrat\\w*|di tru','external send':'send\\w*|sent|e-?mail\\w*|gui|external|webhook\\w*|ben ngoai|ra ngoai',
 spend:'spend\\w*|price\\w*|pric\\w+|cost\\w*|pay\\w*|paid|buy\\w*|rent\\w*|billing|budget|subscri\\w*|usd|eur|vnd|chi phi|chi tien|tra tien|tra phi|mua|thue|gia tien|\\d[\\d.,]* ?[dk]',
 defect:'p[01]|defect\\w*|bugs?|faults?|known issues?|loi',
};
const plain=text=>text.normalize('NFD').replace(/\p{M}/gu,'').replace(/đ/giu,'d').toLowerCase();
export function neverHits(text) {
 const t=plain(text);
 const hits=Object.entries(NEVER).filter(([,words])=>RegExp(`(?<![a-z0-9])(?:${words})(?![a-z0-9])`).test(t)).map(([name])=>name);
 // "giá" (price) and currency signs do not survive stripping without swallowing common words.
 if(!hits.includes('spend') && /[$€£₫]|(?<!\p{L})giá(?!\p{L})/iu.test(text.normalize('NFC')))hits.push('spend');
 return hits;
}
const BUILTIN=['backlog','todo','in_progress','in_review','done','blocked','cancelled'].map(s=>[s,s]);
function statusAt(issue,at) {
 if(issue.timeline.some(e=>e.action==='duplicate_marked' && ms(e.created_at)<=at))return 'cancelled';
 const changes=issue.timeline.filter(e=>e.action==='status_changed').sort((a,b)=>ms(a.created_at)-ms(b.created_at));
 return changes.findLast(e=>ms(e.created_at)<=at)?.details.to ?? (changes.length ? changes.find(e=>ms(e.created_at)>at).details.from : issue.status);
}
function judge(issue,c,statuses,now) {
 const q=c.question,reasons=[],created=ms(c.created_at),questions=Array.isArray(q.questions)?q.questions:[];
 if(!['product','unclear_request'].includes(q.gate))reasons.push(`gate ${q.gate||'none'}`);
 if(q.decision_kind)reasons.push('decision_kind');
 // The default only reaches a card still waiting at 2h. question_answered_at is also the dismissal time.
 const waited=ms(c.question_answered_at)-created;
 if(c.question_dismissed && !(waited>=WAIT))reasons.push('dismissed');
 else if(waited<WAIT)reasons.push('answered before 2h');
 if(now-created<WAIT)reasons.push('not 2h old yet');
 const recommended=questions.map(x=>(x.options||[]).filter(o=>o.recommended));
 const single=questions.length>0 && questions.every((x,n)=>x.type==='single' && recommended[n].length===1);
 if(!questions.length)reasons.push('unreadable card');
 else if(!single)reasons.push('not single-choice with one recommendation');
 if(!/^[ \t]*Undo:[ \t]*\S/m.test(q.text||''))reasons.push('no Undo line');
 const category=statuses.get(statusAt(issue,created+WAIT));
 if(!category)reasons.push('issue status unknown');
 else if(category==='done' || category==='cancelled')reasons.push('issue closed');
 if(typeof issue.title!=='string')reasons.push('unreadable issue');
 // The issue description is left out: nearly all of them mention merging or secrets, so no card would ever pass.
 const text=[issue.title,...questions.flatMap((x,n)=>[x.title,x.description,...recommended[n].flatMap(o=>[o.label,o.description])])];
 reasons.push(...neverHits(text.filter(Boolean).join('\n')).map(hit=>'never: '+hit));
 const take=single?recommended.map(r=>r[0].label).join('; '):null;
 let owner=c.question_dismissed?'dismissed':'open',equal=null,saved=null;
 if(c.question_answered_at && !c.question_dismissed) {
  const answer=issue.timeline.find(e=>e.id===c.question_answer_comment_id)?.question_answer,answers=answer?.answers;
  if(!Array.isArray(answers) || !Number.isFinite(waited)){owner='unreadable';reasons.push('unreadable answer');}
  else {
   const picked=questions.map(x=>{const a=answers.find(a=>a.question_id===x.id);return a?[...(a.option_ids||[]).map(id=>x.options.find(o=>o.id===id)?.label??id),...(a.other?['Other: '+a.other]:[])].join(' + '):'not answered';});
   // A written note can qualify or reverse the pick, so flag it for the hand read.
   owner=picked.join('; ').replace(/\s+/g,' ')+(answer.note||answer.annotations?.length?' (+note)':'');
   if(single){equal=questions.every((x,n)=>{const a=answers.find(a=>a.question_id===x.id);return !!a && !a.other && a.option_ids?.length===1 && a.option_ids[0]===recommended[n][0].id;});saved=Math.max(0,waited-WAIT)/3600000;}
  }
 }
 return {issue:issue.identifier,comment:c.id,created_at:c.created_at,reasons,take,owner,equal,saved,warn:reasons.length?[]:neverHits(q.text)};
}
function tally(rows) {
 const n=f=>rows.filter(f).length;
 return {cards:rows.length,answered:n(r=>r.equal!==null),equal:n(r=>r.equal===true),not_equal:n(r=>r.equal===false),dismissed:n(r=>r.owner==='dismissed'),open:n(r=>r.owner==='open'),saved_hours:Math.round(rows.reduce((sum,r)=>sum+(r.saved||0),0)*10)/10};
}
export function shadow(issues,days=7,now=Date.now(),statuses=new Map()) {
 const known=new Map([...BUILTIN,...statuses]);
 const rows=issues.flatMap(i=>cards(i).filter(c=>ms(c.created_at)>=now-days*day).map(c=>judge(i,c,known,now)));
 const eligible=rows.filter(r=>!r.reasons.length),onlyUndo=rows.filter(r=>r.reasons.join()==='no Undo line');
 const refused={};
 for(const r of rows)for(const why of r.reasons)refused[why]=(refused[why]||0)+1;
 const {cards:count,...sums}=tally(eligible);
 return {rows,totals:{cards:rows.length,eligible:count,...sums,refused,only_undo:tally(onlyUndo)}};
}
const line=r=>[`${r.issue} #comment-${r.comment}`,r.created_at,r.reasons.length?'refused: '+r.reasons.join(', '):'would take: '+r.take,'owner: '+r.owner,'equal: '+(r.equal===null?'-':r.equal?'yes':'no'),'saved: '+(r.reasons.length||r.saved===null?'-':r.saved.toFixed(1)+'h'),...(r.warn.length?['warning, card text: '+r.warn.join(', ')]:[])].join(' · ').replace(/[\r\n]+/g,' ');
export function collect(project,includeRuns=true,now=Date.now(),reader=read,{since=nightStart(now),fields='',statuses}={}) {
 const issues=[];
 for(let offset=0;;){
  const page=reader('issue','list','--include-closed','--limit','100','--offset',String(offset),'--fields','id,identifier,status,priority,created_at,last_activity_at'+fields,...(project?['--project',project]:[]));
  issues.push(...page.issues);for(const i of page.issues)statuses?.set(i.status,i.status_category);offset+=page.issues.length;
  if(!page.has_more)break;
  if(!page.issues.length)throw Error('Empty paginated response');
 }
 // Missing or malformed activity dates cannot safely rule out a night card.
 const active=includeRuns?issues:issues.filter(i=>!Number.isFinite(ms(i.last_activity_at)) || ms(i.last_activity_at)>=since);
 return active.map(i=>({...i,timeline:reader('issue','timeline',i.id),runs:includeRuns?reader('issue','runs',i.id):[]}));
}
if(process.argv[1] && import.meta.url===pathToFileURL(process.argv[1]).href){
 const [mode,arg,project]=process.argv.slice(2);
 if(!['night','report','shadow'].includes(mode))throw Error('Usage: question-wait-report.mjs night [project] | report <rollout-ISO> [project] | shadow [days] [project]');
 const now=Date.now();
 if(mode==='shadow') {
  const days=Number(arg??7),statuses=new Map();
  if(!(days>0))throw Error('Invalid day count');
  const issues=collect(project,false,now,read,{since:now-days*day,fields:',title,status_category',statuses});
  const {rows,totals}=shadow(issues,days,now,statuses);
  console.log([...rows.map(line),JSON.stringify(totals,null,2)].join('\n'));
 } else {
  const issues=collect(mode==='night'?arg:project,mode==='report',now);
  console.log(mode==='night'?night(issues,now).join('\n'):JSON.stringify(report(issues,arg,now),null,2));
 }
}
