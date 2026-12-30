(() => {
  'use strict';

  const kinds = {text:'文字', web:'互动', image:'画作', audio:'音频', video:'视频'};
  const types = new Map([
    ['text/plain', 'text'], ['application/json', 'web'], ['image/png', 'image'],
    ['image/jpeg', 'image'], ['image/webp', 'image'], ['audio/mpeg', 'audio'], ['video/mp4', 'video']
  ]);
  let current;
  const style = () => el('style', '', `
    .studio { display:grid; grid-template-columns:minmax(0,1fr); gap:11px }
    .studio section + section { margin:0 }
    .studio .note { margin-block:0 }
    .studio .actions { padding:0; flex-wrap:wrap }
    .studio .actions button { min-width:76px }
    .studio .actions button:disabled { opacity:.45 }
    .studio .sheet { display:grid; grid-template-columns:minmax(0,1fr); gap:15px; padding:16px }
    .studio .sheet .text { padding:0; border:0; line-height:1.8 }
    .studio .sheet h2 { margin:0; font-size:20px; font-weight:650; color:var(--ink) }
    .studio img,.studio video,.studio audio { display:block; width:100%; max-height:62vh; object-fit:contain; border-radius:11px }
    .studio summary { color:var(--accent); cursor:pointer; padding:12px 0 }
    .studio details { border-block:1px solid var(--line) }
    .studio details[open] { padding-bottom:12px }
    .studio label { display:block; font-weight:500 }
    .studio textarea { background:var(--page); margin:7px 0 0; font-weight:400; min-height:76px }
    .studio legend { padding:0 0 7px; font-weight:550 }
    .studio .answer { border-radius:12px; padding:10px 12px; min-height:46px; background:var(--page); width:100%; text-align:left }
    .studio .answer + .answer { margin-top:6px }
    .studio .answer[aria-pressed=true] { background:var(--fill); color:var(--on-fill) }
    .studio .reply:not(:empty) { padding-top:10px; color:var(--accent); white-space:pre-wrap }
    .studio .sheet .row { padding:8px 0 }
    .studio .folio { display:flex; align-items:center; justify-content:space-between; gap:8px; color:var(--muted); font-size:14px }
    .studio .folio button { padding:0 6px; color:var(--accent) }
    .studio .folio button:disabled { color:var(--muted); opacity:.55 }
  `);

  function close() {
    current?.player?.pause();
    for (const url of current?.urls || []) URL.revokeObjectURL(url);
    current = undefined;
  }
  window.panelPages.closeStudio = close;

  function mount(view, ...children) {
    close();
    current = view;
    content.replaceChildren(style(), el('div', 'studio', ...children));
    window.scrollTo(0, 0);
  }

  const browse = offset => run(() => list(offset));
  const returnButton = offset => button('', () => browse(offset), '所有作品');
  const date = at => new Date(at).toLocaleDateString('zh-CN');
  const describe = item => `${kinds[item.format]} · 第 ${item.version} 版 · ${date(item.at)}`;

  async function request(action, value, change = false) {
    try {
      return await api(action, JSON.stringify(value), change);
    } catch (error) {
      // The shell normally preserves the last confirmed page on refresh errors.
      // A revoked snapshot must be removed even when a replacement is staged.
      if (error.code === 'work_unavailable' && current) {
        close();
        screen.replaceChildren(card(text('这份作品已不再展示。'), el('div', 'actions', returnButton(0))));
      }
      throw error;
    }
  }

  async function list(offset) {
    const {items, nextOffset} = await request('studio_list', {offset});
    const rows = card();
    for (const item of items) {
      rows.append(button('row', () => open(item.slug, item.version, offset),
        copy(item.title, describe(item)), icon('next')));
    }
    if (!items.length) rows.append(text('这里还没有展示中的作品。'));
    const pager = el('div', 'actions');
    if (offset) pager.append(button('', () => browse(Math.max(0, offset - 12)), '上一页'));
    if (nextOffset != null) pager.append(button('', () => browse(nextOffset), '下一页'));
    mount({offset}, note('这里是睦睦选来与你分享的作品。'), rows, pager);
  }

  function invalid() { throw new PanelError('作品内容不完整或格式不支持。'); }

  function copyBytes(binary, bytes, offset) {
    if (!binary.length || offset + binary.length > bytes.length) invalid();
    for (let i = 0; i < binary.length; i++) bytes[offset + i] = binary.charCodeAt(i);
  }

  async function read(item) {
    const {slug, version, size, format, mime} = item;
    if (!types.has(mime) || types.get(mime) !== format || !Number.isInteger(size) || size <= 0 || size > 12 * 1024 * 1024) invalid();
    const bytes = new Uint8Array(size);
    let offset = 0;
    while (offset < size) {
      const {base64, nextOffset} = await request('studio_chunk', {slug, version, offset});
      const chunk = atob(base64);
      copyBytes(chunk, bytes, offset);
      offset += chunk.length;
      if (offset === size ? nextOffset != null : nextOffset !== offset) invalid();
      if (offset < size) inform(`正在打开作品… ${Math.floor(offset * 100 / size)}%`);
    }
    return bytes;
  }

  function media(view, bytes, mime, label) {
    const image = mime.startsWith('image/');
    const node = el(image ? 'img' : mime === 'audio/mpeg' ? 'audio' : 'video', '');
    if (image) node.alt = label;
    else {
      view.player = node;
      node.controls = node.playsInline = node.disableRemotePlayback = true;
      node.setAttribute('aria-label', label);
    }
    node.onerror = () => node.replaceWith(note('当前设备无法显示这份作品。'));
    node.src = URL.createObjectURL(new Blob([bytes], {type:mime}));
    view.urls.push(node.src);
    return node;
  }

  function field(label, value, update) {
    const box = el('textarea', '');
    box.rows = 2;
    box.autocomplete = 'off';
    box.spellcheck = false;
    box.value = value;
    box.oninput = () => {
      if (box.value.length > 500) box.value = Array.from(box.value).slice(0, 500).join('');
      update(box.value.trim());
    };
    return el('label', '', label, box);
  }

  // Only native controls and local page numbers are interpreted. Authored
  // strings are text nodes, never element names, styles, URLs or event handlers.
  function book(view, pages, state, changed) {
    if (!Array.isArray(pages) || !pages.length || pages.length > 16) invalid();
    const sheet = el('section', 'sheet');
    const pictures = new Map();
    const set = (id, value) => {
      if (value) state.answers[id] = value;
      else delete state.answers[id];
      changed();
    };
    function turn(number, reply = '') {
      if (!Number.isInteger(number) || !pages[number - 1]) invalid();
      const {title, blocks} = pages[number - 1];
      if (!Array.isArray(blocks) || !blocks.length || blocks.length > 24) invalid();
      if (state.page !== number && (state.feedback || Object.keys(state.answers).length)) changed();
      state.page = number;
      sheet.replaceChildren(el('h2', '', title));
      if (reply) sheet.append(text(reply));
      for (const block of blocks) {
        const {type, label, id, goto} = block;
        if (type === 'text') sheet.append(text(block.text));
        else if (type === 'image') {
          if (!pictures.has(block)) {
            if (pictures.size >= 8) invalid();
            const binary = atob(block.base64);
            const bytes = new Uint8Array(binary.length);
            copyBytes(binary, bytes, 0);
            const mime = bytes[0] === 137 ? 'image/png' : bytes[0] === 255 ? 'image/jpeg' : invalid();
            pictures.set(block, media(view, bytes, mime, label));
          }
          sheet.append(pictures.get(block));
        } else if (type === 'reveal') {
          sheet.append(el('details', '', el('summary', '', label), text(block.text)));
        } else if (type === 'note') {
          sheet.append(field(label, state.answers[id] || '', value => set(id, value)));
        } else if (type === 'jump') {
          sheet.append(button('answer', () => turn(goto), label, ' →'));
        } else if (type === 'choice') {
          if (!Array.isArray(block.options) || block.options.length < 2 || block.options.length > 8) invalid();
          const response = el('p', 'reply');
          response.setAttribute('aria-live', 'polite');
          const options = block.options.map((option, i) => button('answer', () => {
            set(id, i + 1);
            if (option.goto) turn(option.goto, option.reply);
            else highlight();
          }, option.label));
          function highlight() {
            const selected = state.answers[id];
            options.forEach((option, i) => option.setAttribute('aria-pressed', String(selected === i + 1)));
            response.textContent = block.options[selected - 1]?.reply || '';
          }
          highlight();
          sheet.append(el('fieldset', '', el('legend', '', label), ...options, response));
        } else invalid();
      }
      if (pages.length > 1) {
        const prev = button('', () => turn(number - 1), '上一页');
        const next = button('', () => turn(number + 1), '下一页');
        prev.disabled = number === 1;
        next.disabled = number === pages.length;
        sheet.append(el('div', 'folio', prev, `${number} / ${pages.length}`, next));
      }
      if (sheet.isConnected) window.scrollTo(0, 0);
    }
    turn(state.page);
    return sheet;
  }

  function feedback(view, state, saved) {
    const submit = button('primary', () => {
      const {slug, version} = view;
      if (new TextEncoder().encode(JSON.stringify(state.answers)).length > 8192) {
        return inform('回答合起来太长了，请精简后再保存。', true);
      }
      const payload = {slug, version};
      if (view.interactive) Object.assign(payload, {page:state.page, answers:state.answers});
      if (state.feedback) payload.feedback = state.feedback;
      return run(async () => {
        const result = await request('studio_submit', payload, true);
        if (!result.saved) throw new PanelError('未能确认保存结果，请刷新核对。');
        submit.disabled = true;
        status.textContent = '已保存，睦睦可以看到这一版的回应。';
        return '已保存。';
      }, true);
    }, '保存给睦睦');
    const status = el('small', '', saved ? '已载入上次的回应。再次保存会替换它。' : '保存后，睦睦可以看到这一版的回应。');
    submit.disabled = true;
    view.changed = () => {
      submit.disabled = !state.feedback && !Object.keys(state.answers).length;
      status.textContent = view.interactive ? '保存会把各页的回答和留言一起交给睦睦。离开或刷新会丢失未保存的修改。' : '尚未保存。离开或刷新会丢失修改。';
    };
    return el('section', 'sheet', field('想对睦睦说的话', state.feedback, value => {
      state.feedback = value;
      view.changed();
    }), status, submit);
  }

  const open = (slug, version, offset) => run(() => detail(slug, version, offset));
  async function detail(slug, version, offset) {
    const data = await request('studio_detail', {slug, version});
    const item = data.versions.find(v => v.version === version);
    if (data.slug !== slug || data.version !== version || item?.slug !== slug) invalid();
    const bytes = await read(item);
    const {submission} = data;
    const state = {answers:Object.assign(Object.create(null), submission?.answers), page:submission?.page || 1, feedback:submission?.feedback || ''};
    const view = {slug, version, offset, urls:[], interactive:item.format === 'web'};
    const response = feedback(view, state, submission);
    const top = el('section', 'sheet', el('strong', '', data.title), el('small', '', describe(item)));
    if (item.note) top.append(text(item.note));
    if (data.versions.length > 1) {
      const versions = el('details', '', el('summary', '', '创作过程 · 查看其他版本'));
      for (const other of data.versions) {
        const row = button('row', () => open(slug, other.version, offset), copy(describe(other), other.note));
        if (other.version === version) { row.disabled = true; row.append(icon('check')); }
        versions.append(row);
      }
      top.append(versions);
    }
    let work;
    if (view.interactive || item.format === 'text') {
      const value = new TextDecoder('utf-8', {fatal:true}).decode(bytes);
      if (view.interactive) {
        try { work = book(view, JSON.parse(value).pages, state, view.changed); }
        catch { for (const url of view.urls) URL.revokeObjectURL(url); invalid(); }
      } else work = card(text(value));
    } else work = el('section', 'sheet', media(view, bytes, item.mime, data.title));
    mount(view, el('div', 'actions', returnButton(offset)), top, work, response);
  }

  window.panelPages.studio = async () => {
    if (launch.get('page') === 'studio' && (launch.has('slug') || launch.has('version'))) {
      const slug = launch.get('slug'), raw = launch.get('version');
      if (!/^[0-9a-f]{16}$/.test(slug) || !/^[1-9]\d*$/.test(raw) || !Number.isSafeInteger(Number(raw))) {
        throw new PanelError('作品链接无效。');
      }
      await detail(slug, Number(raw), 0);
    } else if (current?.slug) await detail(current.slug, current.version, current.offset);
    else await list(current?.offset || 0);
  };
})();
