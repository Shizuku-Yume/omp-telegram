(() => {
  'use strict';

  async function showList(query = '', offset = 0) {
    const {items, previous, more} = await api('memory_list', JSON.stringify({query, offset}));
    const input = el('input', '');
    input.type = 'search';
    input.placeholder = '搜索记忆';
    input.setAttribute('aria-label', '搜索记忆');
    input.maxLength = 100;
    input.value = query;
    const search = () => run(() => showList(input.value.trim()));
    input.onkeydown = event => {
      if (event.key === 'Enter' && !event.isComposing) {
        event.preventDefault();
        search();
      }
    };
    const actions = el('div', 'actions pager', button('', search, '搜索'));
    if (query) actions.append(button('', () => run(() => showList()), '清除搜索'));
    const list = card();
    for (const item of items) {
      list.append(button('row', () => run(() => showDetail(item.key, query, offset)), copy(item.preview)));
    }
    if (!items.length) list.append(text(query ? '未找到匹配的记忆' : '暂无可显示的记忆'));
    content.replaceChildren(input, actions, heading(query ? '搜索结果' : '关于你'), list);
    if (offset || more) {
      const pages = el('div', 'actions pager');
      if (offset) pages.append(button('', () => run(() => showList(query, previous)), '上一页'));
      if (more) pages.append(button('', () => run(() => showList(query, offset + items.length)), '下一页'));
      content.append(pages);
    }
    content.append(note('仅显示部分记忆，不含提醒、私人想法和内部笔记。'));
    window.scrollTo(0, 0);
  }

  async function showDetail(key, query, offset) {
    const entry = await api('memory_detail', JSON.stringify({key}));
    const backToList = () => run(() => showList(query, offset));
    const actions = el('div', 'actions pager', button('', backToList, '返回列表'));
    content.replaceChildren(heading('记忆详情'), card(text(entry.text)), actions);
    if (entry.editable) {
      actions.append(button('', () => edit(key, entry.text, actions), '更正记忆'));
    } else {
      content.append(note('这条记忆与其他内容关联，需在聊天中更正。'));
    }
    window.scrollTo(0, 0);
  }

  function edit(key, original, actions) {
    const input = el('textarea', '');
    input.setAttribute('aria-label', '更正后的完整记忆');
    input.maxLength = 4000;
    input.rows = 7;
    input.value = original;
    const submit = button('primary', () => {
      const replacement = input.value.trim();
      confirmAction('用这段话替换原来的记忆？', replacement, '确认更正', () => run(async () => {
        const {indexed} = await api('memory_correct', JSON.stringify({key, text: replacement}), true);
        await load('memory');
        return indexed ? '已更正。当前聊天里已有的内容不会改变。' : '已更正，暂时只能按原文搜索。';
      }, true));
    }, '核对更正');
    input.oninput = () => { submit.disabled = !input.value.trim() || input.value.trim() === original.trim(); };
    input.oninput();
    const editor = el('div', '', heading('更正后的完整记忆'), input,
      note('保留仍然正确的部分，不要写入密码等敏感信息。更正会用于以后的回忆，不会删除旧记录。'),
      submit, el('div', 'actions pager', button('', () => { editor.remove(); actions.hidden = false; }, '取消')));
    actions.hidden = true;
    content.append(editor);
    input.focus();
  }

  window.panelPages.memory = async function () { await showList(); };
})();
