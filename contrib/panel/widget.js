(() => {
  'use strict';
  window.panelPages.widget = async function () {
    if (home.thread !== 0) {
      content.append(card(text('提醒卡片只发到主会话。'),
        button('row', () => run(() => load('widget', 0)), copy('切换到主会话'))));
      return;
    }
    const {enabled, pending} = await api('widget');
    const change = (value, message) => run(async () => {
      await api('widget', value, true);
      await load('widget');
      return message;
    }, true);
    content.append(heading(enabled ? '已启用提醒卡片' : pending ? '等待确认' : '普通提醒'));
    if (enabled || pending) {
      content.append(card(text(enabled ? '到点后，可以在卡片里完成、推迟或取消提醒。较长的提醒仍用普通消息。' :
        '回到主会话，在 10 分钟内点测试卡片里的「看到了，启用提醒卡片」。若没有按钮，保留普通提醒即可。'),
        button('row', () => change('off', '已保留普通提醒。'), copy(enabled ? '改用普通提醒' : '取消测试'))));
    } else {
      content.append(card(text('普通提醒也能完成、推迟和取消。想试用卡片，可以先发一张到主会话。'),
        button('row', () => confirmAction('发送测试卡片？', '测试卡片会静音发送。只有在 10 分钟内点卡片里的按钮确认，才会启用。', '发送测试',
          () => change('test', '请回到主会话查看测试卡片。')), copy('发送测试卡片'))));
    }
    content.append(note('设置适用于所有设备。如果在其他设备上看不到卡片按钮，可以改用普通提醒。'));
  };
})();
