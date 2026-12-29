(() => {
  'use strict';
  const style = document.createElement('style');
  style.textContent = `
    .model-item + .model-item,.model-group + .model-group{border-top:1px solid var(--line)}
    .model-item .actions button{min-height:42px;font-size:13px}
    .model-item .actions button[aria-pressed=true],.model-filters button[aria-pressed=true]{background:var(--fill);color:var(--on-fill)}
    .model-group>summary{cursor:pointer;padding:14px 15px;font-weight:550}
    .model-group>summary small{display:inline;margin-left:8px}
    .model-group[open]>summary{border-bottom:1px solid var(--line)}
    .model-filters{padding:10px 0}
    .model-task textarea{border:1px solid var(--line);margin:0 12px 12px;width:calc(100% - 24px)}
    .model-warning{color:var(--danger)}
    .model-answer{max-height:52vh;overflow:auto;user-select:text}
  `;
  document.head.append(style);

  const familyNames = {gpt:'GPT', claude:'Claude', gemini:'Gemini', deepseek:'DeepSeek', qwen:'Qwen', llama:'Llama', mistral:'Mistral', grok:'Grok', glm:'GLM', kimi:'Kimi', minimax:'MiniMax', gemma:'Gemma', doubao:'豆包', codex:'Codex'};
  function family(m) {
    const name = m.label.split('/').pop().toLowerCase();
    const key = name.match(/^(gpt|claude|gemini|deepseek|qwen|llama|mistral|grok|glm|kimi|minimax|gemma|doubao|codex)(?=\d|\W|_|$)/)?.[1];
    if (key) return familyNames[key];
    return /^o[1-9]/.test(name) ? 'OpenAI o 系列' : m.id.split('/')[0];
  }
  const active = task => task?.state === 'running' || task?.state === 'stopping';
  const modelTitle = m => modelName(m.id, m.label);
  const level = data => data.thinking ? levelName(data.thinking) : '未知';
  function current(data) {
    const selected = data.models?.find(m => m.id === data.model);
    const title = selected ? modelTitle(selected) : data.model ? modelName(data.model) : '未知模型';
    return card(el('div', 'row', badge('models'), copy(title, selected?.duplicate ? selected.id : ''), el('span', 'state', '思考 · ' + level(data))));
  }
  function update(action, value, target, message) {
    run(async () => {
      await api(action, value, true);
      await load(target);
      return message;
    }, true);
  }

  function showTask(area, task) {
    if (!task) return;
    const labels = {running:'执行中', stopping:'正在停止', done:'已完成', stopped:'已停止', failed:'未完成'};
    const body = card(el('div', 'row', copy('一次性任务 · ' + labels[task.state], modelName(task.model))));
    if (task.text) body.append(el('p', 'text model-answer', task.text));
    if (task.state === 'running') {
      const stop = () => confirmAction('停止这次任务?', '已经完成的文件修改等操作不会撤销.', '停止', () => update('model_cancel', task.id, 'models', '已请求停止'), true);
      body.append(el('div', 'actions', button('remove', stop, '停止这次任务')));
    }
    area.replaceChildren(heading('仅此一次'), body);
    if (!active(task)) return;
    const thread = home.thread;
    async function poll() {
      if (!body.isConnected || page !== 'models' || home.thread !== thread) return;
      if (document.hidden || content.disabled) {
        setTimeout(poll, 2200);
        return;
      }
      try {
        const result = await api('model_result', '', false, thread);
        if (!body.isConnected || page !== 'models') return;
        if (!result || result.id !== task.id || !active(result)) {
          await run(() => load('models', thread));
          if (!body.isConnected) return;
        } else if (result.state !== task.state) {
          showTask(area, result);
          return;
        }
      } catch {
        if (body.isConnected) area.append(note('暂时无法查看任务, 请刷新后核对结果.'));
        return;
      }
      setTimeout(poll, 2200);
    }
    setTimeout(poll, 2200);
  }

  function showComposer(area, model) {
    const input = el('textarea', '');
    input.placeholder = '写下只让这个模型做一次的任务';
    input.setAttribute('aria-label', '一次性任务');
    input.maxLength = 4000;
    const submit = button('', () => {
      const prompt = input.value.trim();
      if (!prompt || /^[!/]/.test(prompt)) {
        input.setCustomValidity('请填写普通文字任务, 不要输入命令.');
        input.reportValidity();
        return;
      }
      confirmAction('开始这次任务?', `${model.id}\n独立执行, 不带入主会话历史. 与主会话共用工作目录, 文件修改会保留.`, '开始', () => update('model_once', JSON.stringify({model:model.id, prompt}), 'models', '一次性任务已提交'));
    }, '开始任务');
    input.oninput = () => input.setCustomValidity('');
    area.replaceChildren(heading('仅此一次'), card(el('div', 'model-task', el('div', 'row', copy(modelTitle(model), '不切换主模型, 不带入聊天记录. 使用当前工作目录和原有工具权限, 遇到授权或提问会停止. 限时 30 分钟.')), input,
      el('div', 'actions', button('', () => area.replaceChildren(), '取消'), submit))));
    input.focus();
    area.scrollIntoView({block:'center'});
  }

  function modelRow(m, data, composer) {
    const selected = m.id === data.model;
    const context = m.window ? '上下文 ' + m.window.toLocaleString('zh-CN') : '上下文未知';
    const image = m.image == null ? '图片未知' : m.image ? '可看图' : '不支持图片';
    const thinking = m.reasoning == null ? '思考未知' : m.reasoning ? '支持思考' : '不支持思考';
    const detail = copy(modelTitle(m), m.duplicate ? m.id : '');
    detail.append(el('small', '', [context, image, thinking].join(' · ')));
    if (m.overContext) detail.append(el('small', 'model-warning', '当前会话已超出此模型的上下文容量'));
    const failures = {'429':'限流 (429)', unavailable:'服务不可用', failure:'调用失败'};
    if (m.failure) detail.append(el('small', 'model-warning', '过去 24 小时出现过' + failures[m.failure]));
    const row = el('div', 'row', detail);
    if (selected) row.append(el('span', 'state', '当前'));
    const favorite = button('', () => update('model_favorite', (m.favorite ? '-' : '+') + m.id, 'models', m.favorite ? '已取消收藏' : '已收藏'), m.favorite ? '已收藏' : '收藏');
    favorite.setAttribute('aria-pressed', String(Boolean(m.favorite)));
    const controls = el('div', 'actions', favorite);
    if (!active(data.once)) {
      controls.append(button('', () => showComposer(composer, m), '仅这次'));
      if (!selected) controls.append(button('', () => {
        const select = () => update('model', m.id, 'models', '主模型已更新');
        if (m.overContext) confirmAction('切换主模型?', '当前会话已超出新模型的上下文容量.', '切换', select);
        else select();
      }, '设为主模型'));
    }
    return el('div', 'model-item', row, controls);
  }

  function roles(data) {
    const group = el('details', 'model-group', el('summary', '', '高级 · 子任务与其他角色'));
    group.append(text('这里只展示会话报告的角色分配. 具体子任务也可能自行指定模型. 更换主模型不会在这里改写全局配置.'));
    for (const role of data.roles || []) group.append(el('div', 'row', copy('@' + role.role + (role.auto ? ' · 自动选择' : ''), role.model)));
    if (!data.roles?.length) group.append(text('当前会话未报告其他角色的模型.'));
    return card(group);
  }

  window.panelPages.models = async function() {
    const data = await api('models');
    const models = data.models || [], recent = data.recent || [];
    const names = new Map();
    for (const m of models) {
      const name = modelTitle(m);
      const other = names.get(name);
      if (other) other.duplicate = m.duplicate = true;
      else names.set(name, m);
    }
    const result = el('div', ''), composer = el('div', '');
    const search = el('input', '');
    search.type = 'search';
    search.placeholder = '搜索模型、系列或提供商';
    search.setAttribute('aria-label', search.placeholder);
    const filters = el('div', 'actions model-filters'), list = el('div', '');
    let scope = '全部';
    function render() {
      for (const control of filters.children) control.setAttribute('aria-pressed', String(control.textContent === scope));
      const key = search.value.trim().toLowerCase();
      const groups = new Map();
      const items = models.filter(m => {
        if (scope === '收藏' && !m.favorite || scope === '最近' && !recent.includes(m.id)) return false;
        return !key || `${m.id} ${modelTitle(m)} ${family(m)}`.toLowerCase().includes(key);
      });
      if (scope === '最近') items.sort((a,b) => recent.indexOf(a.id) - recent.indexOf(b.id));
      for (const m of items) {
        const name = scope === '全部' ? family(m) : scope;
        if (!groups.has(name)) groups.set(name, []);
        groups.get(name).push(m);
      }
      const body = card();
      if (!items.length) body.append(text(key ? '没有匹配的模型' : scope === '全部' ? '暂无可用模型' : scope === '收藏' ? '还没有收藏的可用模型' : '还没有最近使用的可用模型'));
      for (const [name, group] of groups) {
        const section = el('details', 'model-group', el('summary', '', name, el('small', '', group.length + ' 个模型')));
        section.open = Boolean(key) || scope !== '全部' || items.length <= 12 || group.some(m => m.id === data.model);
        function fill() {
          if (!section.open || section.childElementCount > 1) return;
          for (const m of group) section.append(modelRow(m, data, composer));
        }
        section.ontoggle = fill;
        fill();
        body.append(section);
      }
      list.replaceChildren(body, note('仅显示本话题运行期间记录的近期故障. 没有记录时, 可用性未知.'));
    }
    for (const title of ['全部', '收藏', '最近']) filters.append(button('', () => { scope = title; render(); }, title));
    search.oninput = render;
    content.append(current(data), result, composer, heading('选择模型'), search, filters, list, roles(data));
    showTask(result, data.once);
    render();
  };
  window.panelPages.thinking = async function() {
    const data = await api('models');
    const list = card();
    for (const value of data.levels || []) list.append(choice(levelName(value), '', value === data.thinking, () => update('thinking', value, 'thinking', '思考等级已更新')));
    if (!data.levels?.length) list.append(text('当前模型未提供可选的思考等级.'));
    content.append(current(data), heading('选择思考等级'), list);
  };
  window.panelPages.status = async function() {
    const data = await api('status', 'detail');
    content.append(card(text(data.status || '暂无状态')), card(button('row', () => openPage('context'), badge('status'), copy('管理上下文', data.context || '查看用量和整理选项'))));
  };
})();
