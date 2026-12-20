(function (root) {
  'use strict';

  const maxEntries = 15;
  const outcomeLabels = new Map([
    ['failed', '问题仍在'],
    ['blocked', '无法执行'],
    ['worked', '已奏效'],
  ]);

  function pathFor(scope) {
    return '/api/conversation/' + encodeURIComponent(scope.conversationID)
      + '/answers/' + encodeURIComponent(scope.messageID) + '/attempts';
  }

  function createElement(doc, tag, {text, className, id} = {}) {
    const element = doc.createElement(tag);
    if (text !== undefined) element.textContent = text;
    if (className) element.className = className;
    if (id) element.id = id;
    return element;
  }

  function button(doc, text, onClick, id) {
    const action = createElement(doc, 'button', {text, id, className: 'ticket-control'});
    action.type = 'button';
    action.addEventListener('click', onClick);
    return action;
  }

  function entryDetails(doc, entry) {
    const text = createElement(doc, 'div', {className: 'attempt-content'});
    text.append(
      createElement(doc, 'strong', {text: entry.action}),
      createElement(doc, 'span', {text: '结果：' + outcomeLabels.get(entry.outcome)}),
    );
    if (entry.note) text.append(createElement(doc, 'span', {text: '备注：' + entry.note}));
    return text;
  }

  function labelledInput(doc, text, control) {
    const label = createElement(doc, 'label', {text});
    label.htmlFor = control.id;
    return label;
  }

  function entryID() {
    return Array.from(crypto.getRandomValues(new Uint8Array(16)), byte => byte.toString(16).padStart(2, '0')).join('');
  }

  function buildAttemptFollowup(entry, question) {
    const lines = [];
    if (question) lines.push('原问题：' + [...question.trim()].slice(0, 500).join(''));
    lines.push('我实际试过：' + entry.action, '结果：' + outcomeLabels.get(entry.outcome));
    if (entry.note) lines.push('补充现象：' + entry.note);
    lines.push(entry.outcome === 'worked'
      ? '还有哪些可核对的现象，能确认问题已经解决？'
      : '根据这个结果，接下来应该先核对什么？');
    return lines.join('\n');
  }

  function createTroubleshootingJournal({dialog, request, isActive, prepareFollowup}) {
    const doc = dialog.ownerDocument;
    const title = createElement(doc, 'h2', {text: '本回答的排查记录', id: 'attemptHeading'});
    const context = createElement(doc, 'p', {className: 'ticket-note attempt-context'});
    const summary = createElement(doc, 'p', {className: 'ticket-note'});
    const entries = createElement(doc, 'ol', {className: 'attempt-list'});
    const status = createElement(doc, 'p', {id: 'attemptStatus', className: 'ticket-note'});
    status.setAttribute('role', 'status');
    const close = button(doc, '关闭', () => hide(true), 'closeAttempts');
    const reload = button(doc, '重新读取', () => load(active), 'reloadAttempts');
    const add = button(doc, '添加操作', () => startEdit(null), 'addAttempt');
    const retry = button(doc, '核对保存结果', () => submit(active, active.operation), 'retryAttempt');
    const heading = createElement(doc, 'header', {className: 'drawer-head'});
    heading.append(title, close);

    const form = createElement(doc, 'form', {className: 'attempt-editor'});
    const formTitle = createElement(doc, 'h3');
    const action = createElement(doc, 'input', {id: 'attemptAction'});
    const outcome = createElement(doc, 'select', {id: 'attemptOutcome'});
    const note = createElement(doc, 'textarea', {id: 'attemptNote'});
    const actionLabel = labelledInput(doc, '实际操作（最多 140 字）', action);
    const outcomeLabel = labelledInput(doc, '操作结果', outcome);
    const noteLabel = labelledInput(doc, '备注（可选，最多 500 字）', note);
    action.maxLength = 280;
    note.rows = 3;
    note.maxLength = 1000;
    for (const [value, label] of [['', '选择结果'], ...outcomeLabels]) {
      const option = createElement(doc, 'option', {text: label});
      option.value = value;
      outcome.append(option);
    }
    const editorActions = createElement(doc, 'div', {className: 'attempt-actions'});
    const save = createElement(doc, 'button', {id: 'saveAttempt', className: 'ticket-control'});
    save.type = 'submit';
    const cancel = button(doc, '取消编辑', () => {
      if (!active || active.operation) return;
      active.draft = null;
      active.notice = '';
      render(active);
      add.focus();
    });
    editorActions.append(save, cancel);
    form.append(formTitle, actionLabel, action, outcomeLabel, outcome, noteLabel, note, editorActions);

    const deletePrompt = createElement(doc, 'div', {className: 'attempt-actions'});
    const deleteLabel = createElement(doc, 'p');
    const deleteConfirm = button(doc, '确认移除', () => {
      const state = active;
      if (!state?.removing || state.operation || state.loading || state.stale) return;
      mutate(state, 'remove', state.removing);
    });
    const deleteCancel = button(doc, '取消移除', () => {
      if (!active || active.operation) return;
      const previous = active.removing;
      active.removing = null;
      render(active);
      const opener = entries.querySelector('[data-remove-id="' + previous.id + '"]');
      opener?.focus();
    });
    deletePrompt.append(deleteLabel, deleteConfirm, deleteCancel);

    const toolbar = createElement(doc, 'div', {className: 'attempt-actions'});
    toolbar.append(add, reload, retry);
    const content = createElement(doc, 'div', {className: 'attempt-dialog-body'});
    content.append(context, status, summary, entries, toolbar, form, deletePrompt);
    dialog.replaceChildren(heading, content);
    dialog.setAttribute('aria-labelledby', title.id);

    const unfinished = new Map();
    let active = null;

    function hide(restoreFocus) {
      if (!active) return;
      const state = active;
      active = null;
      if (!state.draft && !state.operation) unfinished.delete(state.path);
      if (dialog.open) dialog.close();
      if (restoreFocus && state.opener.isConnected) state.opener.focus();
    }

    dialog.addEventListener('cancel', event => {
      event.preventDefault();
      hide(true);
    });

    function open(scope, opener) {
      if (!isActive() || !scope.conversationID || !scope.messageID) return;
      if (active) hide(false);
      const path = pathFor(scope);
      const state = unfinished.get(path) || {
        path, journal: null, loading: false, stale: false, draft: null,
        removing: null, operation: null, reconcile: null, saving: false, notice: '',
      };
      unfinished.set(path, state);
      active = state;
      state.opener = opener;
      state.scope = scope;
      state.removing = null;
      if (state.draft) showFields(state.draft);
      render(state);
      dialog.showModal();
      close.focus();
      if (!state.operation && !state.loading) load(state);
    }

    function rememberFields() {
      if (!active?.draft) return;
      Object.assign(active.draft, {action: action.value, outcome: outcome.value, note: note.value});
    }

    form.addEventListener('input', rememberFields);
    form.addEventListener('change', rememberFields);

    function showFields(draft) {
      action.value = draft.action;
      outcome.value = draft.outcome;
      note.value = draft.note;
    }

    function startEdit(entry) {
      const state = active;
      if (!state?.journal || state.loading || state.stale || state.operation || state.draft) return;
      if (!entry && state.journal.entries.length >= maxEntries) return;
      state.draft = entry ? {...entry, base: entry} : {id: '', action: '', outcome: '', note: '', base: null};
      state.removing = null;
      state.notice = '';
      showFields(state.draft);
      render(state);
      action.focus();
    }

    function confirmRemoval(entry) {
      if (!active || active.draft || active.operation || active.loading || active.stale) return;
      active.removing = entry;
      active.notice = '';
      render(active);
      deleteCancel.focus();
    }

    function followUp(state, entry, control) {
      if (state !== active || !isActive() || state.stale || state.operation) return;
      const result = prepareFollowup(state.scope, buildAttemptFollowup(entry, state.scope.question || ''), () => hide(false));
      if (result) {
        status.textContent = result;
        control.focus();
      }
    }

    function sameEntry(left, right) {
      return left && right && left.action === right.action && left.outcome === right.outcome && left.note === right.note;
    }

    async function load(state) {
      if (!state || !isActive() || state.loading || state.operation) return;
      state.loading = true;
      state.notice = '正在读取排查记录…';
      render(state);
      try {
        state.journal = await request(state.path);
        if (!isActive()) return;
        state.stale = false;
        state.notice = '';
        if (state.reconcile && reconcileSave(state)) return;
        if (state.draft?.base) {
          const current = state.journal.entries.find(entry => entry.id === state.draft.id);
          if (!current) {
            state.draft.id = '';
            state.draft.base = null;
            state.draft.conflict = true;
            state.notice = '原记录已被移除。你可以把当前内容另存为新记录。';
          } else if (!sameEntry(state.draft.base, current)) {
            state.draft.conflict = true;
            state.draft.base = current;
            state.notice = '原记录已被更新。请对照列表里的最新内容，再决定是否保存你的修改。';
          }
        }
      } catch (error) {
        if (!isActive()) return;
        state.stale = true;
        state.notice = error.status === 404 ? '此回答已无法读取。' : '读取排查记录失败，请重试。';
      } finally {
        state.loading = false;
        render(state);
      }
    }

    function reconcileSave(state) {
      const operation = state.reconcile;
      state.reconcile = null;
      const current = state.journal.entries.find(entry => entry.id === operation.entry.id);
      if (operation.kind === 'remove' ? !current : sameEntry(operation.entry, current)) {
        state.draft = null;
        state.notice = operation.kind === 'remove' ? '已核对，记录已移除。' : '已核对，排查记录已保存。';
        if (active !== state) unfinished.delete(state.path);
        return true;
      }
      if (operation.kind === 'remove') {
        state.notice = '记录已更新，请核对最新内容后再移除。';
      } else if (operation.kind === 'add') {
        if (current) {
          state.draft.id = current.id;
          state.draft.base = operation.entry;
        } else {
          state.notice = '其他操作已更新，你的输入已保留。请核对后保存。';
        }
      }
      return false;
    }

    form.addEventListener('submit', event => {
      event.preventDefault();
      const state = active;
      if (!state?.draft || state.loading || state.stale || state.operation || !isActive()) return;
      rememberFields();
      const draft = state.draft;
      const values = {action: draft.action.trim(), outcome: draft.outcome, note: draft.note.trim()};
      let invalid = null;
      if (!values.action || [...values.action].length > 140) invalid = [action, '请填写 1 至 140 字的实际操作。'];
      else if (!outcomeLabels.has(values.outcome)) invalid = [outcome, '请先选择操作结果。'];
      else if ([...values.note].length > 500) invalid = [note, '备注最多 500 字。'];
      if (invalid) {
        state.notice = invalid[1];
        render(state);
        invalid[0].focus();
        return;
      }
      if (!draft.id && state.journal.entries.length >= maxEntries) {
        state.notice = '此回答最多保存 15 条排查记录。请先取消编辑，再移除一条记录。';
        render(state);
        return;
      }
      mutate(state, draft.id ? 'edit' : 'add', {id: draft.id || entryID(), ...values});
    });

    function mutate(state, kind, entry) {
      const current = state.journal;
      let next = current.entries;
      if (kind === 'add') next = [...next, entry];
      if (kind === 'edit') next = next.map(item => item.id === entry.id ? entry : item);
      if (kind === 'remove') next = next.filter(item => item.id !== entry.id);
      submit(state, {kind, entry, payload: {revision: current.revision, entries: next}});
    }

    async function submit(state, operation) {
      if (!state || !operation || state.saving || !isActive()) return;
      state.operation = operation;
      state.saving = true;
      state.notice = '正在保存排查记录…';
      render(state);
      let refresh = false;
      try {
        state.journal = await request(state.path, {method: 'PUT', data: operation.payload});
        if (!isActive()) return;
        state.operation = state.draft = state.removing = null;
        state.notice = operation.kind === 'remove' ? '已移除记录。' : '已保存排查记录。';
        if (active !== state) unfinished.delete(state.path);
      } catch (error) {
        if (!isActive()) return;
        if (error.status === 409) {
          state.operation = state.removing = null;
          state.reconcile = operation;
          state.stale = true;
          refresh = true;
        } else if (error.status === 422 || error.status === 404) {
          state.operation = null;
          state.notice = error.status === 404 ? '此回答已无法读取。' : '记录未通过校验。请核对操作和备注。';
        } else {
          state.notice = '尚未确认是否保存。核对后可继续编辑。';
        }
      } finally {
        state.saving = false;
        if (refresh && active === state) {
          await load(state);
        }
        if (active === state) {
          render(state);
          if (!state.draft && !state.removing && !state.operation) add.focus();
          else if (state.operation && !state.saving) retry.focus();
        }
      }
    }

    function render(state) {
      if (state !== active || !isActive()) return;
      const list = state.journal?.entries || [];
      context.textContent = state.scope.label || '';
      context.hidden = !state.scope.label;
      status.textContent = state.notice;
      summary.textContent = state.journal
        ? list.length ? '已保存 ' + list.length + ' 条记录。' : '还没有记录。可以记下你实际试过的操作和结果。'
        : '';
      const blocked = state.loading || state.stale || !state.journal || Boolean(state.operation);
      entries.replaceChildren(...list.map(entry => {
        const row = createElement(doc, 'li', {className: 'attempt-row'});
        const tools = createElement(doc, 'div', {className: 'attempt-actions'});
        const edit = button(doc, '编辑', () => startEdit(entry));
        const remove = button(doc, '移除', () => confirmRemoval(entry));
        edit.setAttribute('aria-label', '编辑：' + entry.action);
        remove.setAttribute('aria-label', '移除：' + entry.action);
        remove.dataset.removeId = entry.id;
        edit.disabled = remove.disabled = blocked || Boolean(state.draft || state.removing);
        if (prepareFollowup) {
          const ask = button(doc, '带结果追问', () => followUp(state, entry, ask));
          ask.setAttribute('aria-label', '带排查结果追问：' + entry.action);
          ask.disabled = edit.disabled;
          tools.append(ask);
        }
        tools.append(edit, remove);
        row.append(entryDetails(doc, entry), tools);
        return row;
      }));
      add.disabled = blocked || list.length >= maxEntries || Boolean(state.draft || state.removing);
      add.hidden = !state.journal;
      reload.hidden = !state.stale || Boolean(state.operation);
      reload.disabled = state.loading;
      retry.hidden = !state.operation || state.saving;
      form.hidden = !state.draft;
      if (state.draft) {
        formTitle.textContent = state.draft.id ? '编辑记录' : '添加记录';
        save.textContent = state.draft.conflict
          ? state.draft.id ? '保存我的修改' : '另存为新记录'
          : '保存记录';
      }
      action.disabled = outcome.disabled = note.disabled = Boolean(state.operation);
      save.disabled = blocked;
      cancel.disabled = Boolean(state.operation);
      deletePrompt.hidden = !state.removing;
      deleteLabel.textContent = state.removing ? '移除「' + state.removing.action + '」这条记录？' : '';
      deleteConfirm.disabled = blocked;
      deleteCancel.disabled = Boolean(state.operation);
    }

    return {open, close: () => hide(false)};
  }

  function createTroubleshootingShare({container, request, isActive, onLoadingChange}) {
    const doc = container.ownerDocument;
    const summary = createElement(doc, 'p', {className: 'ticket-note'});
    summary.setAttribute('role', 'status');
    const body = createElement(doc, 'div', {className: 'attempt-share-items'});
    const refresh = button(doc, '重新读取排查记录', () => load(active));
    container.append(summary, body, refresh);
    let active = null;
    let disabled = false;

    function eligible(state) {
      return state && active === state && isActive();
    }

    async function load(state, changed = false) {
      if (!eligible(state)) return;
      const loadID = ++state.loadID;
      state.journal = null;
      state.loading = true;
      onLoadingChange();
      body.replaceChildren();
      summary.textContent = '正在读取该回答的排查记录…';
      refresh.hidden = true;
      const isCurrent = () => eligible(state) && state.loadID === loadID;
      try {
        const journal = await request(pathFor(state.scope));
        if (!isCurrent()) return;
        state.journal = journal;
        summary.textContent = changed
          ? '排查记录已更新。请重新勾选要交给客服的内容。'
          : journal.entries.length
            ? '首次创建工单时附上你勾选的记录。已关联的工单会保留原有内容。'
            : '';
        for (const entry of journal.entries) {
          const label = createElement(doc, 'label', {className: 'attempt-share-entry'});
          const control = createElement(doc, 'input');
          control.type = 'checkbox';
          control.value = entry.id;
          control.disabled = disabled;
          label.append(control, entryDetails(doc, entry));
          body.append(label);
        }
        container.hidden = !journal.entries.length && !changed;
      } catch {
        if (!isCurrent()) return;
        summary.textContent = '未能读取排查记录。可以重试，也可以直接提交工单。';
        refresh.hidden = false;
      } finally {
        if (isCurrent()) {
          state.loading = false;
          onLoadingChange();
        }
      }
    }

    function close() {
      active = null;
      disabled = false;
      refresh.disabled = false;
      body.replaceChildren();
      container.hidden = true;
    }

    return {
      open(scope) {
        close();
        if (!scope.conversationID || !scope.messageID || !isActive()) return;
        active = {scope, journal: null, loadID: 0};
        container.hidden = false;
        load(active);
      },
      close,
      loading: () => Boolean(active?.loading),
      reloadChanged() {
        if (active) {
          container.hidden = false;
          load(active, true);
        }
      },
      setDisabled(value) {
        disabled = value;
        refresh.disabled = value;
        for (const input of body.querySelectorAll('input')) input.disabled = value;
      },
      selection() {
        if (!active?.journal) return null;
        const entryIDs = Array.from(body.querySelectorAll('input:checked'), input => input.value);
        return entryIDs.length ? {revision: active.journal.revision, entry_ids: entryIDs} : null;
      },
    };
  }

  root.createTroubleshootingJournal = createTroubleshootingJournal;
  root.createTroubleshootingShare = createTroubleshootingShare;
  if (typeof module !== 'undefined' && module.exports) {
    module.exports = {createTroubleshootingJournal, createTroubleshootingShare};
  }
})(globalThis);
