(function (root) {
  'use strict';

  const api = '/api/conversation';
  const roles = {user: '客户问题', assistant: 'AI 回答'};
  const roleLabel = role => roles[role] || '消息';
  const dateTime = new Intl.DateTimeFormat('zh-CN', {dateStyle: 'medium', timeStyle: 'short'});

  function createChatHistoryWorkspace({dialog, request, openMessage, openSource, isActive, editionLabel, openAttempt}) {
    const doc = dialog.ownerDocument;

    function node(tag, options = {}, children = []) {
      const element = doc.createElement(tag);
      if (options.className) element.className = options.className;
      if (options.id) element.id = options.id;
      if (options.text !== undefined) element.textContent = options.text;
      if (options.label) element.setAttribute('aria-label', options.label);
      if (children.length) element.append(...children);
      return element;
    }

    function button(text, id, action, type = 'button') {
      const element = node('button', {id, text, className: 'ticket-control'});
      element.type = type;
      if (action) element.addEventListener('click', action);
      return element;
    }

    function liveStatus(id) {
      const element = node('p', {id, className: 'ticket-note'});
      element.setAttribute('role', 'status');
      return element;
    }

    function displayDate(seconds) {
      const date = new Date(seconds * 1000);
      if (!seconds || !Number.isFinite(date.getTime())) return null;
      const time = node('time', {text: dateTime.format(date)});
      time.dateTime = date.toISOString();
      return time;
    }

    function messageMeta(message) {
      const metadata = node('p', {className: 'history-meta', text: roleLabel(message.role)});
      const time = displayDate(message.at);
      if (time) metadata.append(' · ', time);
      if (message.edition_id) {
        metadata.append(' · ' + (editionLabel?.(message.edition_id) || '版本 ' + message.edition_id));
      }
      return metadata;
    }

    const heading = node('h2', {id: 'historyWorkspaceTitle', text: '排查记录'});
    const closeButton = button('关闭', 'historyClose', dismiss);
    dialog.setAttribute('aria-labelledby', heading.id);
    const searchTab = button('搜索历史', 'historySearchTab', () => chooseView('search'));
    const savedTab = button('已保存', 'historySavedTab', () => chooseView('saved'));
    const attemptsTab = button('实际排查', 'historyAttemptsTab', () => chooseView('attempts'));
    const tabs = node('nav', {className: 'history-tabs ticket-toolbar', label: '排查记录视图'}, [searchTab, savedTab, attemptsTab]);
    attemptsTab.hidden = !openAttempt;
    const listTabs = {search: searchTab, saved: savedTab, attempts: attemptsTab};
    const emptyList = {
      search: '没有匹配的历史消息。',
      saved: '还没有收藏的消息。',
      attempts: '还没有实际排查记录。可以在一条 AI 回答下记录试过的操作。',
    };

    const searchForm = node('form', {id: 'historySearchForm', className: 'history-search ticket-toolbar', label: '搜索历史'});
    searchForm.setAttribute('role', 'search');
    const query = node('input', {id: 'historyQuery', label: '搜索问题、报错或解法', className: 'ticket-control'});
    query.type = 'search';
    query.placeholder = '搜索问题、报错或解法';
    const role = node('select', {id: 'historyRole', label: '消息类型', className: 'ticket-control'});
    for (const [value, label] of [['all', '全部消息'], ['user', '客户问题'], ['assistant', 'AI 回答']]) {
      const option = node('option', {text: label});
      option.value = value;
      role.append(option);
    }
    const searchButton = button('搜索', 'historySubmit', null, 'submit');
    searchForm.append(query, role, searchButton);
    searchForm.addEventListener('submit', event => {
      event.preventDefault();
      if (!visible() || selected) return;
      const text = query.value.trim();
      if (!text || [...text].length > 120) {
        stopListRead();
        clearListRetry();
        listStatus.textContent = '请输入 1 到 120 个字的搜索词。';
        query.focus();
        return;
      }
      return loadList('search', {query: text, role: role.value});
    });

    const list = node('ol', {id: 'historyResults', className: 'history-list'});
    const listStatus = liveStatus('historyListStatus');
    const more = button('加载更多', 'historyMore', loadMore);
    const retryList = button('重试读取', 'historyListReload', () => retryPage?.());
    const resultsPane = node('section', {label: '历史记录列表'}, [tabs, searchForm, listStatus, list, more, retryList]);
    list.tabIndex = -1;

    const back = button('返回记录列表', 'historyBack', leaveContext);
    const jump = button('返回原对话', 'historyJump', jumpToMessage);
    jump.className += ' ticket-primary';
    const contextHeading = node('h3', {id: 'historyContextTitle'});
    contextHeading.tabIndex = -1;
    const contextStatus = liveStatus('historyContextStatus');
    const contextReload = button('重新读取上下文', 'historyContextReload', loadContext);
    const contextList = node('ol', {className: 'history-context-list', label: '消息上下文'});
    const note = node('textarea', {id: 'historyNote', className: 'history-note'});
    note.rows = 3;
    const noteLabel = node('label', {text: '排查备注（选填）'});
    noteLabel.htmlFor = note.id;
    const save = button('保存记录', 'historySave', null, 'submit');
    const remove = button('取消保存', 'historyRemove', () => changeBookmark('DELETE'));
    const noteReload = button('重新读取保存状态', 'historyNoteReload', loadBookmark);
    const noteStatus = liveStatus('historyNoteStatus');
    const noteForm = node('form', {id: 'historyNoteForm'}, [
      noteLabel, note, node('div', {className: 'history-actions ticket-toolbar'}, [save, remove, noteReload]), noteStatus,
    ]);
    noteForm.addEventListener('submit', event => {
      event.preventDefault();
      if ([...note.value].length > 500) {
        noteStatus.textContent = '备注最多 500 字。';
        note.focus();
        return;
      }
      return changeBookmark('PUT');
    });
    const contextPane = node('section', {id: 'historyContext', className: 'history-context', label: '历史消息预览'}, [
      node('div', {className: 'history-actions ticket-toolbar'}, [back, jump]), contextHeading, contextStatus, contextReload, contextList, noteForm,
    ]);
    const body = node('div', {className: 'drawer-body history-workspace-body'}, [resultsPane, contextPane]);
    dialog.replaceChildren(node('header', {className: 'drawer-head'}, [heading, closeButton]), body);
    dialog.addEventListener('cancel', event => { event.preventDefault(); dismiss(); });
    dialog.addEventListener('close', () => {
      if (!dialog.open) reset();
    });

    let opener;
    let view = 'search';
    let lists = {};
    let listController;
    let retryPage;
    let contextController;
    let bookmarkController;
    let selected;
    let savedItem = null;
    let bookmarkState = 'loading';
    let writePending = false;
    let contextReady = false;

    function visible() {
      return dialog.open && isActive();
    }

    function stopListRead() {
      if (listController) {
        listController.abort();
        listStatus.textContent = '';
      }
      listController = undefined;
      more.setAttribute('aria-disabled', 'false');
      list.setAttribute('aria-busy', 'false');
    }

    function clearListRetry() {
      retryPage = undefined;
      retryList.hidden = true;
    }

    function stopContextRead() {
      contextController?.abort();
      contextController = undefined;
      bookmarkController?.abort();
      bookmarkController = undefined;
    }

    function reset() {
      stopListRead();
      clearListRetry();
      stopContextRead();
      resultsPane.hidden = false;
      contextPane.hidden = true;
      contextHeading.textContent = '';
      contextStatus.textContent = '';
      contextReload.hidden = true;
      contextList.replaceChildren();
      note.value = '';
      noteStatus.textContent = '';
      list.replaceChildren();
      listStatus.textContent = '';
      query.value = '';
      role.value = 'all';
      view = 'search';
      lists = {};
      selected = undefined;
      savedItem = null;
      contextReady = false;
      writePending = false;
      bookmarkState = 'loading';
      updateActions();
    }

    function open(buttonToRestore) {
      if (!isActive()) return false;
      if (dialog.open) return true;
      reset();
      opener = buttonToRestore;
      dialog.showModal();
      renderList();
      query.focus();
      return true;
    }

    function close(restoreFocus = true) {
      if (!dialog.open) return;
      const previous = opener;
      opener = undefined;
      dialog.close();
      reset();
      if (restoreFocus && isActive() && previous?.isConnected !== false) previous?.focus();
    }

    function dismiss() {
      if (!writePending) close();
    }

    function openAt(buttonToRestore, item) {
      if (!open(buttonToRestore)) return;
      return preview(item, buttonToRestore);
    }

    function chooseView(nextView) {
      if (!visible() || selected || view === nextView) return;
      stopListRead();
      clearListRetry();
      view = nextView;
      renderList();
      if (view === 'attempts' || (view === 'saved' && !lists.saved)) return loadList(view);
    }

    function loadMore() {
      const page = lists[view];
      if (visible() && !selected && page?.cursor && !listController) return loadList(view, page.filters, page.cursor);
    }

    function renderList() {
      const page = lists[view];
      const searchView = view === 'search';
      for (const [key, tab] of Object.entries(listTabs)) tab.setAttribute('aria-pressed', key === view);
      searchForm.hidden = !searchView;
      more.hidden = !page?.cursor;
      list.replaceChildren(...(page?.items || []).map(resultRow));
      listStatus.textContent = page?.items?.length || !page ? '' : emptyList[view];
    }

    async function loadList(targetView, filters, cursor) {
      stopListRead();
      const focusRetry = doc.activeElement === retryList;
      clearListRetry();
      const controller = new AbortController();
      listController = controller;
      const isCurrent = () => visible() && view === targetView && listController === controller;
      if (!cursor) {
        lists[targetView] = undefined;
        renderList();
      }
      more.setAttribute('aria-disabled', 'true');
      list.setAttribute('aria-busy', 'true');
      listStatus.textContent = '正在读取…';
      if (focusRetry) list.focus();
      try {
        const search = targetView === 'search';
        const path = api + (search ? '/search' : targetView === 'attempts' ? '/attempts' : '/saved') +
          (!search && cursor ? '?' + new URLSearchParams({cursor}) : '');
        const options = {signal: controller.signal};
        if (search) {
          options.method = 'POST';
          options.data = cursor ? {...filters, cursor} : filters;
        }
        const page = await request(path, options);
        if (!isCurrent()) return;
        if (!Array.isArray(page?.items)) throw new Error('历史记录格式异常，请重试。');
        const oldItems = cursor ? lists[targetView]?.items || [] : [];
        // An updated bookmark can have moved across the active page boundary.
        const seen = new Set(oldItems.map(item => item.message_id));
        const nextItems = page.items.filter(item => !seen.has(item.message_id));
        lists[targetView] = {items: [...oldItems, ...nextItems], cursor: page.next_cursor, filters};
        if (cursor) {
          const lastPageFocused = !page.next_cursor && doc.activeElement === more;
          list.append(...nextItems.map(resultRow));
          more.hidden = !page.next_cursor;
          if (lastPageFocused) list.focus();
          listStatus.textContent = '已加载 ' + lists[targetView].items.length + ' 条记录。';
        } else renderList();
      } catch (error) {
        if (isCurrent()) {
          listStatus.textContent = error?.message || '读取失败，请重试。';
          retryPage = () => loadList(targetView, filters, cursor);
          retryList.hidden = false;
        }
      } finally {
        if (listController === controller) {
          listController = undefined;
          more.setAttribute('aria-disabled', 'false');
          list.setAttribute('aria-busy', 'false');
        }
      }
    }

    function resultRow(item) {
      if (view === 'attempts') return attemptRow(item);
      const title = node('strong', {className: 'history-result-title', text: item.conversation_title || '未命名会话'});
      const snippet = node('p', {className: 'history-excerpt', text: item.snippet || ''});
      const details = button('预览上下文', undefined, () => preview(item, details));
      details.setAttribute('aria-label', '预览' + (item.conversation_title || '未命名会话') + '的消息上下文');
      const row = node('li', {className: 'history-result'}, [title, messageMeta(item), snippet]);
      if (item.note) row.append(node('p', {className: 'history-excerpt', text: '备注：' + item.note}));
      row.append(details);
      return row;
    }

    function attemptRow(item) {
      const titleText = item.conversation_title || '未命名会话';
      const title = node('strong', {className: 'history-result-title', text: titleText});
      const meta = node('p', {className: 'history-meta', text: '排查记录更新于 '});
      const time = displayDate(item.at);
      if (time) meta.append(time);
      if (item.edition_id) meta.append(' · ' + (editionLabel?.(item.edition_id) || '版本 ' + item.edition_id));
      const snippet = node('p', {className: 'history-excerpt', text: item.snippet});
      const count = node('p', {className: 'history-meta', text: [
        item.total + ' 条操作',
        item.failed ? item.failed + ' 条问题仍在' : '',
        item.blocked ? item.blocked + ' 条无法执行' : '',
        item.worked ? item.worked + ' 条已奏效' : '',
      ].filter(Boolean).join(' · ')});
      const last = node('p', {className: 'history-excerpt', text: '最后记录的操作：' + item.last_action});
      const review = button('查看排查记录', undefined, () => {
        if (!visible()) return;
        close(false);
        openAttempt(item);
      });
      review.setAttribute('aria-label', '查看 ' + titleText + ' 的排查记录');
      const jumpToAnswer = button('返回原回答', undefined, () => {
        if (!visible()) return;
        close(false);
        openMessage(item.conversation_id, item.message_id, item.conversation_title);
      });
      jumpToAnswer.setAttribute('aria-label', '返回 ' + titleText + ' 的原回答');
      const actions = node('div', {className: 'history-actions ticket-toolbar'}, [review, jumpToAnswer]);
      return node('li', {className: 'history-result'}, [title, meta, snippet, count, last, actions]);
    }

    function preview(item, fromButton) {
      if (!visible() || writePending || !item?.conversation_id || !item?.message_id) return;
      stopListRead();
      stopContextRead();
      selected = {item: {...item}, fromButton};
      contextReady = false;
      savedItem = null;
      bookmarkState = 'loading';
      resultsPane.hidden = true;
      contextPane.hidden = false;
      contextHeading.textContent = item.conversation_title || '历史消息';
      contextList.replaceChildren();
      note.value = '';
      noteStatus.textContent = '';
      updateActions();
      body.scrollTop = 0;
      contextHeading.focus();
      return Promise.all([loadContext(), loadBookmark()]);
    }

    async function loadContext() {
      if (!visible() || !selected || contextController) return;
      const record = selected;
      const focusRetry = doc.activeElement === contextReload;
      contextReload.hidden = true;
      contextStatus.textContent = '正在读取上下文…';
      if (focusRetry) contextHeading.focus();
      const controller = new AbortController();
      contextController = controller;
      const current = () => visible() && selected === record && contextController === controller;
      const {conversation_id, message_id} = record.item;
      try {
        const data = await request(api + '/context?' + new URLSearchParams({conversation_id, message_id}), {
          signal: controller.signal,
        });
        if (!current()) return;
        if (data?.conversation_id !== conversation_id || data?.message_id !== message_id ||
            !Array.isArray(data.messages) || !data.messages.some(message => message.id === message_id)) {
          throw new Error('未读到这条历史消息。');
        }
        record.item.conversation_title = data.conversation_title || record.item.conversation_title;
        contextHeading.textContent = record.item.conversation_title || '历史消息';
        contextList.replaceChildren(...data.messages.map(message => contextMessage(message, message_id)));
        contextReady = true;
        contextStatus.textContent = '';
        updateActions();
      } catch (error) {
        if (current()) {
          contextStatus.textContent = error?.message || '读取消息失败，请重试。';
          contextReload.hidden = false;
        }
      } finally {
        if (contextController === controller) contextController = undefined;
      }
    }

    function contextMessage(message, targetID) {
      const row = node('li', {className: 'history-message'}, [
        messageMeta(message), node('p', {className: 'history-excerpt', text: message.content}),
      ]);
      if (message.id === targetID) {
        row.className += ' history-message-match';
        row.setAttribute('aria-current', 'true');
      }
      const citations = Array.isArray(message.sources) ? message.sources.filter(source => source?.title) : [];
      if (citations.length) {
        const links = citations.map(source => {
          if (!source.id) return node('span', {text: source.title});
          const element = button(source.title, undefined, () => {
            if (visible()) openSource(source, element);
          });
          return element;
        });
        row.append(node('div', {className: 'history-actions ticket-toolbar', label: '参考来源'}, links));
      }
      return row;
    }

    function bookmarkPath(record) {
      return api + '/saved/' + encodeURIComponent(record.item.message_id);
    }

    async function loadBookmark() {
      if (!selected || !visible() || writePending) return;
      const record = selected;
      bookmarkController?.abort();
      const controller = new AbortController();
      bookmarkController = controller;
      const current = () => visible() && selected === record && bookmarkController === controller;
      bookmarkState = 'loading';
      noteStatus.textContent = '正在核对保存状态…';
      updateActions();
      try {
        const data = await request(bookmarkPath(record), {signal: controller.signal});
        if (!current()) return;
        if (!data || !('item' in data)) throw new Error('保存状态读取失败，请重试。');
        savedItem = data.item;
        note.value = savedItem?.note || '';
        bookmarkState = 'ready';
        noteStatus.textContent = savedItem ? '已保存到排查记录。' : '';
      } catch (error) {
        if (!current()) return;
        bookmarkState = 'error';
        noteStatus.textContent = error?.message || '保存状态读取失败，请重试。';
      }
      if (current()) updateActions();
    }

    function updateActions() {
      closeButton.disabled = back.disabled = writePending;
      jump.disabled = writePending || !contextReady;
      noteForm.hidden = !contextReady;
      const editable = contextReady && bookmarkState === 'ready' && !writePending;
      note.disabled = save.disabled = !editable;
      remove.hidden = !savedItem;
      remove.disabled = !editable;
      noteReload.hidden = bookmarkState !== 'error';
      save.textContent = savedItem ? '保存备注' : '保存记录';
    }

    async function changeBookmark(method) {
      const record = selected;
      if (!record || !visible() || !contextReady || bookmarkState !== 'ready' || writePending ||
          (method === 'DELETE' && !savedItem)) return;
      writePending = true;
      noteStatus.textContent = method === 'DELETE' ? '正在取消保存…' : '正在保存…';
      updateActions();
      try {
        const options = {method};
        if (method === 'PUT') options.data = {note: note.value};
        const data = await request(bookmarkPath(record), options);
        if (!visible() || selected !== record) return;
        if (method === 'PUT' && data?.item?.message_id !== record.item.message_id) {
          throw new Error('暂未确认记录已保存，请稍后重试。');
        }
        savedItem = method === 'PUT' ? data.item : null;
        note.value = savedItem?.note || '';
        lists.saved = undefined;
        noteStatus.textContent = savedItem ? '已保存到排查记录。' : '已取消保存。';
      } catch (error) {
        if (visible() && selected === record) {
          noteStatus.textContent = error?.message || '操作尚未确认，请重试。';
        }
      } finally {
        if (selected === record) {
          writePending = false;
          updateActions();
        }
      }
    }

    function leaveContext() {
      if (!visible() || !selected || writePending) return;
      const {fromButton} = selected;
      stopContextRead();
      selected = undefined;
      contextPane.hidden = true;
      resultsPane.hidden = false;
      if (view === 'saved' && !lists.saved) {
        savedTab.focus();
        return loadList('saved');
      }
      if (fromButton?.isConnected !== false && resultsPane.contains(fromButton)) fromButton.focus();
      else (view === 'search' ? query : listTabs[view]).focus();
    }

    function jumpToMessage() {
      if (!selected || !visible() || !contextReady || writePending) return;
      const {conversation_id, message_id, conversation_title} = selected.item;
      close(false);
      return openMessage(conversation_id, message_id, conversation_title);
    }

    reset();
    return {open, openAt, close};
  }

  if (typeof module !== 'undefined' && module.exports) module.exports = {createChatHistoryWorkspace};
  else root.createChatHistoryWorkspace = createChatHistoryWorkspace;
})(globalThis);
