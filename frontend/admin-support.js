function createSupportReview({request, selectView, openTicket, formatTime}) {
  const base = '/api/knowledge/support';
  const limit = 20;
  const node = id => document.getElementById(id);
  const element = (tag, text, className) => {
    const item = document.createElement(tag);
    if (text !== undefined) item.textContent = text;
    if (className) item.className = className;
    return item;
  };
  const reasons = {wrong_answer: '答错了', steps_did_not_work: '步骤没用', off_topic: '没回答我的问题', other: '其他'};
  const draftStates = {draft: '待审核', publishing: '发布处理中', published: '已发布', withdrawn: '已下架'};
  let feedbackOffset = 0;
  let draftOffset = 0;
  let feedbackRequest = 0;
  let draftRequest = 0;
  let currentDraft = null;
  let draftBusy = false;
  let verifyRequest = 0;
  let editionCatalog = null;
  let catalogLoading = false;

  function selectOptions(id, selected = []) {
    const select = node(id);
    const options = editionCatalog.map(({id, label}) => {
      const option = element('option', label);
      option.value = id;
      option.selected = selected.includes(id);
      return option;
    });
    select.replaceChildren(...options);
  }

  function selectedEditions() {
    return Array.from(node('draftEditions').children).filter(option => option.selected)
      .map(option => option.value).sort();
  }

  function refreshDraftEditions(row) {
    if (!editionCatalog) return;
    selectOptions('draftEditions', row?.edition_ids || []);
    const preferred = row?.edition_ids?.[0] || '';
    const verification = node('verifyEdition');
    verification.value = editionCatalog.some(edition => edition.id === preferred) ? preferred : editionCatalog[0]?.id || '';
  }

  async function loadEditionCatalog() {
    if (editionCatalog || catalogLoading) return;
    catalogLoading = true;
    try {
      const {products, editions} = await request('/api/admin/product-catalog');
      const names = new Map(products.map(product => [product.id, product.name]));
      editionCatalog = editions.map(edition => ({id: edition.id, label: names.get(edition.product_id) + ' · ' + edition.name}));
      selectOptions('verifyEdition');
      refreshDraftEditions(currentDraft);
      node('draftScopeStatus').textContent = editionCatalog.length
        ? '未选择版本时，发布内容仅供管理员查看。' : '暂无产品版本，发布内容仅供管理员查看。';
    } catch {
      node('draftScopeStatus').textContent = '产品目录读取失败，请重新打开知识草稿。';
    } finally {
      catalogLoading = false;
      draftControls();
    }
  }

  function pagination(prefix, offset, total, loading = false) {
    node(prefix + 'Previous').disabled = loading || offset === 0;
    node(prefix + 'Next').disabled = loading || offset + limit >= total;
    node(prefix + 'Pages').textContent = total
      ? (offset + 1) + '–' + Math.min(offset + limit, total) + ' / ' + total
      : '';
  }

  function renderMetrics(metrics) {
    const percent = value => typeof value === 'number' ? new Intl.NumberFormat('zh-CN', {style: 'percent', maximumFractionDigits: 1}).format(value) : '—';
    const count = value => value ?? 0;
    const avg = metrics.average_first_reply_seconds;
    const cards = [
      ['回答评价覆盖率', percent(metrics.feedback_rate), count(metrics.rated_answers) + ' / ' + count(metrics.eligible_answers) + ' 条回答'],
      ['已评价回答满意率', percent(metrics.satisfaction_rate), count(metrics.helpful_answers) + ' 满意 / ' + count(metrics.rated_answers) + ' 条评价'],
      ['不满意回答', count(metrics.unhelpful_answers)],
      ['人工请求', count(metrics.handoffs)],
      ['平均人工首响', typeof avg === 'number' ? Math.round(avg) + ' 秒' : '—', count(metrics.handoffs_with_first_reply) + ' 次已有回复'],
    ];
    node('feedbackMetrics').replaceChildren(...cards.map(([label, value, description]) => {
      const body = element('div', undefined, 'support-metric');
      const metric = element('dd', value);
      if (description) metric.append(element('br'), element('small', description));
      body.append(element('dt', label), metric);
      return body;
    }));
  }

  function feedbackCard(row) {
    const card = element('details', undefined, 'card');
    const evaluation = row.action === 'helpful' ? '满意' : '不满意';
    const reason = reasons[row.reason];
    const title = (row.question || '原问题未记录').replace(/\s+/g, ' ').slice(0, 160);
    card.append(element('summary', [evaluation, reason, title].filter(Boolean).join(' · ')));
    for (const [label, value] of [
      ['客户问题', row.question],
      ['AI 回答', row.reply],
      ['客户补充', row.comment],
      ['引用资料', Array.isArray(row.sources) ? row.sources.map(source => source.title || source.id).filter(Boolean).join('、') : ''],
    ]) {
      if (!value) continue;
      card.append(element('p', label, 'c-title'), element('p', value, 'c-body'));
    }
    if (row.updated_at) card.append(element('p', formatTime(row.updated_at), 'support-note'));
    if (row.ticket_id) {
      const button = element('button', '查看工单 ' + row.ticket_id, 'btn btn-ghost');
      button.type = 'button';
      button.addEventListener('click', () => openTicket(row.ticket_id));
      card.append(button);
    }
    return card;
  }

  async function loadFeedback() {
    const sequence = ++feedbackRequest;
    const params = new URLSearchParams({offset: feedbackOffset, limit});
    const action = node('feedbackAction').value;
    if (action) params.set('action', action);
    const status = node('feedbackStatus');
    status.textContent = '正在读取评价…';
    pagination('feedback', feedbackOffset, 0, true);
    try {
      const {items, total, metrics} = await request(base + '/feedback?' + params);
      if (sequence !== feedbackRequest) return;
      if (feedbackOffset && feedbackOffset >= total) {
        feedbackOffset = Math.max(0, Math.ceil(total / limit) - 1) * limit;
        return loadFeedback();
      }
      renderMetrics(metrics);
      node('feedbackRows').replaceChildren(...items.map(feedbackCard));
      status.textContent = items.length ? '' : '当前筛选暂无评价';
      pagination('feedback', feedbackOffset, total);
    } catch (error) {
      if (sequence === feedbackRequest) status.textContent = error.message;
    }
  }

  function draftInput() {
    return {
      title: node('draftTitle').value.trim(),
      content: node('draftContent').value.trim(),
      source: node('draftSource').value.trim(),
    };
  }

  function changed() {
    return currentDraft && (
      Object.entries(draftInput()).some(([key, value]) => value !== (currentDraft[key] || '').trim()) ||
      (editionCatalog && JSON.stringify(selectedEditions()) !== JSON.stringify([...(currentDraft.edition_ids || [])].sort()))
    );
  }

  function complete() {
    return Object.values(draftInput()).every(Boolean);
  }

  function draftControls() {
    const state = currentDraft?.status;
    const editable = state === 'draft';
    const publishing = state === 'publishing';
    const live = !!currentDraft?.knowledge_id && state !== 'withdrawn';
    node('draftFields').disabled = draftBusy || !editable;
    node('draftEditions').disabled = !editionCatalog;
    node('saveDraft').disabled = draftBusy || !complete() || !changed();
    node('draftPublishArea').hidden = !editable && !publishing;
    node('publishReviewed').disabled = draftBusy || changed();
    node('publishDraft').textContent = publishing ? '继续发布' : live ? '发布修订并替换旧版' : '发布到知识库';
    node('publishDraft').disabled = draftBusy || (!editable && !publishing) || (editable && !editionCatalog) || !complete() || changed() || !node('publishReviewed').checked;
    node('reviseDraft').hidden = state !== 'published' && state !== 'withdrawn';
    node('reviseDraft').disabled = draftBusy;
    node('draftLiveNotice').hidden = !live || (!editable && !publishing);
    node('withdrawDraft').hidden = !live;
    node('withdrawDraft').disabled = draftBusy;
    node('verifyDraftForm').hidden = publishing || !currentDraft;
    node('verifyDraft').disabled = draftBusy || changed() || !complete() || !editionCatalog?.length;
  }

  function newerDraft(row, current) {
    return row.revision > current.revision ||
      (row.revision === current.revision && row.status === 'publishing' && current.status === 'draft');
  }

  function clearVerification() {
    ++verifyRequest;
    node('verifyStatus').textContent = '';
    node('verifyAnswer').hidden = true;
    node('verifyReply').textContent = '';
    node('verifyItems').replaceChildren();
  }

  function renderDraft(row, status = '') {
    const newSelection = row.id !== currentDraft?.id;
    currentDraft = row;
    clearVerification();
    node('draftEditor').hidden = false;
    node('draftState').textContent = (draftStates[row.status] || row.status) + ' · 第 ' + row.revision + ' 版 · 工单 ' + row.ticket_id;
    node('draftKnowledge').hidden = row.status !== 'published';
    node('draftTitle').value = row.title || '';
    node('draftContent').value = row.content || '';
    node('draftSource').value = row.source || '';
    refreshDraftEditions(row);
    node('publishReviewed').checked = false;
    node('draftStatus').textContent = status;
    if (newSelection) node('verifyQuery').value = '';
    draftControls();
  }

  function canOpen() {
    return !draftBusy && (!changed() || window.confirm('当前草稿有未保存的修改。重新打开会丢弃这些修改，是否继续？'));
  }

  async function loadDrafts() {
    void loadEditionCatalog();
    const sequence = ++draftRequest;
    const status = node('draftListStatus');
    status.textContent = '正在读取草稿…';
    pagination('draft', draftOffset, 0, true);
    try {
      const {items, total} = await request(base + '/drafts?' + new URLSearchParams({offset: draftOffset, limit}));
      if (sequence !== draftRequest) return;
      if (draftOffset && draftOffset >= total) {
        draftOffset = Math.max(0, Math.ceil(total / limit) - 1) * limit;
        return loadDrafts();
      }
      const latest = items.find(row => row.id === currentDraft?.id);
      if (latest && newerDraft(latest, currentDraft) && !draftBusy && !changed()) renderDraft(latest);
      const list = items.map(row => {
        const button = element('button', (row.title || '未命名草稿') + ' · ' + (draftStates[row.status] || row.status), 'btn btn-ghost draft-item');
        button.type = 'button';
        button.setAttribute('aria-current', row.id === currentDraft?.id ? 'true' : 'false');
        button.addEventListener('click', () => {
          if ((row.id === currentDraft?.id && newerDraft(currentDraft, row)) || !canOpen()) return;
          renderDraft(row);
          for (const item of list) item.setAttribute('aria-current', item === button ? 'true' : 'false');
        });
        return button;
      });
      node('draftRows').replaceChildren(...list);
      status.textContent = items.length ? '' : '暂无知识草稿。可从已解决的工单创建。';
      pagination('draft', draftOffset, total);
    } catch (error) {
      if (sequence === draftRequest) status.textContent = error.message;
    }
  }

  async function openFromTicket(ticketID, button, status) {
    if (currentDraft?.ticket_id === ticketID && changed()) {
      selectView('drafts');
      return;
    }
    if (button.disabled || !canOpen()) return;
    button.disabled = true;
    draftBusy = true;
    draftControls();
    try {
      const {draft} = await request(base + '/drafts', {method: 'POST', data: {ticket_id: ticketID}});
      selectView('drafts');
      draftOffset = 0;
      renderDraft(draft);
      await loadDrafts();
    } catch (error) {
      status.textContent = error.message;
    } finally {
      button.disabled = false;
      draftBusy = false;
      draftControls();
    }
  }

  function matchesDraftSave(draft, submitted) {
    return draft.id === currentDraft.id && draft.status === 'draft' &&
      ['title', 'content', 'source'].every(key => draft[key] === submitted[key]) &&
      JSON.stringify([...(draft.edition_ids || [])].sort()) ===
        JSON.stringify([...(submitted.edition_ids || currentDraft.edition_ids || [])].sort());
  }

  async function writeDraft(operation, data, successMessage) {
    if (draftBusy || !currentDraft) return;
    draftBusy = true;
    draftControls();
    const status = node('draftStatus');
    const path = base + '/drafts/' + encodeURIComponent(currentDraft.id);
    status.textContent = operation === '/publish' ? '正在发布到知识库…' : '正在保存…';
    try {
      const {draft} = await request(path + operation, {
        method: operation ? 'POST' : 'PUT', data: {...data, revision: currentDraft.revision},
        timeout: operation === '/publish' ? 60000 : 20000,
      });
      renderDraft(draft, successMessage);
    } catch (error) {
      status.textContent = error.status === 409
        ? error.message + '。如有未保存的内容，请先复制，再重新选择草稿。'
        : error.message;
      const saveNeedsCheck = !operation && (!error.status || error.status === 408 || error.status === 409 || error.status >= 500);
      if (saveNeedsCheck || (operation && error.status !== 401 && error.status !== 403)) {
        try {
          const {draft} = await request(path);
          if (newerDraft(draft, currentDraft)) {
            if (operation) {
              renderDraft(draft, draft.status === 'publishing' ? '发布已开始，可继续发布。' : '');
            } else if (matchesDraftSave(draft, data)) {
              renderDraft(draft, successMessage);
            } else {
              status.textContent = '草稿版本已变化。当前修改仍保留，请先复制，再重新选择草稿。';
            }
          }
        } catch {
          // 保留原错误提示，管理员可以稍后刷新。
        }
      }
    } finally {
      draftBusy = false;
      draftControls();
      await loadDrafts();
    }
  }

  async function verifyDraft(event) {
    event.preventDefault();
    const query = node('verifyQuery').value.trim();
    if (!query || node('verifyDraft').disabled || node('verifyDraftForm').hidden) return;
    clearVerification();
    const sequence = verifyRequest;
    const draftID = currentDraft.id;
    const status = node('verifyStatus');
    status.textContent = '正在检索…';
    try {
      const result = await request(base + '/drafts/' + encodeURIComponent(draftID) + '/verify', {
        method: 'POST', data: {query, revision: currentDraft.revision, edition_id: node('verifyEdition').value},
      });
      if (sequence !== verifyRequest) return;
      const context = result.preview ? '预览检索' : '当前知识库';
      status.textContent = result.outside_edition ? '该版本客户会收到范围提示。' :
        result.handoff_requested ? '客户会看到转人工提示。' :
        context + (result.matched ? '已命中这条知识' : '未命中这条知识') + (result.suggest_ticket ? '，建议转人工' : '');
      if (result.reply) {
        node('verifyReply').textContent = result.reply;
        node('verifyAnswer').hidden = false;
      } else {
        node('verifyItems').replaceChildren(...result.items.map(item => element('li', item.title || item.id)));
      }
    } catch (error) {
      if (sequence === verifyRequest) status.textContent = error.message;
    }
  }

  node('feedbackAction').addEventListener('change', () => { feedbackOffset = 0; return loadFeedback(); });
  node('feedbackPrevious').addEventListener('click', () => { feedbackOffset -= limit; return loadFeedback(); });
  node('feedbackNext').addEventListener('click', () => { feedbackOffset += limit; return loadFeedback(); });
  node('draftPrevious').addEventListener('click', () => { draftOffset -= limit; return loadDrafts(); });
  node('draftNext').addEventListener('click', () => { draftOffset += limit; return loadDrafts(); });
  node('draftOrigin').addEventListener('click', () => openTicket(currentDraft.ticket_id));
  node('draftForm').addEventListener('input', () => {
    clearVerification();
    node('publishReviewed').checked = false;
    draftControls();
  });
  node('draftForm').addEventListener('submit', event => {
    event.preventDefault();
    if (!node('saveDraft').disabled) {
      const data = draftInput();
      if (editionCatalog) data.edition_ids = selectedEditions();
      return writeDraft('', data, '草稿已保存');
    }
  });
  node('publishReviewed').addEventListener('change', draftControls);
  node('publishDraft').addEventListener('click', () => {
    if (!node('publishDraft').disabled) return writeDraft('/publish', {}, '知识已发布，可用类似问题验证检索');
  });
  node('reviseDraft').addEventListener('click', () => {
    if (!node('reviseDraft').hidden) return writeDraft('/revise', {}, '修订草稿已打开，保存后可预览客户检索');
  });
  node('withdrawDraft').addEventListener('click', () => {
    if (!node('withdrawDraft').hidden && window.confirm('下架后，后续问答将停止检索这条知识。是否下架？')) {
      return writeDraft('/withdraw', {}, '知识已下架');
    }
  });
  node('verifyEdition').addEventListener('change', clearVerification);
  node('verifyQuery').addEventListener('input', clearVerification);
  node('verifyDraftForm').addEventListener('submit', verifyDraft);

  return {loadFeedback, loadDrafts, openFromTicket};
}
