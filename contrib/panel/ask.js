(() => {
  'use strict';

  const style = el('style', '', `
    .ask-field { margin: 14px 0; background: var(--card); border-radius: 17px; padding: 14px }
    .ask-field legend { float: left; width: 100%; padding: 0 0 10px; font-weight: 600; white-space: pre-wrap }
    .ask-field .note { clear: both; margin: 0 0 10px }
    .ask-field .row { clear: both; padding: 10px 0; cursor: pointer; white-space: pre-wrap }
    .ask-field .row input { accent-color: var(--accent); width: 20px; height: 20px; margin: 0; flex: none; padding: 0 }
    .ask-field .row:has(:checked) { color: var(--accent) }
    .ask-field .answer { display: block; clear: both; margin: 0; background: var(--page) }
    .ask-field .clear { color: var(--accent); font-size: 14px }
  `);
  document.head.append(style);

  function renderField(field, i) {
    const options = field.options || [];
    const title = field.question || field.header || '请填写';
    const group = el('fieldset', 'ask-field', el('legend', '', `${i + 1}. ${title}`));
    const hints = [];
    if (field.header && field.header !== title) hints.push(field.header);
    if (options.length) hints.push(field.multi ? '可多选' : '单选');
    if (field.required) hints.push('必填');
    if (field.kind === 'email') hints.push('邮箱地址');
    if (field.kind === 'url') hints.push('完整网址');
    if (field.min != null) hints.push(`最小值 ${field.min}`);
    if (field.max != null) hints.push(`最大值 ${field.max}`);
    if (field.minLength) hints.push(`至少 ${field.minLength} 个字符`);
    if (field.maxLength) hints.push(`最多 ${field.maxLength} 个字符`);
    if (hints.length) group.append(note(hints.join(' · ')));

    let entry;
    const controls = options.map(option => {
      const control = el('input', '');
      control.type = field.multi ? 'checkbox' : 'radio';
      control.name = `ask-${i}`;
      control.checked = !!option.selected;
      control.onchange = () => { if (!field.multi && entry) entry.value = ''; };
      group.append(el('label', 'row', control, copy(option.label, option.detail)));
      return control;
    });
    if (options.length && !field.multi && !field.required) {
      group.append(button('clear', () => { for (const c of controls) c.checked = false; }, '清除选择'));
    }
    if (!options.length || field.other) {
      const long = ['textarea', 'editor'].includes(field.kind) || !field.kind || field.text?.includes('\n');
      entry = el(long ? 'textarea' : 'input', 'answer');
      entry.autocomplete = 'off';
      entry.placeholder = field.placeholder || (options.length ? '其他答案' : '在这里填写');
      entry.setAttribute('aria-label', options.length ? '其他答案' : title);
      entry.value = field.text || '';
      if (['number', 'range'].includes(field.kind)) entry.inputMode = 'decimal';
      if (['email', 'url', 'tel'].includes(field.kind)) entry.inputMode = field.kind;
      entry.oninput = () => {
        if (!field.multi && entry.value.trim()) for (const c of controls) c.checked = false;
      };
      group.append(entry);
    }
    content.append(group);
    return () => {
      const selected = controls.flatMap((c, index) => c.checked ? [index] : []);
      const text = entry?.value || '';
      if (field.required && !selected.length && !text.trim()) {
        (controls[0] || entry).focus();
        throw new PanelError(`请回答第 ${i + 1} 项。`);
      }
      return {selected, text};
    };
  }

  window.panelPages.ask = async function () {
    const params = new URLSearchParams(window.location.search);
    const target = params.get('page') === 'ask' && Number(params.get('thread')) === home.thread ? params.get('ask') : '';
    const {token, fields} = await api('ask', target || '');
    const collect = fields.map(renderField);
    const submit = () => run(async () => {
      const value = JSON.stringify({token, fields: collect.map(read => read())});
      await api('askSubmit', value, true);
      await load('home');
      return '已提交回答。';
    }, true);
    const cancel = () => confirmAction('取消回答？', '已填内容不会发送，睦睦会收到取消通知。', '取消回答', () => run(async () => {
      await api('askCancel', token, true);
      await load('home');
      return '已取消回答。';
    }, true), true);
    content.append(button('primary', submit, '提交回答'), button('danger', cancel, '取消回答'));
  };
})();
