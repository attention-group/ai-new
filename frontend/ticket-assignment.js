(function (root) {
  'use strict';

  const labels = {
    claim: '认领', offer: '发起交接', accept: '接受交接', decline: '婉拒交接', cancel: '撤回交接', release: '归还队列',
  };
  const success = {
    claim: '已由你负责。', offer: '已发出交接，仍由你负责，直至对方接受。',
    accept: '已接受交接，现在可以回复客户。', decline: '已婉拒交接，工单仍由原负责人处理。',
    cancel: '已撤回交接。', release: '已归还待认领队列。',
  };
  const writingConflicts = new Set(['TICKET_ASSIGNMENT_CHANGED', 'TICKET_ASSIGNMENT_DENIED', 'TICKET_ASSIGNMENT_REQUEST_USED']);

  function assignmentLabel(snapshot, personID) {
    if (!snapshot?.owner?.id) return '待认领';
    if (snapshot.target?.id === personID) return '待你接手 · ' + snapshot.owner.name;
    if (snapshot.target?.id) return snapshot.owner.name + ' → ' + snapshot.target.name + ' 待接手';
    return '负责人 · ' + (snapshot.owner.id === personID ? '我' : snapshot.owner.name);
  }

  function createTicketAssignment({doc, request, isActive, onChanged, onPermission, formatTime, requestID}) {
    const cache = new Map();
    let current = null;

    function node(tag, text = '', className = '') {
      const element = doc.createElement(tag);
      if (text) element.textContent = text;
      if (className) element.className = className;
      return element;
    }

    function button(text, action, name) {
      const control = node('button', text, 'btn btn-ghost');
      control.type = 'button';
      control.dataset.assignmentAction = name;
      control.addEventListener('click', action);
      return control;
    }

    function labelled(text, id, control) {
      const label = node('label', text);
      label.htmlFor = id;
      control.id = id;
      return label;
    }

    function mount(ticket, host) {
      if (!host) return;
      const previous = cache.get(ticket.id);
      const state = previous || {
        ticket: ticket.id, data: null, note: '', editor: '', staff: [], target: '', staffTerm: '',
        pending: null, saving: false, notice: '', staffNotice: '', epoch: 0, staffEpoch: 0,
      };
      cache.set(ticket.id, state);
      const detail = node('p', '', 'assignment-summary');
      const notice = node('p', '', 'support-note support-status');
      notice.setAttribute('role', 'status');
      const tools = node('div', '', 'assignment-actions');
      const form = node('section', '', 'assignment-editor');
      const formTitle = node('h4');
      const staff = node('div', '', 'assignment-staff');
      const search = node('input');
      search.type = 'search';
      search.maxLength = 100;
      const searchLabel = labelled('搜索客服姓名', 'assignmentStaffQuery', search);
      const searchButton = button('搜索', () => loadStaff(state), 'search-staff');
      search.value = state.staffTerm;
      search.addEventListener('input', () => { state.staffTerm = search.value; });
      search.addEventListener('keydown', event => {
        if (event.key !== 'Enter') return;
        event.preventDefault();
        loadStaff(state);
      });
      const selection = node('select');
      const selectionLabel = labelled('接手客服', 'assignmentStaffTarget', selection);
      selection.addEventListener('change', () => { state.target = selection.value; });
      const staffStatus = node('p', '', 'support-note');
      staffStatus.setAttribute('role', 'status');
      const lookup = node('div', '', 'assignment-actions');
      lookup.append(search, searchButton);
      staff.append(searchLabel, lookup, staffStatus, selectionLabel, selection);

      const note = node('textarea');
      note.rows = 3;
      note.maxLength = 1000;
      note.value = state.note;
      note.addEventListener('input', () => { state.note = note.value; });
      const noteLabel = labelled('内部备注', 'assignmentNote', note);
      const confirm = button('确定', () => confirmEditor(state), 'confirm');
      const cancel = button('收起编辑', () => { state.editor = ''; render(state); }, 'close-editor');
      const formActions = node('div', '', 'assignment-actions');
      formActions.append(confirm, cancel);
      form.append(formTitle, staff, noteLabel, note, formActions);

      const history = node('details', '', 'assignment-history');
      history.append(node('summary', '交接记录'));
      history.open = state.historyOpen || false;
      history.addEventListener('toggle', () => { state.historyOpen = history.open; });
      const events = node('ol');
      const more = button('查看更早的记录', () => loadOlder(state), 'older');
      history.append(events, more);
      host.replaceChildren(node('h3', '客服负责人', 'c-title'), detail, notice, tools, form, history);

      current = {state, host, detail, notice, tools, form, formTitle, staff, search, searchButton, selection,
        staffStatus, note, noteLabel, confirm, cancel, history, events, more};
      render(state);
      return read(state);
    }

    function visible(state) {
      return current?.state === state && isActive(state.ticket);
    }

    function path(state) {
      return '/api/tickets/' + encodeURIComponent(state.ticket) + '/assignment';
    }

    function valid(data) {
      return data && Number.isInteger(data.revision) && data.owner && data.target &&
        Array.isArray(data.available) && Array.isArray(data.events);
    }

    async function read(state, notice = '') {
      if (!visible(state)) return;
      const epoch = ++state.epoch;
      state.loading = true;
      state.readFailed = false;
      state.notice = notice || '正在核对工单负责人…';
      render(state);
      try {
        const result = await request(path(state));
        if (state.epoch !== epoch || !visible(state)) return;
        if (!valid(result.assignment)) throw new Error('无法核对负责人信息。');
        if (state.data && state.data.revision !== result.assignment.revision) {
          state.target = '';
          if (state.editor === 'offer') state.staffNotice = '负责人已更新，请重新确认接手客服。';
        }
        state.data = result.assignment;
        state.notice = notice;
      } catch (error) {
        if (state.epoch !== epoch || !visible(state)) return;
        state.notice = error.message || '读取负责人失败。';
        state.readFailed = true;
      } finally {
        if (state.epoch === epoch) {
          state.loading = false;
          render(state);
        }
      }
    }

    async function loadOlder(state) {
      const data = state.data;
      if (!visible(state) || state.older || !data?.has_older || !data.events.length || state.loading) return;
      const last = data.events.at(-1).revision;
      state.older = true;
      render(state);
      try {
        const result = await request(path(state) + '?before=' + last);
        if (!visible(state) || state.data !== data) return;
        if (!valid(result.assignment)) throw new Error('读取交接记录失败。');
        if (data.revision !== result.assignment.revision) {
          await read(state, '工单负责人在读取期间更新，已显示最新记录。');
          return;
        }
        data.events.push(...result.assignment.events);
        data.has_older = result.assignment.has_older;
        state.notice = '';
      } catch (error) {
        if (visible(state)) state.notice = error.message || '读取更早记录失败。';
      } finally {
        state.older = false;
        render(state);
      }
    }

    function chooseAction(state, action) {
      if (!visible(state) || state.loading || state.saving || state.pending ||
          !state.data?.available.includes(action)) return;
      if (['offer', 'release', 'decline'].includes(action)) {
        if (state.noteAction && state.noteAction !== action && state.note.trim()) {
          state.notice = '当前编辑保留着内部备注。请先确认该操作，或清空备注后再切换。';
          state.editor = state.noteAction;
          render(state);
          return;
        }
        state.editor = action;
        state.noteAction = action;
        state.notice = '';
        render(state);
        if (action === 'offer') {
          current.search.focus();
          if (!state.staff.length) loadStaff(state);
        } else current.note.focus();
        return;
      }
      save(state, {action});
    }

    async function loadStaff(state) {
      if (!visible(state) || state.editor !== 'offer' || state.saving || state.pending) return;
      const term = state.staffTerm.trim();
      if ([...term].length > 50) {
        state.staffNotice = '客服姓名搜索词最多 50 字。';
        render(state);
        return;
      }
      const epoch = ++state.staffEpoch;
      state.staffLoading = true;
      state.staffNotice = '正在查找可接手的客服…';
      render(state);
      try {
        const result = await request('/api/tickets/assignment-staff?' + new URLSearchParams({q: term}));
        if (!visible(state) || epoch !== state.staffEpoch) return;
        if (!Array.isArray(result.items)) throw new Error('无法读取可接手客服。');
        state.staff = result.items;
        if (!state.staff.some(person => person.id === state.target)) state.target = '';
        state.staffNotice = state.staff.length
          ? result.has_more ? '显示前 25 位客服。可以继续按姓名缩小范围。' : ''
          : '未找到可接手的客服。';
      } catch (error) {
        if (visible(state) && epoch === state.staffEpoch) state.staffNotice = error.message || '读取客服名单失败。';
      } finally {
        if (epoch === state.staffEpoch) {
          state.staffLoading = false;
          render(state);
        }
      }
    }

    function confirmEditor(state) {
      if (!visible(state) || !state.editor || !state.data?.available.includes(state.editor)) return;
      const note = state.note.trim();
      const offering = state.editor === 'offer';
      if (offering && (!state.target || !note)) {
        state.notice = '请指定接手客服，并写明交接事项。';
        render(state);
        (state.target ? current.note : current.selection).focus();
        return;
      }
      if ([...note].length > 500) {
        state.notice = '内部备注最多 500 字。';
        render(state);
        current.note.focus();
        return;
      }
      save(state, {action: state.editor, note, ...(offering ? {target_id: state.target} : {})});
    }

    async function save(state, action) {
      if (!visible(state) || !state.data || state.loading || state.saving) return;
      const payload = state.pending || {request_id: requestID(), revision: state.data.revision, ...action};
      state.pending = payload;
      state.saving = true;
      state.notice = '正在保存…';
      render(state);
      let refreshNotice = '';
      let changed = false;
      try {
        const committed = await request(path(state), {method: 'PUT', data: payload});
        if (!Number.isInteger(committed.applied_revision)) throw new Error('暂未确认交接结果。');
        const edited = state.editor === payload.action;
        state.pending = null;
        if (edited) {
          state.note = state.editor = state.target = state.noteAction = '';
          if (visible(state)) current.note.value = '';
        }
        refreshNotice = committed.replayed ? '已核对，原操作已经保存。' : success[payload.action];
        changed = true;
      } catch (error) {
        if (writingConflicts.has(error.code)) {
          state.pending = null;
          state.target = '';
          refreshNotice = error.code === 'TICKET_ASSIGNMENT_REQUEST_USED' ? '原操作已变化，请核对最新交接记录。' :
            '负责人已变化，内部备注已保留。请核对最新状态。';
        } else if (error.status === 422) {
          state.pending = null;
          state.target = '';
          state.notice = error.message;
        } else {
          state.notice = '暂未确认操作是否保存。可以用原请求核对。';
        }
      } finally {
        state.saving = false;
        if (refreshNotice && visible(state)) await read(state, refreshNotice);
        if (changed) onChanged(state.ticket);
        render(state);
      }
    }

    function listEvents(state) {
      return (state.data?.events || []).map(event => {
        const row = node('li');
        const title = (event.actor?.name || '客服') + ' · ' + (labels[event.action] || '更新负责人') +
          (event.action === 'offer' ? ' · ' + event.target.name : '');
        row.append(node('strong', title), node('span', formatTime(event.changed_at), 'support-note'));
        if (event.note) row.append(node('p', event.note, 'assignment-event-note'));
        return row;
      });
    }

    function render(state) {
      if (!visible(state)) return;
      const {data} = state;
      const ui = current;
      const hasAssignee = Boolean(data?.owner.id);
      const actions = data?.available || [];
      const blocked = state.loading || state.readFailed || state.saving || Boolean(state.pending);
      ui.detail.textContent = hasAssignee
        ? '当前负责人：' + data.owner.name + (data.target.id ? ' · ' + data.target.name + ' 待接受' : '')
          + (actions.includes('claim') ? ' · 可重新认领' : '')
        : state.loading ? '正在读取负责人…' : data ? '尚未认领' : '';
      ui.notice.textContent = state.notice;
      const tools = [];
      if (state.pending && !state.saving) tools.push(button('核对交接结果', () => save(state), 'retry'));
      else if (state.readFailed) tools.push(button('重新读取', () => read(state), 'reload'));
      else if (!blocked) {
        for (const action of actions) {
          if (action !== 'reply') tools.push(button(labels[action], () => chooseAction(state, action), action));
        }
      }
      ui.tools.replaceChildren(...tools);
      ui.form.hidden = !state.editor;
      ui.formTitle.textContent = state.editor ? labels[state.editor] : '';
      const editorAllowed = actions.includes(state.editor);
      ui.staff.hidden = state.editor !== 'offer';
      ui.noteLabel.textContent = state.editor === 'offer' ? '要交代的情况（仅客服可见）' : '内部备注（可选）';
      ui.note.readOnly = blocked || !editorAllowed;
      ui.confirm.disabled = blocked || !editorAllowed || state.staffLoading;
      ui.confirm.textContent = state.editor ? '确认' + labels[state.editor] : '确定';
      ui.cancel.disabled = Boolean(state.pending);
      ui.staffStatus.textContent = state.staffNotice;
      ui.search.disabled = ui.searchButton.disabled = blocked || !editorAllowed;
      const placeholder = node('option', '选择接手客服');
      placeholder.value = '';
      const options = state.staff.map(person => {
        const option = node('option', person.name + ' · ' + person.id);
        option.value = person.id;
        return option;
      });
      ui.selection.replaceChildren(placeholder, ...options);
      ui.selection.value = state.target;
      ui.selection.disabled = blocked || !editorAllowed || state.staffLoading;
      ui.history.hidden = !data?.events.length;
      ui.events.replaceChildren(...listEvents(state));
      ui.more.hidden = !data?.has_older;
      ui.more.disabled = Boolean(state.older) || state.loading;
      onPermission(state.ticket, !blocked && actions.includes('reply') ? data.revision : null);
    }

    return {
      mount,
      leave() {
        current = null;
      },
      refresh(ticketID) {
        const state = current?.state;
        if (state?.ticket === ticketID && !state.saving) return read(state);
      },
    };
  }

  root.assignmentLabel = assignmentLabel;
  root.createTicketAssignment = createTicketAssignment;
  if (typeof module !== 'undefined' && module.exports) module.exports = {assignmentLabel, createTicketAssignment};
})(globalThis);
