(function (root) {
  'use strict';

  const stateText = {
    awaiting_confirmation: '待确认', confirmed: '已确认解决',
    reopened: '工单已重新打开', closed: '工单已关闭', superseded: '已有后续方案',
  };
  const dateTime = new Intl.DateTimeFormat('zh-CN', {dateStyle: 'medium', timeStyle: 'short'});

  function createTicketResolution({document, request, isCurrent, refresh, makeRequestID, canRespond,
    existingNote, onReopened}) {
    const drafts = new Map();
    const attempts = new Map();
    let current;

    function node(tag, content = '', className = '') {
      const element = document.createElement(tag);
      element.textContent = content;
      element.className = className;
      return element;
    }

    function button(label, click, primary = false) {
      const element = node('button', label, primary ? 'ticket-control ticket-primary' : 'ticket-control');
      element.type = 'button';
      if (click) element.addEventListener('click', click);
      return element;
    }

    function active(view) {
      return current === view && isCurrent(view.ticketID) && canRespond(view.ticketID);
    }

    function markSaved(ticketID, attempt) {
      if (attempt.phase === 'saved') return;
      const {resolution_id: resolutionID, decision, note} = attempt.payload;
      attempt.phase = 'saved';
      attempt.message = stateText[decision === 'confirm' ? 'confirmed' : 'reopened'];
      if (drafts.get(ticketID)?.resolutionID === resolutionID) drafts.delete(ticketID);
      if (decision === 'reopen') onReopened?.(ticketID, note);
    }

    function reconcile(ticket) {
      let changed = false;
      if (!Array.isArray(ticket.replies)) return changed;
      for (const reply of ticket.replies) {
        if (reply?.kind !== 'resolution_decision' || reply.source !== 'customer') continue;
        const attempt = attempts.get(JSON.stringify([ticket.id, reply.resolution_id]));
        const payload = attempt?.payload;
        if (payload && attempt.phase !== 'saved' && payload.request_id === reply.request_id &&
            payload.decision === reply.decision && payload.note === reply.note) {
          markSaved(ticket.id, attempt);
          changed = true;
        }
      }
      return changed;
    }

    function sync(view) {
      const draft = drafts.get(view.ticketID);
      const attempt = attempts.get(view.key);
      const phase = attempt?.phase;
      const actionable = view.awaiting && !phase;
      const editing = actionable && draft?.resolutionID === view.resolutionID;
      const value = draft?.value || '';
      const retained = !editing && value.trim();
      view.actions.hidden = !actionable;
      view.problem.setAttribute('aria-expanded', String(editing));
      view.form.hidden = !editing && (actionable || !retained);
      view.note.readOnly = !editing;
      view.note.value = value;
      view.noteLabel.textContent = editing ? '仍存在的问题（最多 1000 字）' : '未提交的问题说明';
      view.submit.hidden = !editing;
      view.retry.hidden = !view.awaiting || phase !== 'uncertain';
      view.reload.hidden = !view.awaiting || !['uncertain', 'conflict', 'saved'].includes(phase);
      view.status.textContent = view.awaiting && phase ? attempt.message :
        (actionable && retained ? '已保留先前填写的问题说明。请核对当前方案后提交。' :
          stateText[view.state] || '');
    }

    async function reload(view) {
      if (!active(view) || view.reload.disabled) return;
      view.reload.disabled = true;
      try {
        await refresh(view.ticketID);
      } catch {
        if (active(view)) view.status.textContent = '方案状态刷新失败，请重试。';
      } finally {
        view.reload.disabled = false;
      }
    }

    async function submit(view, decision, note = '') {
      if (!active(view) || !view.awaiting) return;
      let attempt = attempts.get(view.key);
      if (attempt && (attempt.phase !== 'uncertain' || decision)) return;
      if (!attempt) {
        if (!decision) return;
        attempt = {payload: {request_id: makeRequestID(), resolution_id: view.resolutionID, decision, note}};
        attempts.set(view.key, attempt);
      }
      const focusResult = view.section.contains?.(document.activeElement);
      attempt.phase = 'sending';
      attempt.message = '正在提交…';
      sync(view);
      if (focusResult) view.status.focus();

      try {
        const {ticket} = await request(`/api/tickets/${encodeURIComponent(view.ticketID)}/resolution/response`, attempt.payload);
        if (ticket?.id !== view.ticketID) throw new Error('Unconfirmed ticket response');
        markSaved(view.ticketID, attempt);
      } catch (error) {
        if (attempt.phase === 'saved') return;
        if (error?.status === 409) {
          attempt.phase = 'conflict';
          attempt.message = '方案状态已变化。请核对最新详情。';
        } else if (error?.status >= 400 && error.status < 500 && ![408, 425, 429].includes(error.status)) {
          attempts.delete(view.key);
        } else {
          attempt.phase = 'uncertain';
          attempt.message = '提交结果未确认。可刷新方案状态，或重试本次提交。';
        }

        if (current?.key === view.key && active(current) && current.awaiting && !attempts.has(view.key)) {
          sync(current);
          current.status.textContent = error.message || '提交失败，请重试。';
        }
      }

      if (current?.key !== view.key || !active(current)) return;
      const displayed = current;
      if (attempts.has(view.key)) sync(displayed);
      if (attempt.phase === 'saved' || attempt.phase === 'conflict') await reload(displayed);
    }

    function appendOutcome(container, resolution) {
      if (typeof resolution.decision_note !== 'string' || !resolution.decision_note.trim()) return;
      container.append(node('h5', '客户反馈'), node('p', resolution.decision_note, 'ticket-resolution-summary'));
    }

    function renderHistory(container, history) {
      if (!Array.isArray(history) || !history.length) return;
      const previous = node('details', '', 'ticket-resolution-history');
      previous.append(node('summary', '查看此前的处理方案'));
      const list = node('ol', '', 'ticket-resolution-history-list');
      for (const resolution of history) {
        if (!resolution?.id || typeof resolution.summary !== 'string') continue;
        const item = node('li', '', 'ticket-resolution-history-item');
        const heading = [stateText[resolution.state], resolution.replier].filter(Boolean).join(' · ');
        if (heading) item.append(node('p', heading, 'ticket-reply-meta'));
        const date = new Date(resolution.at * 1000);
        if (resolution.at && Number.isFinite(date.getTime())) {
          const time = node('time', dateTime.format(date));
          time.dateTime = date.toISOString();
          item.append(time);
        }
        item.append(node('p', resolution.summary, 'ticket-resolution-summary'));
        if (resolution.verification) {
          item.append(node('h5', '验证方法'), node('p', resolution.verification, 'ticket-resolution-verification'));
        }
        appendOutcome(item, resolution);
        list.append(item);
      }
      if (!list.children.length) return;
      previous.append(list);
      container.append(previous);
    }

    function render(ticket) {
      const {id: ticketID, status, resolution} = ticket;
      const {id: resolutionID, state, summary, verification, at, replier} = resolution || {};
      const previous = current;
      if (!isCurrent(ticketID)) return null;
      if (!resolutionID) {
        current = undefined;
        return null;
      }
      const key = JSON.stringify([ticketID, resolutionID]);
      const allowed = canRespond(ticketID);
      const reconciled = allowed && reconcile(ticket);
      const snapshot = JSON.stringify([key, status, resolution, ticket.resolution_history, allowed]);
      const focused = previous?.ticketID === ticketID && previous.section.contains?.(document.activeElement)
        ? document.activeElement : null;
      if (previous?.snapshot === snapshot) {
        if (reconciled) sync(previous);
        restoreFocus(previous, focused);
        return previous.section;
      }

      const view = current = {key, snapshot, ticketID, resolutionID, state,
        awaiting: allowed && (status === 'in_progress' || status === 'resolved') && state === 'awaiting_confirmation'};
      const section = view.section = node('section', '', 'ticket-resolution');
      const heading = node('h4', '解决方案');
      heading.tabIndex = -1;
      section.setAttribute('aria-label', heading.textContent);
      section.append(heading, node('p', summary, 'ticket-resolution-summary'));
      if (verification) section.append(node('h5', '验证方法'), node('p', verification, 'ticket-resolution-verification'));
      const meta = node('p', replier || '', 'ticket-reply-meta');
      const date = new Date(at * 1000);
      if (at && Number.isFinite(date.getTime())) {
        const time = node('time', dateTime.format(date));
        time.dateTime = date.toISOString();
        meta.append(time);
      }
      if (replier || meta.children.length) section.append(meta);
      appendOutcome(section, resolution);
      renderHistory(section, ticket.resolution_history);

      view.status = node('p', '', 'ticket-note');
      view.status.setAttribute('role', 'status');
      view.status.tabIndex = -1;
      section.append(view.status);
      if (allowed) {
        view.actions = node('div', '', 'ticket-resolution-actions');
        view.problem = button('问题仍在', () => {
          if (!active(view) || !view.awaiting || attempts.has(key)) return;
          const value = drafts.get(ticketID)?.value ?? existingNote?.(ticketID) ?? '';
          drafts.set(ticketID, {resolutionID, value});
          sync(view);
          view.note.focus();
        });
        view.problem.setAttribute('aria-controls', 'ticketResolutionForm');
        view.actions.append(button('确认已解决', () => submit(view, 'confirm'), true), view.problem);
        view.form = node('form', '', 'ticket-resolution-form');
        view.form.id = 'ticketResolutionForm';
        view.form.noValidate = true;
        view.noteLabel = node('label');
        view.noteLabel.htmlFor = 'ticketResolutionNote';
        view.note = node('textarea', '', 'ticket-resolution-note');
        view.note.id = 'ticketResolutionNote';
        view.note.rows = 3;
        view.note.required = true;
        view.status.id = 'ticketResolutionStatus';
        view.note.setAttribute('aria-describedby', view.status.id);
        view.note.addEventListener('input', () => {
          if (!active(view) || view.note.readOnly) return;
          drafts.set(ticketID, {resolutionID, value: view.note.value});
          view.note.setAttribute('aria-invalid', 'false');
        });
        view.submit = button('重新打开工单', null, true);
        view.submit.type = 'submit';
        view.form.append(view.noteLabel, view.note, view.submit);
        view.form.addEventListener('submit', event => {
          event.preventDefault();
          if (!active(view) || view.note.readOnly) return;
          const value = view.note.value;
          const note = value.trim();
          drafts.set(ticketID, {resolutionID, value});
          if (!note || [...note].length > 1000) {
            view.status.textContent = '请输入 1 至 1000 字的问题说明。';
            view.note.setAttribute('aria-invalid', 'true');
            view.note.focus();
            return;
          }
          return submit(view, 'reopen', note);
        });
        view.retry = button('重试提交', () => submit(view), true);
        view.reload = button('刷新方案状态', () => reload(view));
        const recovery = node('div', '', 'ticket-resolution-actions');
        recovery.append(view.retry, view.reload);
        section.append(view.actions, view.form, recovery);
        sync(view);
      } else {
        view.status.textContent = stateText[state] || '';
      }
      if (focused) restoreFocus(view, heading);
      return section;
    }

    function restoreFocus(view, target) {
      if (!target) return;
      Promise.resolve().then(() => {
        if (current === view && isCurrent(view.ticketID) && view.section.isConnected &&
            document.activeElement === document.body) target.focus();
      });
    }

    function disable() {
      if (!current?.awaiting) return;
      current.awaiting = false;
      sync(current);
      current.status.textContent = '登录状态已变更，当前说明可复制。';
    }

    return {
      render, disable,
      clear() { current = undefined; },
      draftEntries() {
        return Array.from(drafts, ([id, draft]) => [id, draft.value]).filter(([, value]) => value.trim());
      },
    };
  }

  if (typeof module !== 'undefined' && module.exports) module.exports = {createTicketResolution};
  else root.createTicketResolution = createTicketResolution;
})(globalThis);
