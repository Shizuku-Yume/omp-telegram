(() => {
  'use strict';

  const actions = (...buttons) => el('div', 'actions', ...buttons);
  const date = seconds => seconds ? new Date(seconds * 1000).toLocaleString('zh-CN', {dateStyle:'short', timeStyle:'short'}) : '';
  const change = (target, action, value) => run(async () => {
    const result = await api(action, typeof value === 'string' ? value : value ? JSON.stringify(value) : '', true);
    await load(target);
    return result.message;
  }, true);

  function editor(host, title, value, multiline, submit) {
    const input = el(multiline ? 'textarea' : 'input', '');
    input.value = value;
    input.setAttribute('aria-label', title);
    input.placeholder = multiline ? '输入普通文本' : '留空恢复原名';
    const body = el('div', '', note(title), input, actions(
      button('', () => body.remove(), '取消'),
      button('', () => submit(input.value.trim()), '保存')
    ));
    host.querySelector('[data-editor]')?.remove();
    body.dataset.editor = '';
    host.append(body);
    input.focus();
  }

  const inherit = () => confirmAction('带着摘要新建会话?', '睦睦会总结当前对话，再切换到新会话。原会话仍可恢复，不会复制全部消息和附件。可能需要几分钟。', '交接并新建', () => change('context', 'inherit'));

  window.panelPages.sessions = async function () {
    const entries = await api('sessions');
    const current = entries.find(s => s.current);
    const topic = home.topics.find(t => t.id === home.thread);
    const top = actions(button('', () => openPage('context'), '上下文与交接'));
    if (topic?.url && /^https:\/\/t\.me\//.test(topic.url)) top.append(button('', () => {
      const telegram = window.Telegram?.WebApp;
      if (telegram?.openTelegramLink) telegram.openTelegramLink(topic.url);
      else window.open(topic.url, '_blank', 'noopener,noreferrer');
    }, '回到话题'));
    const start = card(text(current ? `当前 · ${current.name}` : '还没有会话'), top);
    if (current && home.running) start.append(actions(button('', inherit, '带着摘要新建')));
    content.append(start, button('primary', () => confirmAction('新建空白会话?', '切换到空白会话，原会话仍可恢复。', '新建', () => sessionChange('new')), icon('plus'), '新建空白会话'));

    const search = el('input', '');
    search.type = 'search';
    search.placeholder = '搜索名称或最近一条消息';
    search.setAttribute('aria-label', '搜索会话');
    const list = el('div', '');
    let starred = false;
    const toggle = button('', () => { starred = !starred; render(); });
    function render() {
      const query = search.value.trim().toLowerCase();
      toggle.textContent = starred ? '显示全部' : '只看收藏';
      toggle.setAttribute('aria-pressed', String(starred));
      list.replaceChildren();
      for (const s of entries) {
        if ((starred && !s.favorite) || ![s.name,s.title,s.preview,s.id].some(v => v?.toLowerCase().includes(query))) continue;
        const row = card(text(s.name));
        const meta = [s.current && (home.running ? '当前' : '已关闭'),s.favorite && '已收藏',date(s.lastActive)].filter(Boolean);
        if (meta.length) row.append(note(meta.join(' · ')));
        if (s.preview) row.append(text(s.preview));
        const controls = actions(
          button('', () => change('sessions', 'sessionFavorite', {id:s.id, favorite:!s.favorite}), s.favorite ? '取消收藏' : '收藏'),
          button('', () => editor(row, '面板名称 · 最多 60 字，留空恢复原名', s.alias || '', false, alias => change('sessions', 'sessionRename', {id:s.id, alias})), '改名')
        );
        if (!s.current || !home.running) controls.append(button('', () => confirmAction('恢复这段会话?', s.name, '恢复', () => sessionChange('resume', s.id)), '恢复'));
        row.append(controls);
        list.append(row);
      }
      if (!list.childElementCount) list.append(note(starred ? '没有匹配的收藏' : '没有匹配的会话'));
    }
    entries.sort((a,b) => Number(b.current)-Number(a.current) || Number(b.favorite)-Number(a.favorite) || (b.lastActive || 0)-(a.lastActive || 0));
    search.oninput = render;
    content.append(heading('历史会话'), search, actions(toggle), list);
    render();
  };

  window.panelPages.context = async function () {
    const data = await api('context');
    const history = data.history;
    const info = card();
    if (data.message) info.append(text(data.message));
    if (data.recoverOld) info.append(actions(button('', () => confirmAction('恢复原会话?', '只恢复交接前的会话，不会重做交接，也不会选择未经确认的新会话。', '恢复原会话', () => change('context', 'recoverOld', data.recoverOld)), '恢复原会话')));
    else if (data.working) info.append(note('完成后会自动刷新。'));
    else if (!home.running) info.append(text('请先新建或恢复会话。'));
    else if (data.busy) info.append(note('会话忙，请稍后刷新。'));
    else {
      try {
        const status = await api('status');
        info.append(text('上下文用量 · ' + (status.context || '暂无数据')));
      } catch (error) {
        if (!(error instanceof PanelError) || !error.message) throw error;
        info.append(note('暂时无法读取用量。'));
      }
      info.append(note('压缩会缩短上下文；交接会生成摘要。两者都保留当前会话，可能需要几分钟。'), actions(
        button('', () => confirmAction('压缩上下文?', '部分旧消息会由摘要代替，原始记录仍保留。', '压缩', () => change('context','compact')), '压缩'),
        button('', () => confirmAction('生成交接摘要?', '睦睦会总结当前对话，接下来仍留在这个会话。', '交接', () => change('context','handoff')), '交接')
      ), actions(button('', inherit, '带着摘要新建')));
    }
    content.append(info, heading('压缩与交接记录'));
    const rows = card();
    for (const event of (history.events || []).reverse()) {
      const details = [event.handoff ? '交接' : '压缩', date(event.at)];
      if (event.tokensBefore) details.push(`此前 ${event.tokensBefore.toLocaleString()} tokens`);
      rows.append(text(details.filter(Boolean).join(' · ')));
    }
    if (!rows.childElementCount) rows.append(text(history.available ? '暂无记录' : '暂无可读取的会话记录'));
    content.append(rows);
    if (history.partial) content.append(note('仅显示最近可读取的记录，最多 50 条。'));
    if (data.working) {
      const refreshWhenVisible = () => {
        if (!info.isConnected || page !== 'context') return;
        if (document.hidden || content.disabled) { setTimeout(refreshWhenVisible, 2500); return; }
        run(() => load('context'));
      };
      setTimeout(refreshWhenVisible, 3000);
    }
  };

  window.panelPages.queue = async function () {
    const data = await api('queue');
    const {items, pending, revision} = data;
    const label=home.oneShot?'临时模型任务执行中':data.active || (home.busy ? '任务执行中' : '当前没有运行中的任务');
    const current=card(text(label),actions(button('', () => openPage(home.oneShot?'models':'timeline'), home.oneShot?'查看临时任务':'任务历史')));
    content.append(heading('当前任务'),current);
    if (items.length) content.append(heading(`等待中 · ${items.length}`));
    items.forEach((item, i) => {
      const {id, text:value} = pending[i];
      const update = (action, fields) => change('queue', action, {revision,id,...fields});
      const row = card(text(`${i+1}. ${item}`));
      const controls = actions();
      if (value) {
        controls.append(button('', () => editor(row, '编辑待发送的普通文本', value, true, text => update('queueEdit', {text})), '编辑'));
        if (pending[i-1]?.text) controls.append(button('', () => update('queueMove', {delta:-1}), '上移'));
        if (pending[i+1]?.text) controls.append(button('', () => update('queueMove', {delta:1}), '下移'));
      }
      controls.append(button('remove', () => confirmAction('取消这项任务?', item, '取消任务', () => update('queueCancel'), true), '取消'));
      row.append(controls);
      content.append(row);
    });
    const input = el('textarea', '');
    input.placeholder = '输入后续任务';
    input.setAttribute('aria-label', input.placeholder);
    input.value = draft;
    const add = button('primary', () => sessionChange('followup', draft.trim()), icon('plus'), '加入队列');
    input.oninput = () => { draft = input.value; add.disabled = !draft.trim(); };
    input.oninput();
    content.append(heading('后续任务'), input, add);
    if (home.busy || data.active || items.length || home.queued) {
      content.append(button('danger', () => confirmAction('停止并清空队列?', '当前任务将被中断，等待中的任务也会移除。', '停止并清空', () => sessionChange('stop'), true), '停止并清空队列'));
    }
    // Never replace an in-progress edit, draft or confirmation. Revision
    // checks on the server still fence a stale action between samples.
    async function refreshQueue() {
      if (!current.isConnected || page!=='queue') return;
      const idle=()=>!document.hidden && !dialog.open && !content.disabled && !content.contains(document.activeElement) && !content.querySelector('[data-editor]') && !draft;
      if (idle()) {
        try {
          const next=await api('queue');
          if (idle() && current.isConnected && (next.revision!==revision || next.active!==data.active || next.once!==data.once)) {
            run(()=>load('queue'));return;
          }
        } catch (e) { if (refresh.hidden) return; }
      }
      setTimeout(refreshQueue,3500);
    }
    setTimeout(refreshQueue,3500);
  };
})();
