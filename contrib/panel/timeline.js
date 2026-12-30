(() => {
  'use strict';

  const style = el('style', '');
  style.textContent = `
    .timeline summary { padding:14px 15px; cursor:pointer; font-weight:550 }
    .timeline summary:focus-visible { outline-offset:-3px }
    .timeline summary small { padding-left:17px }
    .timeline ol { margin:0; padding:0 15px 12px; list-style:none }
    .timeline li { position:relative; padding:9px 0 9px 18px; border-left:2px solid var(--line); margin-left:5px }
    .timeline li::before { content:''; position:absolute; left:-5px; top:17px; width:8px; height:8px; border-radius:50%; background:var(--muted) }
    .timeline li.running::before,.timeline li.thinking::before { background:var(--accent) }
    .timeline li.failed::before { background:var(--danger) }
    .timeline li.failed strong { color:var(--danger) }
    .timeline li strong { font-size:15px; font-weight:550 }
    .timeline li p { font-size:14px; margin-top:4px; white-space:pre-wrap }
    .timeline li small { font-size:13px }
  `;
  document.head.append(style);

  const states = {running:'进行中', pending:'等待中', completed:'完成', done:'已完成', failed:'失败',
    delivering:'附件发送中', receipt_expired:'回执已过期',
    aborted:'已停止', cancelled:'已取消', uncertain:'结果未确认', waiting:'等待回复', review:'待验收', closed:'已结案'};
  const clock = new Intl.DateTimeFormat('zh-CN', {hour:'2-digit', minute:'2-digit', second:'2-digit', hour12:false});
  const date = new Intl.DateTimeFormat('zh-CN', {month:'numeric', day:'numeric', hour:'2-digit', minute:'2-digit', hour12:false});
  function duration(ms) {
    if (ms < 1000) return `${ms} 毫秒`;
    if (ms < 60000) return `${(ms / 1000).toFixed(1)} 秒`;
    return `${Math.floor(ms / 60000)} 分 ${Math.floor(ms / 1000) % 60} 秒`;
  }
  function eventRow(e) {
    const parts = [clock.format(e.at)];
    let title;
    switch (e.kind) {
      case 'tool': title = e.name; break;
      case 'child': title = `子任务 ${e.name || ''}`; break;
      case 'dot': title = `Dot · ${e.name || '协作任务'}`; break;
      case 'todo': title = `任务清单 · 已处理 ${e.done || 0}/${e.total}`; break;
      case 'thinking': title = '公开思考摘要'; break;
      case 'retry': title = '自动重试'; break;
      case 'compact': title = `上下文 · ${e.name}`; break;
      default: title = '任务进度';
    }
    if (e.status) title += ` · ${states[e.status] || '未确认'}`;
    if (e.duration != null || e.kind === 'tool') parts.push(duration(e.duration || 0));
    if (e.before) parts.push(`压缩前 ${e.before.toLocaleString()} tokens`);
    const row = el('li', e.status || e.kind, el('strong', '', title));
    if (e.summary) row.append(el('p', '', e.summary));
    row.append(el('small', '', parts.join(' · ')));
    return row;
  }
  function stats(entry) {
    const parts = [duration(entry.duration)];
    if (entry.tools) parts.push(`工具 ${entry.tools} 次`);
    if (entry.failed) parts.push(`失败 ${entry.failed} 次`);
    return parts.join(' · ');
  }
  function events(entry) {
    const list = el('ol', '');
    const rows = entry.events || [];
    for (let i = rows.length - 1; i >= 0; i--) list.append(eventRow(rows[i]));
    if (entry.omitted) list.append(el('li', '', el('small', '', `还有 ${entry.omitted} 条较早的步骤未保留`)));
    return list;
  }
  const entryKey = entry => entry?.artifactTask || entry?.started;
  function historyCard(entry) {
    const compact = entry.events?.length === 1 && entry.events[0].kind === 'compact';
    const status = el('span', '');
    const title = el('span', '', `${date.format(entry.started)} · ${compact ? '上下文压缩' : '任务'} · `, status);
    const item = card();
    if (entry.events?.length) {
      const details = el('details', 'timeline', el('summary', '', title, el('small', '', stats(entry))));
      details.ontoggle = () => {
        if (details.open && !details.querySelector('ol')) details.append(events(entry));
      };
      item.append(details);
    } else item.append(el('div', 'row', copy(title, stats(entry))));
    let count, artifacts;
    function update(next) {
      status.textContent = states[next.status] || '未确认';
      if (count === next.artifactCount) return;
      count = next.artifactCount;
      artifacts?.remove();
      if (count > 0 && entry.artifactTask) {
        artifacts = button('row', () => run(async () => {
          await ensurePage('artifacts');
          await panelPages.openTaskArtifacts(entry.artifactTask);
        }), `查看成果 (${count})`, icon('next'));
        item.append(artifacts);
      }
    }
    update(entry);
    return {item, update};
  }
  function renderLive(box, live) {
    if (!live) {
      box.replaceChildren(text('现在没有进行中的任务。'));
      return;
    }
    box.replaceChildren(el('div', 'row current', copy(live.phase, stats(live)), el('span', 'state', '进行中')), events(live));
  }
  window.panelPages.timeline = async function() {
    const data = await api('timeline');
    const live = card(), history = el('div', '');
    live.classList.add('timeline');
    content.append(heading('当前任务'), live, heading('本会话记录'), history);
    const visible = () => live.isConnected && page === 'timeline';
    const rows = new Map();
    let pages = [data], current = data.live, polling = false;
    const more = button('', () => run(async () => {
      const older = await api('timeline', pages.at(-1).next);
      if (older.incomplete) throw new PanelError('未能读取更早的记录，请刷新。');
      pages.push(older);
      show(older, pager);
      schedule();
    }), '查看更早记录');
    const pager = el('div', 'actions pager', more);
    const empty = card(text('还没有任务记录。'));
    if (data.incomplete) history.append(note('部分记录暂时无法读取，请稍后刷新。'));
    history.append(empty, pager);

    function show(result, before) {
      const entries = result.history || [];
      for (const entry of entries) {
        const key = entryKey(entry);
        let row = rows.get(key);
        if (row) row.update(entry);
        else {
          row = historyCard(entry);
          rows.set(key, row);
          history.insertBefore(row.item, before);
        }
        before = row.item.nextElementSibling;
      }
      empty.hidden = rows.size > 0 || result.incomplete;
      pager.hidden = !pages.at(-1).next;
      return before;
    }
    const delivering = part => part.history?.some(entry => entry.status === 'delivering');
    function schedule() {
      if (polling || (!current && !pages.some(delivering))) return;
      polling = true;
      setTimeout(update, 4000);
    }
    async function update() {
      if (!visible()) return;
      if (!document.hidden && !pending) {
        try {
          const head = delivering(pages[0]);
          let latest = await api('timeline', head ? '' : 'live');
          if (!visible()) return;
          const refreshHead = head || entryKey(latest.live) !== entryKey(current);
          if (!head && refreshHead) latest = await api('timeline');
          if (!visible()) return;
          // A new completion can push receipts beyond the old first page.
          // Only then follow the new cursors to the last loaded row.
          const shifted = refreshHead && latest.next !== pages[0].next;
          const updates = [];
          if (refreshHead) updates.push([0, latest]);
          if (shifted) {
            const last = pages.at(-1).history?.at(-1);
            let part = latest;
            while (last && part.next && !part.history?.some(entry => entryKey(entry) === entryKey(last))) {
              part = await api('timeline', part.next);
              if (!visible()) return;
              updates.push([updates.length, part]);
            }
          } else {
            for (let i = 1; i < pages.length; i++) {
              if (!delivering(pages[i])) continue;
              updates.push([i, await api('timeline', pages[i-1].next)]);
              if (!visible()) return;
            }
          }
          let anchor, top;
          if (window.scrollY) {
            for (const item of history.children) {
              const rect = item.getBoundingClientRect();
              if (rect.top >= window.innerHeight) break;
              if (rect.bottom <= 0) continue;
              anchor = item;
              top = rect.top;
              break;
            }
          }
          if (current || latest.live) renderLive(live, latest.live);
          current = latest.live;
          if (shifted) pages = [];
          let before = empty.nextElementSibling;
          for (const [index, part] of updates) {
            pages[index] = part;
            before = show(part, before);
          }
          if (anchor) {
            const delta = anchor.getBoundingClientRect().top - top;
            if (delta) window.scrollBy(0, delta);
          }
        } catch (error) {
          if (error.name !== 'AbortError' && visible()) {
            live.append(note('自动更新已暂停，请刷新。'));
            return;
          }
        }
      }
      polling = false;
      schedule();
    }
    renderLive(live, current);
    show(data, pager);
    schedule();
  };
})();
