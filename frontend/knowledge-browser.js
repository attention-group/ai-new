'use strict';
class KnowledgeBrowser {
  constructor({request, onList, onDetail, onStatus}) {
    Object.assign(this, {request, onList, onDetail, onStatus});
    this.offset = 0; this.total = 0; this.limit = 20;
    this.filters = {}; this.listVersion = 0; this.detailVersion = 0; this.busy = false;
  }
  async search(title, kind, extraFilters = {}) {
    this.filters = {title: title.trim(), kind, ...extraFilters};
    this.offset = 0;
    await this.load();
  }
  async move(direction) {
    const offset = this.offset + direction * this.limit;
    if (this.busy || offset < 0 || offset >= this.total) return;
    this.offset = offset;
    await this.load();
  }
  async load() {
    const version = ++this.listVersion;
    this.closeDetail(); this.busy = true; this.total = 0;
    this.onList({items: [], total: 0}); this.onStatus('正在加载资料…');
    const params = new URLSearchParams({offset: this.offset, limit: this.limit});
    for (const [key, value] of Object.entries(this.filters)) if (value) params.set(key, value);
    try {
      const data = await this.request(`/api/knowledge/items?${params}`);
      if (version !== this.listVersion) return;
      this.total = data.total;
      this.busy = false; this.onList(data);
      this.onStatus(data.items.length ? `共 ${data.total} 条 · 当前 ${this.offset + 1}–${this.offset + data.items.length} 条` :
        (data.total ? '当前页已无资料，请重新筛选返回首页。' : '没有匹配资料，可切换版本或调整筛选条件。'));
    } catch (error) {
      if (version !== this.listVersion) return;
      this.busy = false; this.onList({items: [], total: 0}); this.onStatus(error.message);
    }
  }
  closeDetail() { ++this.detailVersion; this.onDetail(null); }
  async source(id) {
    const version = ++this.detailVersion;
    this.onDetail({title: '正在加载原文…', content: ''});
    try {
      const data = await this.request(`/api/sources/${encodeURIComponent(id)}`);
      if (version === this.detailVersion) this.onDetail(data);
    } catch (error) {
      if (version === this.detailVersion) this.onDetail({error: error.message});
    }
  }
}
if (typeof module !== 'undefined') module.exports = {KnowledgeBrowser};

if (typeof document !== 'undefined') {
  const byId = id => document.getElementById(id);
  const token = localStorage.getItem('token') || '';
  let authorized = false;
  const reader = byId('detail');
  const scopeLabels = new Map();
  const listScopes = new Map();
  const kinds = {manual: '手册', faq: 'FAQ', rule: '规则'};
  const collator = new Intl.Collator(undefined, {numeric: true, sensitivity: 'base'});
  let selectedScope = {key: 'all', filters: {}};
  let readerOpener;
  let catalogRequest = 0;

  function refreshResults() {
    return browser.search(byId('title').value, byId('kind').value,
      {sort: 'title', include_scope: 'true', ...selectedScope.filters});
  }

  function showSource(id, opener) {
    readerOpener = opener;
    return browser.source(id);
  }

  function titleInfo(title) {
    const postgres = /^PostgreSQL \d+ p(\d+)-(\d+) (.+)$/.exec(title);
    if (postgres) return {title: postgres[3], pages: `PDF 第 ${Number(postgres[1])}–${Number(postgres[2])} 页`};
    const redis = /^Redis [\d.]+ \d{2} (.+)$/.exec(title);
    return {title: redis?.[1] || title};
  }

  function scopeButton(key, label, total, filters, edition = false, heading = label) {
    const button = document.createElement('button');
    button.type = 'button';
    button.className = edition ? 'catalog-button catalog-edition' : 'catalog-button';
    button.setAttribute('aria-pressed', String(selectedScope.key === key));
    const text = document.createElement('span');
    text.textContent = label;
    const count = document.createElement('span');
    count.className = 'catalog-count';
    count.textContent = String(total);
    count.setAttribute('aria-label', `${total} 条资料`);
    button.append(text, count);
    button.addEventListener('click', () => {
      if (!authorized || selectedScope.key === key) return;
      selectedScope = {key, filters};
      byId('scopeTitle').textContent = heading;
      for (const item of byId('libraryScopes').querySelectorAll('button')) {
        item.setAttribute('aria-pressed', String(item === button));
      }
      return refreshResults();
    });
    return button;
  }

  function paintCatalog(catalog) {
    const nav = byId('libraryScopes');
    nav.replaceChildren(
      scopeButton('all', '全部资料', catalog.total, {}),
      scopeButton('unassigned', '未设置版本', catalog.unassigned, {scope: 'unassigned'}),
    );
    for (const product of catalog.products) {
      const group = document.createElement('div');
      group.className = 'catalog-group';
      group.append(scopeButton(`product:${product.id}`, product.name, product.total, {product_id: product.id}));
      for (const edition of catalog.editions.filter(item => item.product_id === product.id)) {
        group.append(scopeButton(`edition:${edition.id}`, edition.name, edition.total, {edition_id: edition.id}, true,
          scopeLabels.get(edition.id)));
      }
      nav.append(group);
    }
  }

  async function loadLibrary() {
    const version = ++catalogRequest;
    const status = byId('catalogStatus');
    try {
      const data = await request('/api/knowledge/library');
      if (version !== catalogRequest || !authorized) return;
      if (!Array.isArray(data.products) || !Array.isArray(data.editions)) throw Error('资料目录暂不可用。');
      data.products.sort((a, b) => collator.compare(a.name, b.name));
      data.editions.sort((a, b) => collator.compare(a.name, b.name));
      const names = new Map(data.products.map(item => [item.id, item.name]));
      scopeLabels.clear();
      for (const edition of data.editions) {
        scopeLabels.set(edition.id, `${names.get(edition.product_id)} · ${edition.name}`);
      }
      paintCatalog(data);
      status.hidden = true;
    } catch (error) {
      if (version !== catalogRequest || !authorized) return;
      status.hidden = false;
      status.textContent = error.message;
    }
  }

  async function request(path, options = {}) {
    if (!authorized && path !== '/api/me') throw new Error('登录已失效，请重新登录。');
    let response;
    try {
      response = await fetch(path, {...options,
        headers: {Authorization: `Bearer ${token}`, 'Content-Type': 'application/json', ...options.headers},
        signal: AbortSignal.timeout(options.method === 'POST' ? 60000 : 20000)});
      if (response.status === 401 || response.status === 403) {
        authorized = false;
        byId('filters').disabled = true;
        byId('openIngest').disabled = byId('openRecovery').disabled = true;
        byId('ingestFields').disabled = true;
        savedId = null; byId('viewSaved').hidden = true;
        pending.clear();
        byId('previous').disabled = byId('next').disabled = true;
        byId('rows').replaceChildren();
        byId('libraryScopes').replaceChildren();
        byId('catalogStatus').hidden = true;
        browser.closeDetail();
        byId('status').textContent = '登录已失效，请重新登录后加载资料。';
        byId('loginLink').hidden = false;
        throw Object.assign(new Error('登录已失效或没有管理员权限，请重新登录。'), {status: response.status});
      }
      if (response.status === 409) throw new Error('相同资料正在处理或租约已失效，请稍后核对并重试。');
      const recovering = path.startsWith('/api/knowledge/ingest/recover/');
      if (!response.ok && path.startsWith('/api/knowledge/ingest/file?')) {
        const error = await response.json().catch(() => ({}));
        throw new Error(typeof error.detail === 'string' ? error.detail :
          response.status === 413 ? '文件超过上传大小限制。' : '文件入库失败，请检查文件后重试。');
      }
      if (!response.ok) throw new Error(response.status === 404 ?
        (recovering ? '待恢复记录不存在，请刷新列表。' : '资料不存在，请刷新列表。') :
        response.status === 422 && recovering ? '持久化记录无法恢复，请人工核对输入与处理阶段。' :
        response.status === 422 && options.method === 'POST' ? '入库参数不合法，请检查标题、正文、类型与关键词。' :
        response.status === 422 ? '筛选参数不合法，请检查标题和类型。' : '服务暂时不可用，请重新筛选或稍后重试。');
      return await response.json();
    } catch (error) {
      if (error.name === 'TimeoutError' || error.name === 'AbortError') throw new Error(options.method === 'POST' ?
        '入库请求超时，保存结果尚未确认。' : '请求超时，请重新筛选或重试查看原文。');
      if (error instanceof TypeError) throw new Error('网络连接失败，请检查连接后重试。');
      throw error;
    }
  }
  const browser = new KnowledgeBrowser({request,
    onStatus: message => { byId('status').textContent = authorized ? message : '登录已失效，请重新登录后加载资料。'; },
    onList: data => {
      if (!authorized) data = {items: [], total: 0};
      byId('rows').replaceChildren();
      listScopes.clear();
      for (const item of data.items) {
        const row = document.createElement('tr');
        const label = titleInfo(item.title);
        const titleCell = document.createElement('td');
        const title = document.createElement('div');
        title.className = 'item-title';
        title.textContent = label.title;
        const meta = document.createElement('div');
        meta.className = 'item-meta';
        meta.textContent = [kinds[item.kind] || item.kind, label.pages].filter(Boolean).join(' · ');
        titleCell.append(title, meta);

        const versions = document.createElement('td');
        if (item.edition_ids?.length) {
          const labels = item.edition_ids.map(id => scopeLabels.get(id) || id).sort(collator.compare);
          listScopes.set(item.id, labels);
          for (const label of labels) {
            const chip = document.createElement('span');
            chip.className = 'scope-chip';
            chip.textContent = label;
            versions.append(chip);
          }
        } else {
          versions.className = 'scope-none';
          versions.textContent = Array.isArray(item.edition_ids) ? '仅管理员' : '—';
        }
        const cell = document.createElement('td');
        const button = document.createElement('button');
        button.type = 'button';
        button.className = 'read-button';
        button.textContent = '查看原文';
        button.setAttribute('aria-label', `查看原文 · ${item.title}`);
        button.addEventListener('click', () => showSource(item.id, button));
        cell.append(button);
        row.append(titleCell, versions, cell);
        byId('rows').append(row);
      }
      byId('previous').disabled = !authorized || browser.busy || browser.offset === 0;
      byId('next').disabled = !authorized || browser.busy || browser.offset + browser.limit >= data.total;
      byId('pageNumber').textContent = data.total ?
        `第 ${Math.floor(browser.offset / browser.limit) + 1} / ${Math.ceil(data.total / browser.limit)} 页` : '第 1 页';
    },
    onDetail: data => {
      if (!data) {
        if (reader.open) reader.close();
        reader.hidden = true;
        return;
      }
      const label = titleInfo(data.title || '资料原文');
      const versions = listScopes.get(data.id) || [];
      byId('detailTitle').textContent = label.title;
      byId('readerMeta').textContent = [...versions, label.pages].filter(Boolean).join(' · ');
      byId('readerStatus').textContent = data.error || (data.id ? '' : '正在加载原文…');
      renderKnowledgeContent(byId('content'), data?.content);
      showOfficialSourceLink(byId('detailOfficial'), data.content);
      const keywords = data.keywords?.length ? `关键词：${data.keywords.join('、')}` : '';
      byId('keywords').textContent = [data.id && `资料编号 ${data.id}`, keywords].filter(Boolean).join(' · ');
      byId('readerBody').scrollTop = 0;
      reader.hidden = false;
      if (!reader.open) {
        reader.showModal();
        byId('closeDetail').focus();
      }
    },
  });
  byId('searchForm').addEventListener('submit', event => {
    event.preventDefault();
    if (authorized) return refreshResults();
  });
  byId('previous').addEventListener('click', () => browser.move(-1));
  byId('next').addEventListener('click', () => browser.move(1));
  byId('closeDetail').addEventListener('click', () => browser.closeDetail());
  reader.addEventListener('close', () => {
    if (reader.open) return;
    browser.closeDetail();
    readerOpener?.focus();
    readerOpener = null;
  });
  for (const [buttonID, panelID] of [['openIngest', 'ingestPanel'], ['openRecovery', 'recoveryPanel']]) {
    byId(buttonID).addEventListener('click', () => {
      byId(panelID).hidden = !byId(panelID).hidden;
      byId(buttonID).setAttribute('aria-expanded', String(!byId(panelID).hidden));
      if (buttonID === 'openIngest' && !byId(panelID).hidden && selectedScope.filters.edition_id) {
        const field = byId('ingestEditions');
        if (!field.value) field.value = selectedScope.filters.edition_id;
        if (!previewEdition.value) previewEdition.value = selectedScope.filters.edition_id;
      }
    });
  }
  let savedId = null;
  const editionSelect = byId('ingestEditions');
  const previewEdition = byId('ingestPreviewEdition');
  const previewResult = byId('ingestPreviewResult');

  async function loadIngestEditions() {
    const status = byId('ingestScopeStatus');
    try {
      const data = await request('/api/admin/product-catalog');
      if (!data || !Array.isArray(data.editions)) throw new Error('产品目录暂不可用，请刷新页面');
      const products = new Map(data.products.map(p => [p.id, p.name]));
      for (const edition of data.editions) {
        for (const select of [editionSelect, previewEdition]) {
          const option = document.createElement('option');
          option.value = edition.id;
          option.textContent = products.get(edition.product_id) + ' · ' + edition.name;
          select.append(option);
        }
      }
      editionSelect.disabled = byId('ingestPreview').disabled = byId('ingestSave').disabled = false;
      status.textContent = data.editions.length ? '未选择版本时，资料仅供管理员查看。' : '暂无产品版本，资料仅供管理员查看。';
    } catch (error) {
      status.textContent = error.message;
    }
  }

  function ingestInput() {
    const editionIDs = editionSelect.options ? Array.from(editionSelect.selectedOptions, option => option.value) : undefined;
    return {title: byId('ingestTitle').value, content: byId('ingestContent').value, editionIDs,
      kind: byId('ingestKind').value, keywords: byId('ingestKeywords').value, files: Array.from(byId('ingestFile').files || [])};
  }
  const batchPanel = byId('ingestBatch');
  const retryBatch = byId('retryIngestBatch');
  const batchLabels = {pending:'待提交', working:'正在处理', created:'已入库', existing:'资料已存在', invalid:'文件不符合要求', failed:'处理失败'};
  const ingest = new KnowledgeIngest({request,
    onPreview: result => {
      if (!authorized) return;
      const message = result.outside_edition ? '该版本客户会收到范围提示。' :
        result.handoff_requested ? '此问题会进入人工客服流程。' :
        result.matched ? '该版本客户可以检索到这份资料。' : '该版本客户本次未检索到这份资料。';
      const titles = result.items?.map(item => item.title).join('、');
      previewResult.textContent = result.error || message + (titles ? ' 命中资料：' + titles : '');
    },
    onStatus: message => { byId('ingestStatus').textContent = authorized ? message : '登录已失效，请重新登录。输入仍保留在当前页面。'; },
    onBusy: busy => {
      byId('ingestFields').disabled = !authorized || busy;
      if (busy) { savedId = null; byId('viewSaved').hidden = true; }
    },
    onBatch: entries => {
      batchPanel.hidden = !authorized || !entries.length;
      retryBatch.hidden = !entries.some(entry => entry.status === 'failed');
      retryBatch.disabled = !authorized || ingest.busy;
      byId('ingestBatchRows').replaceChildren();
      if (!authorized) return;
      for (const entry of entries) {
        const row = document.createElement('li');
        const file = document.createElement('strong');
        file.className = 'batch-file';
        file.textContent = entry.file.name;
        const state = document.createElement('span');
        state.textContent = batchLabels[entry.status] + (entry.error ? ` · ${entry.error}` : '');
        row.append(file, state);
        if (entry.result || entry.status === 'failed') {
          const button = document.createElement('button');
          button.type = 'button';
          button.textContent = entry.result ? '查看原文' : '重试此文件';
          button.disabled = ingest.busy;
          button.addEventListener('click', () => {
            if (!authorized || ingest.busy) return;
            if (entry.result) return showSource(entry.result.knowledge_id, button);
            return ingest.retryBatch(entry);
          });
          row.append(button);
        }
        byId('ingestBatchRows').append(row);
      }
    },
    onSaved: data => {
      if (!authorized) return;
      savedId = data.knowledge_id; byId('viewSaved').hidden = false;
      browser.load();
      void loadLibrary();
    },
  });
  retryBatch.addEventListener('click', () => { if (authorized) return ingest.retryBatch(); });
  byId('ingestForm').addEventListener('submit', event => {
    event.preventDefault();
    if (authorized) ingest.submit(ingestInput());
  });
  byId('ingestPreview').addEventListener('click', () => {
    const query = byId('ingestPreviewQuery').value.trim();
    if (!authorized || ingest.busy) return;
    if (!query || !previewEdition.value) {
      previewResult.textContent = '请选择客户所购版本，并输入检索问题。';
      return;
    }
    previewResult.textContent = '正在按所选版本检索…';
    return ingest.submit(ingestInput(), {editionID: previewEdition.value, query});
  });
  byId('ingestFile').addEventListener('change', () => {
    const file = byId('ingestFile').files?.[0];
    byId('ingestContent').required = !file;
    byId('ingestTitle').required = !file;
  });
  byId('ingestForm').addEventListener('input', () => {
    savedId = null; byId('viewSaved').hidden = true;
    previewResult.textContent = '';
  });
  byId('viewSaved').addEventListener('click', () => {
    if (authorized && savedId) return showSource(savedId, byId('viewSaved'));
  });
  const pending = new KnowledgeRecovery({request,
    onStatus: message => { byId('pendingStatus').textContent = authorized ? message : '登录已失效，请重新登录后读取待恢复记录。'; },
    onResult: message => {
      byId('recoveryStatus').textContent = authorized ? message : '';
      byId('viewRecovered').hidden = !authorized || !pending.recoveredId;
    },
    onRecovered: () => { if (authorized) { browser.load(); void loadLibrary(); } },
    onBusy: busy => {
      byId('refreshPending').disabled = !authorized || busy;
      byId('pendingStage').disabled = !authorized || pending.recovering;
      byId('pendingStage').value = pending.stage;
      byId('pendingPrevious').disabled = !authorized || busy || pending.offset === 0 || pending.total === 0;
      byId('pendingNext').disabled = !authorized || busy || pending.offset + pending.limit >= pending.total;
      for (const button of byId('pendingRows').querySelectorAll('button')) button.disabled = !authorized || busy;
    },
    onRows: items => {
      byId('pendingRows').replaceChildren();
      if (!authorized) return;
      for (const item of items) {
        const row = document.createElement('tr');
        const stage = {parsed: '已保存输入', chunked: '已完成分块'}[item.stage] || item.stage;
        const date = new Date(item.updated_at * 1000);
        for (const value of [item.knowledge_id, stage, item.chunk_count,
          Number.isNaN(date.getTime()) ? '未知时间' : date.toLocaleString()]) {
          const cell = document.createElement('td'); cell.textContent = value; row.append(cell);
        }
        const cell = document.createElement('td'), button = document.createElement('button');
        button.textContent = '恢复入库';
        button.addEventListener('click', () => { if (authorized) pending.recover(item.fingerprint); });
        cell.append(button); row.append(cell); byId('pendingRows').append(row);
      }
    },
  });
  byId('refreshPending').addEventListener('click', () => { if (authorized) pending.load(0); });
  byId('pendingStage').addEventListener('change', () => {
    if (authorized) pending.selectStage(byId('pendingStage').value);
  });
  byId('pendingPrevious').addEventListener('click', () => { if (authorized) pending.move(-1); });
  byId('pendingNext').addEventListener('click', () => { if (authorized) pending.move(1); });
  byId('viewRecovered').addEventListener('click', () => {
    if (authorized && pending.recoveredId) {
      return showSource(pending.recoveredId, byId('viewRecovered'));
    }
  });
  (async () => {
    try {
      const identity = await request('/api/me');
      if (!identity.user || identity.user.role !== 'admin') throw new Error('仅管理员可以浏览资料列表，请登录管理员账号。');
      authorized = true;
      void loadIngestEditions();
      byId('filters').disabled = byId('ingestFields').disabled = false;
      byId('refreshPending').disabled = false;
      byId('pendingStage').disabled = false;
      byId('openIngest').disabled = byId('openRecovery').disabled = false;
      byId('access').textContent = `管理员：${identity.user.name || identity.user.username}`;
      await loadLibrary();
      if (authorized) await refreshResults();
    } catch (error) {
      byId('access').textContent = error.message; byId('loginLink').hidden = false;
    }
  })();
}
