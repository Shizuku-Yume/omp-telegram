(() => {
  'use strict';

  const kinds = { '': '全部', document: '文件', photo: '图片', video: '视频', link: '链接' };
  let state;

  function resend(item) {
    confirmAction('重发到当前会话？', item.name, '重发', () => run(async () => {
      await api('artifactResend', item.id, true);
      await load('artifacts');
      return '已重发到当前会话。';
    }, true));
  }

  async function show(kind, search, cursors, task = '') {
    const before = cursors.at(-1) || '';
    const data = await api('artifacts', JSON.stringify({ kind, search, before, task }));
    state = { kind, search, cursors, task, thread: home.thread, generation: home.generation };

    const input = el('input', '');
    input.type = 'search';
    input.placeholder = '搜索成果名称';
    input.setAttribute('aria-label', input.placeholder);
    input.maxLength = 160;
    input.value = search;
    const find = next => run(() => show(next, input.value.trim(), [], task));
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
      .artifact-filters.actions { padding-inline: 0; flex-wrap: wrap }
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
      if (!task && item.task) {
        row.append(button('', () => run(() => show('', '', [], item.task)), '同任务'));
      }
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
    content.replaceChildren(style);
    if (task) {
      content.append(heading('本次任务成果'), el('div', 'actions',
        button('', () => run(() => show('', '', [])), '全部成果'),
        button('', () => openPage('timeline'), '任务轨迹')));
    }
    content.append(form, filters, list);
    if (cursors.length || data.next) {
      const pager = el('div', 'actions pager');
      if (cursors.length) pager.append(button('', () => run(() => show(kind, search, cursors.slice(0, -1), task)), '上一页'));
      if (data.next) pager.append(button('', () => run(() => show(kind, search, [...cursors, data.next], task)), '下一页'));
      content.append(pager);
    }
    content.append(note('只列出当前话题的成果。重发会把原附件或链接送回这里。排队中的成果确认送达后才出现，可稍后刷新。'));
    window.scrollTo(0, 0);
  }

  window.panelPages.openTaskArtifacts = async function (task) {
    state = { kind: '', search: '', cursors: [], task, thread: home.thread, generation: home.generation };
    await load('artifacts');
  };

  window.panelPages.artifacts = async function () {
    if (state && state.thread === home.thread && state.generation === home.generation) {
      await show(state.kind, state.search, state.cursors, state.task);
    } else {
      await show('', '', []);
    }
  };
})();
