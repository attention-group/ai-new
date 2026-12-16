(function (root) {
  'use strict';

  const path = '/api/conversation/fork';
  const editionUnavailable = '原回答的产品版本当前不可咨询，无法创建分支。';

  function forkError(error) {
    if (error.status === 401) return '请重新登录后再试。';
    if (error.code === 'fork_edition_unavailable') return editionUnavailable;
    if (error.code === 'fork_unsupported') return '这条回答无法作为分支起点。';
    if (error.code === 'fork_request_conflict') return '创建请求与已有分支冲突，请重新打开预览。';
    if (error.status === 404) return '找不到原会话或回答，无法创建分支。';
    return '';
  }

  function excerpt(value, limit) {
    const characters = Array.from(value || '');
    return characters.length > limit ? characters.slice(0, limit).join('') + '…' : value;
  }

  function branchMatches(item, {conversationID, messageID}) {
    return typeof item?.id === 'string' && item.id.trim() && item.id !== conversationID &&
      (item.origin_conversation_id === undefined || item.origin_conversation_id === conversationID) &&
      (item.origin_message_id === undefined || item.origin_message_id === messageID);
  }

  function pointParams({conversationID, messageID}) {
    return new URLSearchParams({conversation_id: conversationID, message_id: messageID});
  }

  function createChatFork({dialog, request, onCreated, editionLabel, isActive, makeRequestID, requestCache = new Map()}) {
    const element = name => dialog.querySelector('#chatFork' + name);
    const preview = element('Preview');
    const origin = element('Origin');
    const edition = element('Edition');
    const question = element('Question');
    const answer = element('Answer');
    const context = element('Context');
    const warning = element('Warning');
    const status = element('Status');
    const cancel = element('Cancel');
    const confirm = element('Confirm');
    const branches = element('Branches');
    const branchList = element('BranchList');
    const branchStatus = element('BranchStatus');
    const branchMore = element('BranchMore');
    const branchRetry = element('BranchRetry');
    let current;
    const isCurrent = view => current === view && isActive();
    const labelEdition = id => editionLabel(id) || id || '通用咨询';

    function setAction(view, label, action) {
      view.action = action;
      confirm.textContent = label;
      confirm.disabled = !action;
    }

    function resetBranches(visible) {
      branches.hidden = !visible;
      branchList.replaceChildren();
      branchStatus.textContent = '';
      branchMore.hidden = branchRetry.hidden = true;
    }

    function close() {
      const view = current;
      current = null;
      view?.controller.abort();
      if (dialog.open) dialog.close();
      preview.hidden = warning.hidden = true;
      for (const field of [origin, edition, question, answer, context, status]) field.textContent = '';
      resetBranches(false);
      if (view?.opener?.isConnected) view.opener.focus({preventScroll: true});
    }

    function openBranch(view, item) {
      if (!isCurrent(view)) return;
      close();
      return onCreated(item, view.opener);
    }

    function offerRetry(view, previewError = '') {
      cancel.textContent = '关闭';
      status.textContent = previewError + '上次创建结果待确认，重试会沿用原请求。';
      setAction(view, '重试创建', create);
    }

    async function create(view) {
      const {key, conversationID, messageID, controller} = view;
      const requestID = requestCache.get(key) || makeRequestID();
      requestCache.set(key, requestID);
      cancel.textContent = '关闭';
      status.textContent = '正在创建分支…';
      setAction(view, '创建中…');
      let item;
      try {
        item = await request(path, {method: 'POST', signal: controller.signal,
          body: {conversation_id: conversationID, message_id: messageID, request_id: requestID}});
        if (!branchMatches(item, view)) throw new Error('分支结果与原回答不符');
      } catch (error) {
        if (!isCurrent(view)) return;
        const message = forkError(error);
        if (message) {
          // An expired session can leave a committed result that the user can still recover.
          if (error.status !== 401) requestCache.delete(key);
          status.textContent = message;
          setAction(view, '创建分支');
        } else {
          offerRetry(view);
        }
        return;
      }
      if (!isCurrent(view)) return;
      requestCache.delete(key);
      await openBranch(view, item);
    }

    async function readPreview(view) {
      const {key, controller} = view;
      status.textContent = '正在加载分支预览…';
      setAction(view, '创建分支');
      let data;
      try {
        data = await request(`${path}?${pointParams(view)}`, {signal: controller.signal});
      } catch (error) {
        if (!isCurrent(view)) return;
        const message = forkError(error);
        if (requestCache.get(key) && error.status !== 401) {
          offerRetry(view, message || '分支预览加载失败。');
        } else {
          status.textContent = message || '分支预览加载失败，请重试。';
          if (!message) setAction(view, '重试预览', readPreview);
        }
        return;
      }
      if (!isCurrent(view)) return;
      origin.textContent = data.origin_title;
      edition.textContent = labelEdition(data.edition_id);
      question.textContent = excerpt(data.question, 240);
      answer.textContent = excerpt(data.answer, 400);
      context.textContent = `复制 ${data.copied_turns} 轮完整问答，截止到这条回答。`;
      warning.hidden = !data.context_truncated;
      warning.textContent = '可复制的上下文已截断，较早的问答不会带入分支。';
      preview.hidden = false;
      if (requestCache.get(key)) offerRetry(view);
      else if (data.can_create) {
        status.textContent = '';
        setAction(view, '创建分支', create);
      } else {
        status.textContent = editionUnavailable;
      }
    }

    function appendBranch(view, item) {
      const document = dialog.ownerDocument;
      const row = document.createElement('li');
      row.className = 'chat-fork-branch';
      const choice = document.createElement('button');
      choice.type = 'button';
      choice.className = 'ticket-control chat-fork-branch-choice';
      choice.textContent = item.title || '分支会话';
      choice.addEventListener('click', () => openBranch(view, item));

      const metadata = document.createElement('p');
      metadata.className = 'chat-fork-branch-meta';
      const details = [labelEdition(item.edition_id)];
      if (Number.isSafeInteger(item.copied_turns)) details.push(`已复制 ${item.copied_turns} 轮问答`);
      const date = new Date(item.created_at * 1000);
      if (item.created_at > 0 && !Number.isNaN(date.getTime())) {
        details.push(date.toLocaleString('zh-CN', {dateStyle: 'medium', timeStyle: 'short'}));
      }
      metadata.textContent = details.join(' · ');
      row.appendChild(choice);
      row.appendChild(metadata);
      branchList.appendChild(row);
    }

    async function readBranches(view) {
      if (view.branchLoading) return;
      view.branchLoading = true;
      branchMore.disabled = true;
      branchRetry.hidden = true;
      branchStatus.textContent = '正在加载已有分支…';
      const query = pointParams(view);
      query.set('view', 'branches');
      if (view.branchCursor) query.set('cursor', view.branchCursor);
      try {
        const data = await request(`${path}?${query}`, {signal: view.controller.signal});
        if (!isCurrent(view)) return;
        const next = data?.next_cursor || '';
        if (!Array.isArray(data?.items) || !data.items.every(item => branchMatches(item, view)) ||
            typeof next !== 'string' || (next && next === view.branchCursor)) {
          throw new Error('已有分支列表格式错误');
        }
        for (const item of data.items) {
          if (view.branchIDs.has(item.id)) continue;
          appendBranch(view, item);
          view.branchIDs.add(item.id);
        }
        view.branchCursor = next;
        branchMore.hidden = !next;
        branchStatus.textContent = view.branchIDs.size ? '' : '暂无已创建的分支。';
      } catch (error) {
        if (!isCurrent(view)) return;
        if (error.code === 'fork_invalid_cursor') view.branchCursor = '';
        branchMore.hidden = true;
        branchRetry.hidden = error.status === 401;
        branchStatus.textContent = error.status === 401 ? '请重新登录后查看已有分支。' : '已有分支加载失败，请重试。';
      } finally {
        if (isCurrent(view)) {
          view.branchLoading = false;
          branchMore.disabled = false;
        }
      }
    }

    function open(opener, {conversationID, messageID}) {
      if (!isActive() || !conversationID || !messageID) return;
      current?.controller.abort();
      const view = {opener, conversationID, messageID, key: JSON.stringify([conversationID, messageID]),
        controller: new AbortController(), branchIDs: new Set(), branchCursor: ''};
      current = view;
      preview.hidden = warning.hidden = true;
      resetBranches(true);
      cancel.textContent = requestCache.get(view.key) ? '关闭' : '取消';
      if (!dialog.open) dialog.showModal();
      return Promise.all([readPreview(view), readBranches(view)]);
    }

    dialog.addEventListener('cancel', event => {
      event.preventDefault();
      close();
    });
    dialog.addEventListener('close', () => {
      if (!dialog.open && current) close();
    });
    cancel.addEventListener('click', close);
    confirm.addEventListener('click', () => {
      if (current?.action && !confirm.disabled && isActive()) return current.action(current);
    });
    for (const button of [branchMore, branchRetry]) {
      button.addEventListener('click', () => {
        if (current && isActive() && !button.hidden) return readBranches(current);
      });
    }

    return {open, close};
  }

  if (typeof module !== 'undefined' && module.exports) module.exports = {createChatFork};
  else root.createChatFork = createChatFork;
})(globalThis);
