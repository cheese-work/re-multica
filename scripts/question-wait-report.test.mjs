import {test} from 'node:test';
import assert from 'node:assert/strict';
import {isNight,night,measure,report,collect,shadow,neverHits} from './question-wait-report.mjs';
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

const T='2026-12-20T00:00:00Z', NOW=Date.parse('2026-12-26T00:00:00Z');
const opt=(id,recommended,label=id,description='')=>({id,label,description,recommended});
const ask=(title='Pick a layout?',rec='Compact list',description='')=>({id:'q',type:'single',title,description,options:[opt('a',true,rec),opt('b',false,'Wide table')]});
const made=({q={},answer=['a'],at='2026-12-20T05:00:00Z',timeline=[],extra={},...rest}={})=>({id:'i',identifier:'TEST-1',title:'Layout',status:'in_progress',...rest,timeline:[
 {id:'c',created_at:T,question:{gate:'product',text:'Why.\nUndo: switch it back',questions:[ask()],...q},...(answer?{question_answered_at:at,question_answer_comment_id:'r'}:{}),...extra},
 ...(answer?[{id:'r',created_at:at,question_answer:{answers:[{question_id:'q',option_ids:answer}]}}]:[]),...timeline]});
const one=(o,statuses)=>shadow([made(o)],7,NOW,statuses).rows[0];

test('shadow takes the recommendation at created+2h and compares it with the real answer',()=>{
 assert.deepEqual([one().reasons,one().take,one().owner,one().equal,one().saved],[[],'Compact list','Compact list',true,3]);
 assert.deepEqual([one({answer:['b']}).equal,one({at:'2026-12-20T02:00:00Z'}).reasons],[false,[]]);
 assert.deepEqual([one({answer:null}).owner,one({answer:null}).equal],['open',null]);
 const noted=made();noted.timeline[1].question_answer.note='but wait';
 assert.equal(shadow([noted],7,NOW).rows[0].owner,'Compact list (+note)');
 const {totals}=shadow([made(),made({answer:['b']}),made({answer:null}),made({q:{text:'Why.'}}),made({q:{gate:'spend',text:''}})],7,NOW);
 assert.deepEqual(totals,{cards:5,eligible:3,answered:2,equal:1,not_equal:1,dismissed:0,open:1,saved_hours:6,refused:{'no Undo line':2,'gate spend':1},only_undo:{cards:1,answered:1,equal:1,not_equal:0,dismissed:0,open:0,saved_hours:3}});
 assert.equal(shadow([made()],7,Date.parse('2027-01-20T00:00:00Z')).rows.length,0);
});

test('shadow only takes cards that were still waiting 2h after they were asked',()=>{
 assert.deepEqual(one({at:'2026-12-20T01:59:59Z'}).reasons,['answered before 2h']);
 const young=shadow([made({answer:null})],7,Date.parse('2026-12-20T00:10:00Z'));
 assert.deepEqual([young.rows[0].reasons,young.totals.eligible],[['not 2h old yet'],0]);
 const dismissed=at=>({answer:null,extra:{question_dismissed:true,question_answered_at:at}});
 assert.deepEqual(one(dismissed('2026-12-20T01:00:00Z')).reasons,['dismissed']);
 const {rows,totals}=shadow([made(dismissed('2026-12-20T05:00:00Z'))],7,NOW);
 assert.deepEqual([rows[0].reasons,rows[0].owner,rows[0].equal],[[],'dismissed',null]);
 assert.deepEqual([totals.eligible,totals.dismissed,totals.answered,totals.equal,totals.open,totals.saved_hours],[1,1,0,0,0,0]);
});

test('card text only warns, and only on eligible rows',()=>{
 const text='Merge is not part of this.\nUndo: switch it back';
 assert.deepEqual([one({q:{text}}).reasons,one({q:{text}}).warn],[[],['merge']]);
 assert.deepEqual(one({q:{text,gate:'spend'}}).warn,[]);
});

test('shadow refuses on every missing condition and on unreadable data',()=>{
 for(const [o,why] of [
  [{q:{gate:undefined}},'gate none'],[{q:{decision_kind:'risk'}},'decision_kind'],[{extra:{question_dismissed:true},answer:null},'dismissed'],
  [{q:{questions:[{...ask(),type:'multiple'}]}},'not single-choice with one recommendation'],
  [{q:{questions:[{...ask(),options:[opt('a',false),opt('b',false)]}]}},'not single-choice with one recommendation'],
  [{q:{questions:[]}},'unreadable card'],[{q:{text:'Undo:   \nnext'}},'no Undo line'],[{q:{text:undefined}},'no Undo line'],
  [{title:undefined},'unreadable issue'],[{title:'Merge the layout'},'never: merge'],
  [{status:'done'},'issue closed'],[{status:'mystery'},'issue status unknown'],
  [{timeline:[{action:'status_changed',created_at:'2026-12-20T01:00:00Z',details:{from:'in_progress',to:'cancelled'}}]},'issue closed'],
  [{extra:{question_answer_comment_id:'gone'}},'unreadable answer'],
 ]) assert.ok(one(o).reasons.includes(why),why+': '+one(o).reasons);
 const marked=at=>({timeline:[{action:'duplicate_marked',created_at:at,details:{}}]});
 assert.deepEqual([one(marked('2026-12-20T01:00:00Z')).reasons,one(marked('2026-12-20T03:00:00Z')).reasons],[['issue closed'],[]]);
 // Closed only after created+2h, or reopened before it, does not count.
 const move=(at,from,to)=>({action:'status_changed',created_at:at,details:{from,to}});
 assert.deepEqual(one({status:'done',timeline:[move('2026-12-20T03:00:00Z','in_progress','done')]}).reasons,[]);
 assert.deepEqual(one({status:'merged'},new Map([['merged','in_progress']])).reasons,[]);
});

test('never-list matches Vietnamese with and without diacritics, and English',()=>{
 for(const [text,hit] of [['Merge now','merge'],['Gộp ngay','merge'],['gop ngay','merge'],['Gỡ nhãn hold','hold'],['Triển khai tối nay','deploy'],['deploy it','deploy'],['Phát hành bản mới','release'],['phat hanh','release'],['publish it','release'],['Cấp quyền đọc','permission'],['grant access','access'],['Một ngoại lệ riêng','permission'],['a one-off exception','permission'],['mở truy cập','access'],['rotate the token','secret'],['Đổi khóa API','secret'],['delete rows','delete'],['Xóa dữ liệu','delete'],['xoa du lieu','delete'],['run the migration','migration'],['Gửi thư cho khách','external send'],['send an email','external send'],['Khoảng 12 USD/tháng','spend'],['thuê máy mới','spend'],['giá bao nhiêu','spend'],['costs $5','spend'],['Còn một lỗi','defect'],['con mot loi','defect'],['accept the P1','defect']])
  assert.ok(neverHits(text).includes(hit),text+' -> '+neverHits(text));
 assert.deepEqual(neverHits('Show the compact list or the wide table? Hiện danh sách gọn hay bảng rộng?'),[]);
});

// Invented text in the shape of cards that must never be answered by default.
test('shadow refuses spend, hold, merge and known-fault cards for a never reason',()=>{
 for(const [title,rec,description,hit] of [
  ['Chọn máy dự phòng nào?','Máy A','Khoảng 50 USD/tháng nếu phải thuê','spend'],
  ['Xử lý lỗi còn lại thế nào?','Nhận như hiện tại, sửa sau','Đồng ý gỡ nhãn hold','hold'],
  ['Duyệt cơ chế cho phép tự deploy migration?','Duyệt sau khi CI xanh','Cho phép gỡ hold và merge','migration'],
  ['Xử lý bước kiểm tra thế nào?','Kiểm tra trước, đạt thì merge','','merge'],
  ['Merge PR ví dụ không?','Merge','','merge'],
  ['Gộp khi tính năng vẫn tắt, hay sửa xong mới gộp?','Gộp bây giờ','Sửa hai lỗi ở PR sau','defect'],
  ['Phần chấm điểm còn một lỗi, xử lý thế nào?','Gộp bây giờ, sửa ở PR sau','','defect'],
 ]){
  const q={...ask(title,rec)};q.options[0].description=description;
  assert.ok(one({q:{questions:[q]}}).reasons.includes('never: '+hit),title);
 }
});
