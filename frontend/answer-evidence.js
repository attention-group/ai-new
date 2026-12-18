(function (root) {
  'use strict';

  function createAnswerEvidence({dialog, request, openSource, isActive = () => true}) {
    const kinds = {manual: '手册', faq: 'FAQ', rule: '规则'};
    let session;

    function text(tag, value, className = '') {
      const element = (dialog.ownerDocument || root.document).createElement(tag);
      element.className = className;
      element.textContent = value;
      return element;
    }

    function button(label, onClick, className = 'ticket-control') {
      const element = text('button', label, className);
      element.type = 'button';
      element.addEventListener('click', onClick);
      return element;
    }

    function clear() {
      const closing = session;
      session = undefined;
      closing?.controller?.abort();
      dialog.replaceChildren();
      if (isActive() && closing?.opener?.isConnected !== false) closing?.opener?.focus();
    }

    function close() {
      const closing = session;
      if (dialog.open) dialog.close();
      if (closing && session === closing) clear();
    }

    function current(active) {
      if (session !== active || !dialog.open) return false;
      if (isActive()) return true;
      close();
      return false;
    }

    dialog.addEventListener('close', () => {
      if (!dialog.open && session) clear();
    });

    async function copyExcerpt(active, item, excerpt) {
      if (!current(active)) return;
      const isSelected = () => current(active) && active.items.get(active.selected.id) === item;
      try {
        await root.navigator.clipboard.writeText(item.excerpt);
        if (isSelected()) active.status.textContent = '已复制引用段落。';
      } catch {
        if (!isSelected()) return;
        const document = excerpt.ownerDocument;
        const selection = document.getSelection?.();
        if (selection) {
          const range = document.createRange();
          range.selectNodeContents(excerpt);
          selection.removeAllRanges();
          selection.addRange(range);
        }
        active.status.textContent = selection ? '已选中引用段落，可手动复制。' : '请手动选择并复制引用段落。';
      }
    }

    function renderDetail(active) {
      const {detail, selected, items} = active;
      detail.replaceChildren();
      if (!selected) return;
      const item = items?.get(selected.id);
      const title = item?.title || selected.title || '参考资料';
      detail.appendChild(text('h3', title));
      detail.appendChild(text('p', kinds[item?.kind || selected.kind] || '资料', 'answer-evidence-kind'));
      if (!items) return;

      const location = [];
      if (Number.isInteger(item?.step_number) && item.step_number > 0) location.push(`原文第 ${item.step_number} 步`);
      if (Number.isInteger(item?.line) && item.line > 0) location.push(`原文第 ${item.line} 行`);
      if (item?.status !== 'unavailable' && location.length) {
        detail.appendChild(text('p', location.join(' · '), 'answer-evidence-location'));
      }

      const actions = text('div', '', 'answer-evidence-actions');
      if (item?.status === 'matched' && item.excerpt) {
        const verified = item.relocated ? '引用段落已移到原文的新位置，内容一致。' :
          item.document_changed ? '资料已更新，仍可核对这段引用。' : '已核对引用段落。';
        detail.appendChild(text('p', verified, 'answer-evidence-note'));
        const excerpt = text('blockquote', item.excerpt, 'answer-evidence-excerpt');
        detail.appendChild(excerpt);
        actions.appendChild(button('复制引用段落', () => copyExcerpt(active, item, excerpt)));
        if (item.before || item.after) {
          const context = text('details', '', 'answer-evidence-context');
          context.appendChild(text('summary', '查看引用上下文'));
          if (item.before) {
            context.appendChild(text('h4', '引用之前'));
            context.appendChild(text('p', item.before, 'answer-evidence-before'));
          }
          if (item.after) {
            context.appendChild(text('h4', '引用之后'));
            context.appendChild(text('p', item.after, 'answer-evidence-after'));
          }
          detail.appendChild(context);
        }
      } else {
        const note = {
          changed: '资料已更新，当前原文无法核对这段引用。',
          legacy: '这条历史引用未保存段落位置。',
        };
        detail.appendChild(text('p', note[item?.status] || '该资料已下架或当前账号无权访问。', 'answer-evidence-note'));
      }
      if (item?.id && ['matched', 'changed', 'legacy'].includes(item.status)) {
        const label = item.status === 'matched' && item.excerpt ? '在原文中查看引用' : '查看原文';
        const read = button(label, () => {
          if (current(active)) return openSource({...item, title}, read, active.messageID);
        });
        actions.appendChild(read);
      }
      if (item?.id && active.askSupport) {
        actions.appendChild(button('请客服核对这条引用', () => {
          if (!current(active)) return;
          if (!active.askSupport({...item, title}, active.opener, close)) {
            active.status.textContent = '请先完成当前的发送或转人工操作。';
          }
        }));
      }
      if (actions.children.length) detail.appendChild(actions);
    }

    async function load(active) {
      if (!current(active) || active.controller) return;
      const controller = active.controller = new AbortController();
      active.status.textContent = '正在核对引用…';
      active.retry.hidden = true;
      try {
        const data = await request('/api/conversation/evidence?message_id=' + encodeURIComponent(active.messageID),
          {signal: controller.signal});
        if (!current(active)) return;
        if (data?.message_id !== active.messageID || !Array.isArray(data.items)) throw new Error('引用响应无效');
        active.items = new Map(data.items.filter(item => item?.id).map(item => [item.id, item]));
        active.status.textContent = '';
        renderDetail(active);
      } catch (error) {
        if (!current(active)) return;
        const unavailable = [401, 403, 404].includes(error?.status);
        active.status.textContent = unavailable ? '这条回答的引用目前无法访问。' : '引用核对失败，请重试。';
        active.retry.hidden = unavailable;
      } finally {
        if (active.controller === controller) active.controller = undefined;
      }
    }

    function open(opener, {messageID, sources, selectedSourceID, editionLabel, askSupport}) {
      if (!isActive()) return;
      session?.controller?.abort();
      const citations = sources.filter(Boolean);
      const selected = citations.find(source => source.id && source.id === selectedSourceID) ||
        citations.find(source => source.id);
      const active = session = {opener, messageID, selected, askSupport};
      const head = text('header', '', 'answer-evidence-head');
      const title = text('h2', '核对引用');
      title.id = 'answerEvidenceTitle';
      dialog.setAttribute('aria-labelledby', title.id);
      const heading = text('div', '');
      heading.appendChild(title);
      if (editionLabel) heading.appendChild(text('p', editionLabel, 'answer-evidence-edition'));
      head.appendChild(heading);
      const closeButton = button('关闭', close, 'ticket-control answer-evidence-close');
      head.appendChild(closeButton);

      active.status = text('p', '', 'answer-evidence-status');
      active.status.setAttribute('role', 'status');
      active.retry = button('重试', () => {
        closeButton.focus();
        return load(active);
      }, 'ticket-control answer-evidence-retry');
      active.retry.hidden = true;

      const body = text('div', '', 'answer-evidence-body');
      const list = text('ul', '', 'answer-evidence-sources');
      list.setAttribute('aria-label', '参考来源');
      const controls = [];
      for (const source of citations) {
        const row = text('li', '');
        const label = source.title || '参考资料';
        if (source.id) {
          const choice = button(label, () => {
            if (!current(active) || active.selected === source) return;
            active.selected = source;
            for (const [entry, control] of controls) control.setAttribute('aria-pressed', String(entry === source));
            if (active.items) active.status.textContent = '';
            renderDetail(active);
          }, 'ticket-control answer-evidence-source');
          choice.setAttribute('aria-pressed', String(source === selected));
          controls.push([source, choice]);
          row.appendChild(choice);
        } else {
          row.appendChild(text('span', label, 'answer-evidence-source-label'));
        }
        list.appendChild(row);
      }
      active.detail = text('section', '', 'answer-evidence-detail');
      body.appendChild(list);
      if (selected) body.appendChild(active.detail);
      renderDetail(active);
      dialog.replaceChildren(head, active.status, active.retry, body);
      if (!dialog.open) dialog.showModal();
      closeButton.focus();
      if (messageID && selected) return load(active);
      active.status.textContent = '这条回答没有可核对的引用段落。';
    }

    return {open, close};
  }

  if (typeof module !== 'undefined' && module.exports) module.exports = {createAnswerEvidence};
  else root.createAnswerEvidence = createAnswerEvidence;
})(globalThis);
