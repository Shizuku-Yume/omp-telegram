'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const script = fs.readFileSync(path.join(__dirname, '..', 'studio.js'), 'utf8');
const slug = 'abcdef0123456789';
const direct = `page=studio&slug=${slug}&version=2`;
const unsafe = '<img src="https://example.invalid/" onerror="alert(1)">';
const book = JSON.stringify({pages:[
  {title:'岔路', blocks:[{type:'text', text:unsafe}, {type:'choice', id:'path', label:'去哪里？', options:[
    {label:'山顶', reply:'去看星星'}, {label:'河滩', goto:2}]}]},
  {title:'河滩', blocks:[{type:'reveal', label:'打开', text:'一封信'},
    {type:'note', id:'letter', label:'请续写'}, {type:'jump', label:'回到起点', goto:1}]}
]});

class Node {
  constructor(tag, cls, ...children) { this.tag = tag; this.className = cls; this.children = children; }
  append(...nodes) { this.children.push(...nodes); }
  replaceChildren(...nodes) { this.children = nodes; }
  setAttribute(key, value) { this[key] = value; }
  set textContent(value) { this.replaceChildren(value); }
  get textContent() { return this.children.map(child => child instanceof Node ? child.textContent : child).join(''); }
  all(tag) {
    return [...(this.tag === tag ? [this] : []), ...this.children.flatMap(c => c instanceof Node ? c.all(tag) : [])];
  }
  pause() { this.paused = true; }
}

function gallery(query = direct, body = book, format = 'web', mime = 'application/json') {
  const root = new Node('main');
  const el = (...args) => new Node(...args);
  const button = (cls, onclick, ...items) => Object.assign(el('button', cls, ...items), {onclick});
  const calls = [], revoked = [], urls = [], saved = new Map();
  const bytes = Buffer.from(body);
  const versions = [2, 1].map(version => ({slug, title:'小路', version, format, mime, size:bytes.length,
    at:'2026-01-02T03:04:05Z', note:version === 2 ? '新画了山' : '只有水'}));
  const ctx = {
    el, button, card:(...items) => el('section', '', ...items), icon:name => el('svg', name),
    text:s => el('p', '', s), note:s => el('p', '', s), copy:(title, detail) => el('span', '', title, detail),
    launch:new URLSearchParams(query), panelPages:{}, PanelError:Error, screen:root, content:root,
    Blob, TextDecoder, TextEncoder, atob, scrollTo(){}, inform(message){ ctx.message = message; },
    URL:{createObjectURL(blob){ urls.push(blob); return `blob:local/${urls.length}`; }, revokeObjectURL(url){ revoked.push(url); }},
    run:work => work(),
    async api(action, raw, change) {
      const value = JSON.parse(raw);
      calls.push({action, value, change});
      if (ctx.revoked) throw Object.assign(new Error('撤回'), {code:'work_unavailable'});
      const {version, offset} = value;
      if (action === 'studio_list') return {items:versions.slice(0, 1), nextOffset:null};
      if (action === 'studio_detail') return {slug, version, title:'小路', versions, submission:saved.get(version)};
      if (action === 'studio_submit') { saved.set(version, value); return {saved:true}; }
      assert.equal(action, 'studio_chunk');
      const end = Math.min(offset + 61, bytes.length);
      return {base64:bytes.subarray(offset, end).toString('base64'), nextOffset:ctx.badChunk ? offset : end === bytes.length ? null : end};
    }
  };
  ctx.window = ctx;
  vm.runInNewContext(script, ctx);
  const click = label => {
    const node = root.all('button').find(n => n.textContent.startsWith(label));
    assert.ok(node && !node.disabled, `No active ${label} in ${root.textContent}`);
    return node.onclick();
  };
  const enter = (index, value) => {
    const input = root.all('textarea')[index];
    input.value = value;
    input.oninput();
  };
  return {ctx, root, click, enter, calls, urls, revoked, load:ctx.panelPages.studio};
}

test('a branching story keeps answers locally until explicit submission, then restores only that edition', async () => {
  const {ctx, root, click, enter, calls, load} = gallery('');
  await load();
  await click('小路');
  assert.ok(root.textContent.includes(unsafe));
  assert.deepEqual(root.all('img'), []);
  assert.match(root.textContent, /只有水/);
  const reads = calls.length;
  click('山顶');
  assert.match(root.textContent, /去看星星/);
  click('河滩');
  assert.equal(root.all('summary').at(-1).textContent, '打开');
  enter(0, '下一封信');
  click('回到起点');
  assert.equal(root.all('button').find(n => n.textContent === '河滩')['aria-pressed'], 'true');
  click('下一页');
  assert.equal(root.all('textarea')[0].value, '下一封信');
  enter(1, '喜欢山色');
  assert.equal(calls.length, reads);
  await click('保存给睦睦');
  assert.deepEqual(calls.at(-1), {action:'studio_submit', change:true, value:{slug, version:2, page:2,
    answers:{path:2, letter:'下一封信'}, feedback:'喜欢山色'}});
  await click('互动 · 第 1 版');
  assert.equal(root.all('textarea')[0].value, '');
  assert.doesNotMatch(root.textContent, /下一封信|去看星星/);
  await click('互动 · 第 2 版');
  assert.deepEqual(root.all('textarea').map(n => n.value), ['下一封信', '喜欢山色']);
  ctx.revoked = true;
  enter(1, '换个颜色');
  await assert.rejects(click('保存给睦睦'), /撤回/);
  assert.equal(root.all('textarea').length, 0);
  assert.doesNotMatch(root.textContent, /小路|河滩/);
});

test('a signed media read never accepts a source URL and a revoked refresh stops playback in the mounted page', async () => {
  const {root, load, ctx, urls, revoked, calls, enter, click} = gallery(direct, 'a'.repeat(201), 'video', 'video/mp4');
  await load();
  const video = root.all('video')[0];
  assert.equal(video.src, 'blob:local/1');
  assert.equal(await urls[0].text(), 'a'.repeat(201));
  assert.deepEqual(calls.slice(1).map(call => call.value.offset), [0, 61, 122, 183]);
  enter(0, '片尾');
  await click('保存给睦睦');
  assert.deepEqual(calls.at(-1).value, {slug, version:2, feedback:'片尾'});
  ctx.content = new Node('fieldset');
  ctx.revoked = true;
  await assert.rejects(load(), /撤回/);
  assert.equal(video.paused, true);
  assert.deepEqual(revoked, ['blob:local/1']);
  assert.equal(root.all('video').length, 0);
});

test('reject invalid launch targets, ambiguous chunks, and executable media without rendering', async () => {
  for (const query of [direct + 'x', direct.replace(slug, '../x'), direct.replace('version=2', 'version=0')]) {
    const {load, calls} = gallery(query);
    await assert.rejects(load(), /链接无效/);
    assert.deepEqual(calls, []);
  }
  const broken = gallery();
  broken.ctx.badChunk = true;
  await assert.rejects(broken.load(), /不完整/);
  const svg = gallery(direct, '<svg onload="alert(1)"/>', 'image', 'image/svg+xml');
  await assert.rejects(svg.load(), /不支持/);
  assert.deepEqual(svg.urls, []);
  const script = gallery(direct, JSON.stringify({pages:[{title:'x', blocks:[{type:'script', text:'alert(1)'}]}]}));
  await assert.rejects(script.load(), /不支持/);
  assert.equal(script.root.textContent, '');
});
