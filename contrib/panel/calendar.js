(() => {
  'use strict';
  const groups = {today:'今天', tomorrow:'明天', future:'以后', completed:'已完成'};
  const repeats = {none:'不重复', daily:'每天', weekly:'每周', monthly:'每月'};
  const statuses = {planned:'待提醒', due:'已到时间', sent:'已送达', processed:'已处理，待确认', retry:'未发出，等待重试',
    unknown:'送达未确认', rejected:'被拒收，已停止重试', checked:'核对消息已送达，原提醒送达未确认', missed:'未发出', done:'已完成', cancel:'已取消'};
  const style = el('style', '');
  style.textContent = `
    .cal-grid {display:grid;grid-template-columns:repeat(7,minmax(0,1fr));text-align:center;padding:0 6px 8px}
    .cal-grid button {position:relative;border-radius:12px;font-size:15px}
    .cal-grid small {padding-bottom:5px;font-size:12px}
    .cal-grid .cal-dot:after {content:'';position:absolute;bottom:4px;left:calc(50% - 2px);background:var(--accent);border-radius:50%;width:5px;height:5px}
    .cal-grid [aria-current=date] {color:var(--accent);font-weight:bold}
    .cal-grid [aria-pressed=true],.cal-tabs [aria-pressed=true] {background:var(--tint);color:var(--accent);font-weight:600}
    .cal-month,.cal-tabs {display:flex;align-items:center;justify-content:space-between}
    .cal-month button {min-width:46px;color:var(--accent);font-size:21px}
    .cal-tabs {gap:3px;margin:12px 0}
    .cal-tabs button {flex:1;border-radius:12px;background:var(--card);font-size:14px;padding:6px 0}
    .cal-tabs small {font-size:12px;margin:0;color:inherit}
    .cal-edit label {display:block;margin:12px 0 4px;font-size:14px}
    .cal-edit select {width:100%;padding:0 12px;border-radius:13px;background:var(--card)}
    .cal-edit input,.cal-edit textarea,.cal-edit select {display:block;margin:5px 0 0;font-size:16px;max-width:100%}
    .cal-edit .primary {margin-top:18px}
    .cal-entry .actions {display:grid;grid-template-columns:repeat(2,minmax(0,1fr))}
    .cal-entry .text {padding-top:0}
  `;
  document.head.append(style);
  const asDate = day => new Date(day + 'T00:00:00Z');
  const dayKey = d => d.toISOString().slice(0, 10);
  const stamp = iso => iso.slice(0, 16).replace('T', ' ');
  const whenLabel = iso => stamp(iso) + ' · 周' + '日一二三四五六'[asDate(iso.slice(0, 10)).getUTCDay()];
  const browse = payload => run(() => show(payload));
  const mutate = (action, payload) => run(async () => {
    const result = await api('calendar_' + action, JSON.stringify(payload), true);
    await load('reminders');
    return result.message;
  }, true);

  function monthGrid(data) {
    const date = asDate(data.month + '-01');
    const move = amount => {
      const next = new Date(date);
      next.setUTCMonth(next.getUTCMonth() + amount);
      browse({month:dayKey(next).slice(0, 7), group:data.group});
    };
    const prev = button('', () => move(-1), '‹'), next = button('', () => move(1), '›');
    prev.setAttribute('aria-label', '上个月');
    next.setAttribute('aria-label', '下个月');
    prev.disabled = data.month === '0001-01';
    next.disabled = data.month === '9999-12';
    const grid = el('div', 'cal-grid');
    for (const day of '一二三四五六日') grid.append(el('small', '', day));
    for (let n = (date.getUTCDay() + 6) % 7; n > 0; n--) grid.append(el('span', ''));
    const month = date.getUTCMonth();
    while (date.getUTCMonth() === month) {
      const key = dayKey(date), count = data.days[key] || 0;
      const day = button(count ? 'cal-dot' : '', () => browse({date:key, month:data.month}), String(date.getUTCDate()));
      day.setAttribute('aria-label', `${key} · ${count} 条提醒`);
      if (key === data.now.slice(0, 10)) day.setAttribute('aria-current', 'date');
      day.setAttribute('aria-pressed', String(key === data.date));
      grid.append(day);
      date.setUTCDate(date.getUTCDate() + 1);
    }
    return card(el('div', 'cal-month', prev, `${data.month.slice(0, 4)} 年 ${month + 1} 月`, next), grid);
  }

  function edit(data, item, later = false) {
    const form = el('div', 'cal-edit');
    const body = el('textarea', ''), when = el('input', ''), repeat = el('select', '');
    body.value = item?.text || '';
    body.placeholder = '写下到时想收到的话';
    when.type = 'datetime-local';
    const original = item?.when.slice(0, 16) || '';
    const defaultAt = data.defaultTime.slice(0, 16);
    when.min = later && original > data.now.slice(0, 16) ? original : data.now.slice(0, 16);
    when.value = original > when.min ? original : defaultAt;
    if (!item && data.date > data.now.slice(0, 10)) when.value = data.date + 'T09:00';
    if (later) {
      const next = new Date(when.min + ':00Z');
      next.setUTCMinutes(next.getUTCMinutes() + 30);
      when.value = next.toISOString().slice(0, 16);
    }
    const title = later ? '推迟这次提醒' : item ? '修改提醒' : '添加提醒';
    form.append(heading(title));
    if (later) form.append(card(text(item.text)), note('原定 ' + whenLabel(item.when)));
    else form.append(el('label', '', '提醒内容', body));
    form.append(el('label', '', '日期与时间（北京时间）', when));
    if (!later) {
      for (const [value, label] of Object.entries(repeats)) repeat.append(new Option(label, value));
      repeat.value = item?.repeat || 'none';
      const hint = note('');
      repeat.onchange = () => {
        hint.hidden = repeat.value === 'none';
        hint.textContent = repeat.value === 'monthly' ? '遇到短月会在月底提醒，之后恢复原日期。' : '从所选日期开始，按同一时间提醒。';
      };
      repeat.onchange();
      form.append(el('label', '', '重复', repeat), hint);
    } else if (item.repeat !== 'none') {
      form.append(note('只推迟这次，期间错过的重复提醒不会补发。'));
    }
    const submit = () => {
      if (!when.value || when.value <= when.min) return run(() => { throw new PanelError('请选择更晚的时间。'); });
      const payload = {when:when.value};
      if (item) payload.id = item.id;
      if (!later) {
        payload.text = body.value.trim();
        payload.repeat = repeat.value;
        if (!payload.text || [...payload.text].length > 1800) return run(() => { throw new PanelError('请写 1 至 1800 字提醒。'); });
      }
      mutate(later ? 'later' : 'save', payload);
    };
    form.append(button('primary', submit, later ? '确认推迟' : '保存提醒'),
      button('row', () => render(data), '放弃修改'));
    content.replaceChildren(form);
    window.scrollTo(0, 0);
    (later ? when : body).focus();
  }

  function entry(data, item) {
    const history = data.group === 'completed', recurring = item.repeat !== 'none';
    const status = statuses[item.status] + (item.delivered && !['sent','checked'].includes(item.status) ? ' · 已送达' : '');
    let detail = (item.kind === 'due' ? '截止' : '提醒') + ' · ' + repeats[item.repeat] + ' · ' + status;
    if (item.retryAt) detail += ' · ' + item.retryAt;
    if (item.checkAt) detail += ' · ' + item.checkAt + ' 将发一次核对消息';
    const box = card(el('div', 'row', copy(whenLabel(item.when), detail)), text(item.text));
    box.className = 'cal-entry';
    if (history && !item.actionable) return box;
    const actions = el('div', 'actions');
    if (!history) actions.append(button('', () => edit(data, item), '修改'));
    if (!history && ['unknown','rejected'].includes(item.status)) {
      box.append(note(item.status === 'unknown' ? '可能已经收到。已处理可点完成；确认需要时再重发。' : '请先检查机器人权限或修改提醒。'));
      actions.append(button('', () => confirmAction('重新发送这次提醒？', '原消息可能已送达，重发可能重复。', '确认重发',
        () => mutate('later', {id:item.id, resend:true})), '重新发送'));
    }
    const done = recurring ? '完成这次' : '完成';
    const cancel = recurring ? '取消重复提醒' : '取消提醒';
    actions.append(button('', () => edit(data, item, true), '推迟'),
      button('', () => confirmAction(done + '？', whenLabel(item.when) + (recurring ? '\n下次仍会提醒。' : ''), done,
        () => mutate('done', {id:item.id})), done),
      button('remove', () => confirmAction(cancel + '？', recurring ? '将停止这条提醒的所有后续安排。' : whenLabel(item.when), cancel,
        () => mutate('cancel', {id:item.id}), true), cancel));
    box.append(actions);
    return box;
  }

  function render(data) {
    const tabs = el('div', 'cal-tabs');
    for (const [group, label] of Object.entries(groups)) {
      const tab = button('', () => browse({group}), label, el('small', '', String(data.counts[group])));
      tab.setAttribute('aria-pressed', String(!data.date && data.group === group));
      tabs.append(tab);
    }
    content.replaceChildren(monthGrid(data), tabs, button('primary', () => edit(data), '添加提醒'));
    const scope = data.date || ({today:'今天与之前待处理的提醒', tomorrow:'明天', future:'后天起', completed:'最近的完成、送达与取消记录'})[data.group];
    content.append(heading(scope + ' · 北京时间'));
    if (!data.items.length) content.append(card(text(data.group === 'completed' ? '还没有记录。' : '这里没有提醒。')));
    for (const item of data.items) content.append(entry(data, item));
    const pager = el('div', 'actions pager');
    const turn = offset => browse({group:data.group, month:data.month, date:data.date, offset});
    if (data.offset) pager.append(button('', () => turn(data.offset - 8), '上一页'));
    if (data.nextOffset != null) pager.append(button('', () => turn(data.nextOffset), '下一页'));
    if (pager.childElementCount) content.append(pager);
    window.scrollTo(0, 0);
  }
  async function show(payload) {
    render(await api('calendar_list', payload ? JSON.stringify(payload) : ''));
  }
  window.panelPages.reminders = async function() { await show(); };
  window.panelPages.activity = async function() {
    const data = await api('recent_activity');
    const rows = items => card(...items.map(item => el('div', 'row', copy(item.label,
      item.failed ? '检查未成功' + (item.at ? ' · 上次成功 ' + item.at : '') : item.at || '尚未检查'))));
    if (data.pending.length) content.append(heading('还在处理'), card(...data.pending.map(item => text(item))));
    content.append(heading('最近的联系与梦 · 北京时间'), data.recent.length ? rows(data.recent) : card(text('还没有记录。')));
    if (data.checks.length) content.append(heading('最近检查'), rows(data.checks));
    content.append(heading('约定'), card(button('row', () => openPage('reminders'), copy('查看提醒', '只看给你的安排'))));
  };
})();
