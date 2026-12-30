'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const script = new vm.Script(fs.readFileSync(path.join(__dirname, '..', 'timeline.js'), 'utf8'));
const task = (id, status, artifactCount = 0) => ({
  started:id, duration:100, artifactTask:`task-${id}`, status, artifactCount,
  events:[{at:id, kind:'tool', name:`tool-${id}`}]
});

class Element {
  constructor(tag, cls, ...children) {
    this.tag = tag;
    this.classList = {add(){}};
    this.replaceChildren(...children);
  }
  replaceChildren(...nodes) { this.nodes = []; this.append(...nodes); }
  append(...nodes) { for (const node of nodes) this.insertBefore(node, null); }
  insertBefore(node, before) {
    if (node instanceof Element) node.parent = this;
    this.nodes.splice(before ? this.nodes.indexOf(before) : this.nodes.length, 0, node);
  }
  remove() { this.parent.nodes.splice(this.parent.nodes.indexOf(this), 1); }
  get nextElementSibling() { return this.parent.nodes[this.parent.nodes.indexOf(this)+1]; }
  get isConnected() { return this.tag === 'main' || this.parent?.isConnected; }
  get textContent() { return this.hidden ? '' : this.nodes.map(node => node.textContent ?? node).join(''); }
  set textContent(value) { this.replaceChildren(value); }
  querySelector(tag) {
    if (this.tag === tag) return this;
    for (const child of this.nodes) {
      const found = child.querySelector?.(tag);
      if (found) return found;
    }
  }
}
async function launch(...responses) {
  const timers = [], calls = [];
  const el = (...args) => new Element(...args);
  const ctx = {
    el, content:el('main'), document:{head:el('head')}, page:'timeline', pending:false, panelPages:{},
    card:(...items)=>el('section','',...items), copy:el.bind(null,'span',''),
    heading:el.bind(null,'h2',''), text:el.bind(null,'p',''), note:el.bind(null,'p',''), icon:el,
    button:(cls,onclick,...children)=>Object.assign(el('button',cls,...children),{onclick}),
    run:work=>work(), setTimeout:fn=>timers.push(fn),
    api:async(action,value='',change=false)=>{ calls.push([action,value,change]); return responses.shift(); }
  };
  ctx.window = ctx;
  script.runInNewContext(ctx);
  await ctx.panelPages.timeline();
  return {ctx, view:ctx.content, timers, calls, tick:async()=>{
    assert.equal(timers.length, 1);
    await timers.shift()();
  }};
}

test('a receipt starts polling without a live task and follows a new task to completion', async()=>{
  const pending = task(1,'delivering');
  const done = task(1,'done',2);
  const live = {...task(2,'running'), phase:'正在处理'};
  const {view,tick,timers,calls} = await launch(
    {history:[pending]}, {live,history:[done]}, {}, {history:[task(2,'failed'),done]}
  );
  const details = view.querySelector('details');
  details.open = true;
  details.ontoggle();
  await tick();
  assert.match(view.textContent,/正在处理/);
  assert.match(view.textContent,/查看成果 \(2\)/);
  assert.doesNotMatch(view.textContent,/附件发送中/);
  await tick();
  assert.match(view.textContent,/现在没有进行中的任务.*失败.*已完成.*tool-1/);
  assert.equal(details.open, true);
  assert.equal(timers.length, 0);
  assert.deepEqual(calls, ['','','live',''].map(value=>['timeline',value,false]));
});

test('older receipts restart polling, survive a page shift, and settle in place', async()=>{
  const first = task(2,'done'), older = task(1,'delivering');
  const live = {...task(3,'running'),phase:'正在处理'};
  const {view,tick,timers,calls} = await launch(
    {history:[first],next:'2'}, {history:[older]}, {live}, {live,history:[first],next:'2'},
    {history:[older]}, {}, {history:[task(3,'done')],next:'3'}, {history:[first],next:'2'},
    {history:[task(1,'receipt_expired')]}
  );
  assert.equal(timers.length,0);
  await view.querySelector('button').onclick();
  await tick();
  assert.match(view.textContent,/附件发送中/);
  await tick();
  assert.match(view.textContent,/已完成.*已完成.*回执已过期/);
  assert.doesNotMatch(view.textContent,/附件发送中|查看更早记录/);
  assert.deepEqual(calls.map(call=>call[1]),['','2','live','','2','live','','3','2']);
  assert.equal(timers.length,0);
});

test('a hidden timeline defers polling and leaving it stops reads', async()=>{
  const {ctx,tick,timers,calls} = await launch({history:[task(1,'delivering')]});
  ctx.document.hidden = true;
  await tick();
  ctx.document.hidden = false;
  ctx.page = 'home';
  await tick();
  assert.equal(calls.length,1);
  assert.equal(timers.length,0);
});
