(() => {
  'use strict';

  const kinds = { '': '全部', document: '文件', photo: '图片', video: '视频' };
  let state;

  function resend(item) {
    confirmAction('重发到当前会话？', item.name, '重发', () => run(async () => {
      await api('artifactResend', item.id, true);
      await load('artifacts');
      return '已重发到当前会话。';
    }, true));
  }

  async function show(kind, search, cursors) {
    const before = cursors.at(-1) || '';
    const data = await api('artifacts', JSON.stringify({ kind, search, before }));
    state = { kind, search, cursors, thread: home.thread, generation: home.generation };

    const input = el('input', '');
    input.type = 'search';
    input.placeholder = '搜索文件名';
    input.setAttribute('aria-label', input.placeholder);
    input.maxLength = 160;
    input.value = search;
    const find = next => run(() => show(next, input.value.trim(), []));
    const form = el('form', 'artifact-search', input, el('button', 'primary', '搜索'));
    form.onsubmit = event => { event.preventDefault(); find(kind); };
    const filters = el('div', 'actions artifact-filters');
    for (const [value, label] of Object.entries(kinds)) {
      const option = button('', () => find(value), label);
      option.setAttribute('aria-pressed', String(value === kind));
      filters.append(option);
    }
    const style = el('style', '');
    style.textContent = `
      .artifact-search { display: flex; gap: 8px; margin-bottom: 10px }
      .artifact-search input { flex: 1; margin: 0 }
      .artifact-search button { width: auto; padding-inline: 16px }
      .artifact-filters.actions { padding-inline: 0 }
      .artifact-filters button[aria-pressed=true] { background: var(--fill); color: var(--on-fill) }
      .artifact-list .copy { overflow-wrap: anywhere }
      .artifact-list .row > button { flex: none; padding: 0 8px; color: var(--accent) }
    `;
    const list = card();
    list.className = 'artifact-list';
    for (const item of data.items) {
      const when = new Date(item.delivered * 1000).toLocaleString('zh-CN', {
        year: 'numeric', month: 'numeric', day: 'numeric', hour: '2-digit', minute: '2-digit'
      });
      const detail = `${kinds[item.kind]} · ${when}`;
      const row = el('div', 'row', copy(item.name, item.canResend ? detail : `${detail} · 仅记录`));
      if (item.canResend) {
        const send = button('', () => resend(item), '重发');
        send.setAttribute('aria-label', `重发 ${item.name}`);
        row.append(send);
      }
      list.append(row);
    }
    if (!data.items.length) {
      list.append(text(search || kind ? '没有找到符合条件的成果。' : '当前会话还没有可查看的成果。'));
    }
    content.replaceChildren(style, form, filters, list);
    if (cursors.length || data.next) {
      const pager = el('div', 'actions pager');
      if (cursors.length) pager.append(button('', () => run(() => show(kind, search, cursors.slice(0, -1))), '上一页'));
      if (data.next) pager.append(button('', () => run(() => show(kind, search, [...cursors, data.next])), '下一页'));
      content.append(pager);
    }
    content.append(note('只显示睦睦在当前会话发出的附件。部分早期记录无法重发，可在聊天里按文件名查找。'));
    window.scrollTo(0, 0);
  }

  window.panelPages.artifacts = async function () {
    if (state && state.thread === home.thread && state.generation === home.generation) {
      await show(state.kind, state.search, state.cursors);
    } else {
      await show('', '', []);
    }
  };
})();
