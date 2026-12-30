'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');
const {webcrypto} = require('node:crypto');

const panel = path.join(__dirname, '..');
const html = fs.readFileSync(path.join(panel, 'index.html'), 'utf8');
const shell = html.split('<script>')[1].split('</script>')[0];
const settle = () => new Promise(resolve => setImmediate(resolve));
const version = '0123456789abcdef';
const snapshot = (thread=0, extra={}) => ({
  thread, generation:3, topics:[{id:0},{id:7,name:'工作'},{id:8,name:'读书'}], running:true,
  runtime:{model:'provider/gpt-test',thinking:'low',context:'20%'}, display:{progress:true},
  calendar:{count:4,activity:'今天 · 休息'}, hasActivity:true, statusReady:true,
  assets:{models:version, sessions:version, calendar:version, ask:version}, ...extra
});

// Drive the actual inline shell and lazy page scripts in a fresh, isolated webview
// per test. Requests only settle when the test supplies a response, even on abort.
class Element {
  constructor(tag) {
    this.tagName=tag.toUpperCase(); this.dataset={}; this.childNodes=[]; this.value='';
    this.classList={add:name=>{this.className+=' '+name}};
  }
  setAttribute(key,value) {this[key]=String(value)}
  append(...nodes) {this.childNodes.push(...nodes)}
  add(option) {this.append(option); if (option.selected) this.value=String(option.value)}
  get options() {return this.childNodes}
  get children() {return this.childNodes.filter(node=>node instanceof Element)}
  get childElementCount() {return this.children.length}
  get textContent() {return this.childNodes.map(child=>child instanceof Element?child.textContent:child).join('')}
  set textContent(value) {this.replaceChildren(value)}
  replaceChildren(...nodes) {this.childNodes=nodes}
  find(predicate) {
    if (predicate(this)) return this;
    for (const child of this.children) {
      const match=child.find(predicate);
      if (match) return match;
    }
  }
  showModal() {this.open=true}
  close() {this.open=false}
}
function launch({topic, search=''}={}) {
  const storage=new Map(topic==null?[]:[['panel.topic',String(topic)]]);
  const requests=[], scripts=[], timers=new Map(), events={}, nodes=new Map(), haptics=[];
  const $=selector=>{
    if (!nodes.has(selector)) nodes.set(selector,new Element(selector));
    return nodes.get(selector);
  };
  const document={body:$('body'), head:$('head'), querySelector:$,
    createElement:tag=>new Element(tag),createElementNS:(_,tag)=>new Element(tag),
    addEventListener:(key,fn)=>{events[key]=fn}};
  const location={search,pathname:'/panel/',hash:''};
  const context=vm.createContext({
    URLSearchParams, AbortController, DOMException, document, location, navigator:{onLine:true}, crypto:webcrypto,
    history:{replaceState:()=>{location.search=''}},
    localStorage:{getItem:key=>storage.get(key)??null,setItem:(key,value)=>storage.set(key,value)},
    Option:class extends Element {constructor(name,value,_,selected){super('option');this.textContent=name;this.value=value;this.selected=selected}},
    Telegram:{WebApp:{initData:'test-launch',ready(){},isVersionAtLeast:()=>true,
      HapticFeedback:{notificationOccurred:value=>haptics.push(value)},
      BackButton:{show(){},hide(){},onClick:fn=>{events.back=fn}}}},
    scrollTo(){},addEventListener:document.addEventListener,
    setTimeout(fn,ms){timers.set(fn,ms);return fn},clearTimeout(fn){timers.delete(fn)},
    fetch:(_,options)=>new Promise((resolve,reject)=>requests.push({
      ...JSON.parse(options.body),signal:options.signal,fail:()=>reject(new TypeError('offline')),
      reply:(data,status=200)=>resolve({ok:status===200,status,json:async()=>status===200?{data}:data})
    }))
  });
  context.window=context;
  document.head.append=node=>{
    if (node.tagName!=='SCRIPT') return;
    scripts.push(node.src);
    const file=path.basename(node.src.split('?')[0]);
    vm.runInContext(fs.readFileSync(path.join(panel,file),'utf8'),context,{filename:file});
    node.onload();
  };
  vm.runInContext(shell,context,{filename:'index.html'});
  const view=$('#content');
  const click=label=>{
    const button=view.find(node=>node.tagName==='BUTTON' && node.textContent.startsWith(label));
    assert.ok(button,`Missing ${label} in ${view.textContent}`);
    button.onclick();
  };
  const answer=async(data,status)=>{requests.at(-1).reply(data,status);await settle()};
  return {requests,scripts,view,storage,events,click,answer,$,context,timers,haptics};
}

test('single dashboard, verified preference, fresh page reads and versioned lazy scripts',async()=>{
  const {requests,scripts,view,storage,events,click,answer,$,timers}=launch({topic:7});
  assert.equal(requests[0].thread,7);
  assert.equal(view.textContent,'');
  await answer(snapshot(7));
  assert.deepEqual(requests.map(r=>r.action),['dashboard']);
  assert.match(view.textContent,/工作 · #7上次选择 #7/);
  assert.match(view.textContent,/日程4/);
  assert.match(view.textContent,/GPT test/);
  assert.match($('#network').textContent,/\d\d:\d\d:\d\d 更新/);
  assert.deepEqual([...timers.values()],[15000]);
  click('模型'); await settle();
  assert.deepEqual(scripts,[`./versions/${version}/models.js`]);
  assert.deepEqual(requests.map(r=>r.action),['dashboard','models']);
  await answer({model:'provider/gpt-test',models:[]});
  assert.match(view.textContent,/选择模型/);
  events.back();
  assert.match(view.textContent,/工作 · #7/);
  await answer(snapshot(7,{busy:true}));
  assert.deepEqual([...timers.values()],[2500]);
  const select=view.find(node=>node.tagName==='SELECT');
  select.value='8';select.onchange();await settle();
  assert.equal(storage.get('panel.topic'),'7');
  await answer(snapshot(8));
  assert.deepEqual([...storage],[['panel.topic','8']]);
  assert.match(view.textContent,/读书 · #8/);
});

test('foreign or unlisted preference falls back only after main is confirmed',async()=>{
  for (const denied of [true,false]) {
    const {requests,view,storage,answer,$}=launch({topic:91});
    if (denied) await answer({code:'topic_missing',error:'找不到该话题，请刷新面板。'},409);
    else await answer(snapshot(91,{session:'foreign-session'}));
    assert.equal(view.textContent,'');
    assert.deepEqual(requests.map(r=>r.thread),[91,0]);
    assert.equal(storage.get('panel.topic'),'91');
    await answer(snapshot());
    assert.equal(storage.get('panel.topic'),'0');
    assert.match($('#notice').textContent,/切回主会话/);
    assert.doesNotMatch(view.textContent,/foreign-session/);
  }
});

test('failed reads preserve the confirmed page; native Back fences a late read and deduplicates reconnect',async()=>{
  const {requests,view,events,click,answer,$}=launch();
  await answer(snapshot());
  click('会话');await settle();
  await answer([{current:true,name:'测试会话'}]);
  const before=view.childNodes[0];
  click('上下文与交接');await settle();
  requests.at(-1).fail();await settle();
  assert.equal(view.childNodes[0],before);
  assert.equal(view.disabled,false);
  assert.match($('#network').textContent,/离线.*更新/);
  click('上下文与交接');await settle();
  const slow=requests.at(-1);
  events.back();events.online();events.visibilitychange();await settle();
  assert.equal(slow.signal.aborted,true);
  assert.deepEqual(requests.map(r=>r.action),['dashboard','sessions','context','context','home']);
  await answer(snapshot());
  slow.reply({message:'过期内容',history:{events:[]}});await settle();
  assert.doesNotMatch(view.textContent,/过期内容/);
  assert.equal($('h1').textContent,'快捷面板');
});

test('auth expiry wipes the screen and fences an outstanding summary even after reconnect',async()=>{
  const {requests,view,events,answer,$}=launch();
  await answer(snapshot(0,{calendar:null,runtime:null}));
  const status=requests.find(r=>r.action==='status');
  await answer({error:'expired'},401);
  assert.ok(status.signal.aborted);
  status.reply({model:'late'});events.online();events.back();await settle();
  assert.equal(view.textContent,'');
  assert.equal($('#refresh').hidden,true);
  assert.match($('#notice').textContent,/重新打开/);
  assert.equal(requests.length,3);
});

test('testing a reminder card names the actual destination and cancellation sends nothing',async()=>{
  const {requests,answer,click,$}=launch();
  await answer(snapshot());
  click('显示');await settle();
  click('提醒卡片');await settle();
  await answer({enabled:false,pending:false});
  click('发送测试卡片');
  assert.match($('dialog p').textContent,/主会话/);
  assert.doesNotMatch($('dialog p').textContent,/全部话题/);
  $('#cancel').onclick();await settle();
  assert.equal(requests.some(req=>req.requestId),false);
});
test('offline writes never use cached success, replay or change a confirmed switch',async()=>{
  const {requests,view,context,events,click,answer,$,haptics}=launch();
  await answer(snapshot());click('显示');await settle();
  const toggle=view.find(node=>node.role==='switch');
  context.navigator.onLine=false;events.offline();toggle.onclick();await settle();
  assert.equal(requests.length,1);
  assert.match($('#notice').textContent,/未提交/);
  context.navigator.onLine=true;events.online();toggle.onclick();await settle();
  assert.ok(requests.at(-1).requestId);
  requests.at(-1).fail();await settle();events.online();await settle();
  assert.equal(toggle['aria-checked'],'true');
  assert.match($('#notice').textContent,/核对/);
  assert.deepEqual(haptics,[]);
  assert.equal(requests.length,2);
});

test('direct Ask stays scoped, retains the preference and drops its token on Back',async()=>{
  const {requests,storage,view,answer,events,context}=launch({topic:8,search:'?page=ask&thread=7&ask=native'});
  await answer(snapshot(7,{ask:true}));
  assert.deepEqual(requests.map(r=>[r.action,r.thread,r.value]),[['dashboard',7,''],['ask',7,'native']]);
  await answer({fields:[{question:'如何选择？'}],token:'native'});
  assert.match(view.textContent,/如何选择/);
  events.back();await settle();
  assert.equal(context.location.search,'');
  assert.deepEqual([...storage],[['panel.topic','8']]);
  assert.doesNotMatch(view.textContent,/如何选择/);
  assert.match(view.textContent,/工作 · #7/);
});

test('a stale Ask link never opens another pending question or overwrites the preference',async()=>{
  const {requests,storage,answer,context,$}=launch({topic:8,search:'?page=ask&thread=91&ask=expired'});
  await answer({code:'topic_missing',error:'unavailable'},409);
  await answer(snapshot(0,{ask:true}));
  assert.deepEqual(requests.map(r=>[r.action,r.thread]),[['dashboard',91],['dashboard',0]]);
  assert.equal(context.location.search,'');
  assert.deepEqual([...storage],[['panel.topic','8']]);
  assert.match($('#notice').textContent,/切回主会话/);
});
test('calendar opens without a second summary; failure retains the month and selected day',async()=>{
  const {requests,answer,view,click}=launch();
  await answer(snapshot());click('日程');await settle();
  assert.deepEqual(requests.map(r=>r.action),['dashboard','calendar_list']);
  await answer({month:'2026-02',now:'2026-02-06',date:'2026-02-06',days:{},counts:{},items:[]});
  const month=view.childNodes[0];
  view.find(node=>node['aria-label']==='下个月').onclick();await settle();
  requests.at(-1).fail();await settle();
  assert.equal(view.childNodes[0],month);
  assert.match(view.textContent,/2026-02-06 · 北京时间/);
  assert.match(view.textContent,/暂无提醒/);
});

test('a refreshed activity tile keeps the whole warning, including the issue',async()=>{
  const {answer,view}=launch();
  await answer(snapshot(0,{calendar:null}));
  await answer({count:0,activity:'交流渠道有异常'});
  assert.match(view.textContent,/近况交流渠道有异常/);
});
