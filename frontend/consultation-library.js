(function (root) {
  'use strict';

  const pageSize = 15;
  const collection = '/api/consultation/library';
  const labels = new Map([['manual', '手册'], ['faq', '常见问题'], ['rule', '规则']]);

  function sourcePath(edition, id) {
    return collection + '/' + encodeURIComponent(id) + '?' + new URLSearchParams({edition_id: edition});
  }

  function createConsultationLibrary({dialog, request, editions, canUse, openSource}) {
    const doc = dialog.ownerDocument;
    function node(tag, {className, id, text} = {}) {
      const element = doc.createElement(tag);
      if (className) element.className = className;
      if (id) element.id = id;
      if (text !== undefined) element.textContent = text;
      return element;
    }

    function button(text, id, click) {
      const control = node('button', {id, className: 'ticket-control', text});
      control.type = 'button';
      control.addEventListener('click', click);
      return control;
    }

    function option(value, text) {
      const element = node('option', {text});
      element.value = value;
      return element;
    }

    function label(text, control) {
      const element = node('label', {text});
      element.htmlFor = control.id;
      return element;
    }

    const head = node('header', {className: 'drawer-head'});
    const title = node('h2', {id: 'consultLibraryTitle', text: '查版本资料'});
    const close = button('关闭', 'closeConsultLibrary', () => hide(true));
    head.append(title, close);

    const body = node('div', {className: 'drawer-body consult-library-body'});
    const edition = node('select', {id: 'libraryEdition', className: 'ticket-control'});
    const query = node('input', {id: 'libraryQuery', className: 'ticket-control'});
    query.type = 'search';
    query.placeholder = '章节名、功能或错误码';
    query.maxLength = 200;
    const kind = node('select', {id: 'libraryKind', className: 'ticket-control'});
    kind.append(option('', '全部类型'), ...Array.from(labels, ([value, text]) => option(value, text)));
    const search = node('button', {id: 'librarySearch', className: 'ticket-control ticket-primary', text: '搜索'});
    search.type = 'submit';
    const form = node('form', {className: 'consult-library-filters'});
    form.setAttribute('role', 'search');
    form.setAttribute('aria-label', '搜索该版本的资料');
    form.append(label('产品版本', edition), edition, label('搜索词', query), query, label('资料类型', kind), kind, search);

    const resultHeading = node('h3', {id: 'libraryResultsHeading'});
    resultHeading.tabIndex = -1;
    const status = node('p', {id: 'libraryStatus', className: 'ticket-note'});
    status.setAttribute('role', 'status');
    const retry = button('重新读取', 'libraryRetry', () => load(active, active.lastRequested, true));
    const resultList = node('ol', {id: 'libraryResults', className: 'history-list consult-library-list'});
    resultList.setAttribute('aria-labelledby', resultHeading.id);
    const paging = node('nav', {className: 'ticket-toolbar consult-library-pages'});
    paging.setAttribute('aria-label', '资料分页');
    const previous = button('上一页', 'libraryPrevious', () => move(-1));
    const next = button('下一页', 'libraryNext', () => move(1));
    paging.append(previous, next);
    body.append(form, resultHeading, status, retry, resultList, paging);
    dialog.replaceChildren(head, body);
    dialog.setAttribute('aria-labelledby', title.id);

    const recentFilters = new Map();
    let active = null;
    let requestID = 0;
    let controller = null;

    function isCurrent(state) {
      return state && active === state && dialog.open && canUse();
    }

    function stopRead() {
      requestID++;
      controller?.abort();
      controller = null;
    }

    function rememberFilters(state) {
      if (!state.edition) return;
      recentFilters.set(state.edition, {
        query: query.value,
        kind: kind.value,
        submitted: state.submitted,
        offset: state.page?.offset || 0,
      });
    }

    function hide(restoreFocus) {
      if (!active) return;
      const {opener} = active;
      rememberFilters(active);
      active = null;
      stopRead();
      dialog.close();
      if (restoreFocus && canUse() && opener?.isConnected !== false) opener?.focus();
    }

    dialog.addEventListener('cancel', event => {
      event.preventDefault();
      hide(true);
    });

    function open(opener, preferred) {
      if (!canUse() || dialog.open) return;
      const available = editions();
      const selected = available.find(item => item.id === preferred)?.id ||
        (available.length === 1 ? available[0].id : '');
      active = {opener, edition: '', editionLabel: '', page: null, submitted: null, lastRequested: null, loading: false};
      edition.replaceChildren(option('', '选择所购版本'), ...available.map(item => option(item.id, item.label)));
      edition.value = selected;
      edition.disabled = available.length === 0;
      dialog.showModal();
      switchEdition(selected, available);
      (selected ? query : available.length ? edition : close).focus();
    }

    function switchEdition(selected, available) {
      const state = active;
      if (!isCurrent(state)) return;
      rememberFilters(state);
      stopRead();
      state.edition = selected;
      state.editionLabel = available.find(item => item.id === selected)?.label || '';
      const saved = recentFilters.get(selected);
      query.value = saved?.query || '';
      kind.value = saved?.kind || '';
      state.page = null;
      state.submitted = null;
      state.lastRequested = null;
      state.loading = false;
      if (!state.editionLabel) {
        render(state, available.length ? '先选择产品版本。' : '当前账号没有可以查询资料的有效服务。');
        return;
      }
      load(state, {...(saved?.submitted || {query: '', kind: ''}), offset: saved?.offset || 0});
    }

    edition.addEventListener('change', () => switchEdition(edition.value, editions()));

    form.addEventListener('submit', event => {
      event.preventDefault();
      const state = active;
      if (!isCurrent(state) || !state.edition) return;
      const text = query.value.trim();
      if ([...text].length > 100) {
        status.textContent = '搜索词最多 100 字。';
        query.focus();
        return;
      }
      load(state, {query: text, kind: kind.value, offset: 0}, true);
    });

    function move(direction) {
      const state = active;
      const page = state?.page;
      if (!isCurrent(state) || !page || state.loading) return;
      const offset = page.offset + direction * pageSize;
      if (offset < 0 || offset >= page.total) return;
      load(state, {...state.submitted, offset}, true);
    }

    async function load(state, filters, focusResults = false) {
      if (!isCurrent(state) || !state.edition || !filters) return;
      stopRead();
      const id = requestID;
      const scope = state.edition;
      const currentController = new AbortController();
      controller = currentController;
      const current = () => isCurrent(state) && requestID === id && state.edition === scope;
      const params = new URLSearchParams({edition_id: scope, limit: pageSize, offset: filters.offset});
      if (filters.query) params.set('q', filters.query);
      if (filters.kind) params.set('kind', filters.kind);
      state.lastRequested = filters;
      state.page = null;
      state.loading = true;
      render(state, '正在读取该版本的资料…');
      try {
        const response = await request(collection + '?' + params, {signal: currentController.signal});
        if (!current()) return;
        if (response?.edition_id !== scope || !Array.isArray(response.items) ||
            !Number.isInteger(response.total) || response.offset !== filters.offset) {
          throw new Error('读取的资料版本不一致，请重试。');
        }
        if (filters.offset && filters.offset >= response.total) {
          load(state, {...filters, offset: 0}, focusResults);
          return;
        }
        state.submitted = {query: filters.query, kind: filters.kind};
        state.page = response;
        state.loading = false;
        render(state);
        if (focusResults) resultHeading.focus();
      } catch (error) {
        if (!current()) return;
        state.loading = false;
        render(state, error.status === 403 ? '该版本当前不可访问。可以选择其他版本。' :
          error.message || '读取资料失败。请重试。', error.status !== 403);
      } finally {
        if (controller === currentController) controller = null;
      }
    }

    function snippet(text, term) {
      const paragraph = node('p', {className: 'history-excerpt'});
      const start = term ? text.toLowerCase().indexOf(term.toLowerCase()) : -1;
      if (start < 0 || text.slice(start, start + term.length).toLowerCase() !== term.toLowerCase()) {
        paragraph.textContent = text;
        return paragraph;
      }
      paragraph.append(text.slice(0, start), node('mark', {text: text.slice(start, start + term.length)}),
        text.slice(start + term.length));
      return paragraph;
    }

    function resultRow(state, item) {
      const title = node('strong', {text: item.title, className: 'history-result-title'});
      const field = state.submitted.query ? (item.matched_in === 'title' ? ' · 标题匹配' : ' · 正文匹配') : '';
      const kind = node('p', {text: (labels.get(item.kind) || '资料') + field, className: 'history-meta'});
      const open = button('查阅原文', undefined, () => {
        if (!isCurrent(state) || state.loading) return;
        openSource({...item, edition: state.edition, editionLabel: state.editionLabel, query: state.submitted.query}, open);
      });
      open.setAttribute('aria-label', '查阅原文：' + item.title);
      const row = node('li', {className: 'history-result'});
      row.append(title, kind);
      if (item.excerpt) row.append(snippet(item.excerpt, state.submitted.query));
      row.append(open);
      return row;
    }

    function render(state, info = '', showRetry = false) {
      const {page, loading} = state;
      query.disabled = kind.disabled = search.disabled = !state.editionLabel;
      retry.hidden = !showRetry;
      retry.disabled = loading;
      resultHeading.textContent = state.editionLabel ? state.editionLabel + ' 的资料' : '版本资料';
      resultList.setAttribute('aria-busy', String(loading));
      resultList.replaceChildren(...(page?.items || []).map(item => resultRow(state, item)));
      paging.hidden = !page || page.total <= pageSize;
      previous.disabled = loading || !page?.offset;
      next.disabled = loading || !page || page.offset + page.items.length >= page.total;
      if (!page) status.textContent = info;
      else if (!page.total) status.textContent = state.submitted.query || state.submitted.kind
        ? '没有匹配的资料。可以换搜索词或资料类型。' : '这个版本还没有可查阅的资料。';
      else status.textContent = '显示第 ' + (page.offset + 1) + ' 至 ' + (page.offset + page.items.length) +
        ' 条，共 ' + page.total + ' 条资料。';
    }

    return {open, close: () => hide(false)};
  }

  function createConsultationDraft({container, title, status, adjust, inspect, remove, canUse, readVersion, chooseVersion, review, onChange}) {
    const drafts = new Map();
    let conversation = '';
    let busy = false;

    const current = () => drafts.get(conversation) || null;

    function render() {
      const state = current();
      container.hidden = !state;
      if (!state) return;
      const matches = state.edition === readVersion();
      title.textContent = '指定资料：' + state.title + ' · ' + state.editionLabel +
        (state.section ? ' · ' + state.section.title : '');
      status.textContent = state.error
        ? state.error === 'consultation_document_changed' ? '资料已更新，请重新查阅。' : '当前不可使用这份资料。'
        : matches ? (state.section ? '本次提问只在选定小节中查找依据。' : '本次提问只在这份资料中查找依据。')
          : '这份资料与当前咨询版本不同。';
      adjust.hidden = matches || Boolean(state.error);
      for (const button of [adjust, inspect, remove]) button.disabled = busy || !canUse();
    }

    adjust.addEventListener('click', () => {
      const state = current();
      if (state && canUse() && !busy && !state.error) chooseVersion(state.edition);
    });

    inspect.addEventListener('click', () => {
      const state = current();
      if (state && canUse() && !busy) review(state, inspect);
    });

    remove.addEventListener('click', () => {
      if (!canUse() || busy) return;
      drafts.delete(conversation);
      render();
      onChange();
    });

    return {
      select(id) {
        conversation = id;
        render();
      },
      move(from, to) {
        if (drafts.has(from)) {
          drafts.set(to, drafts.get(from));
          drafts.delete(from);
        }
        conversation = to;
        render();
      },
      attach(details) {
        drafts.set(conversation, details);
        render();
      },
      current,
      refresh: render,
      busy(value) {
        busy = value;
        render();
      },
      finish(id, document, error) {
        if (document && drafts.get(id) === document) {
          if (error) document.error = error;
          else drafts.delete(id);
          render();
        }
      },
    };
  }

  function createConsultationOutline({container, select, summary, displaySection}) {
    const doc = select.ownerDocument;
    let snapshot = null;

    function option(value, text) {
      const element = doc.createElement('option');
      element.value = value;
      element.textContent = text;
      return element;
    }

    function key(section) {
      return section ? section.start_line + ':' + section.end_line : '';
    }

    function show() {
      if (!snapshot) return;
      const section = snapshot.sections.get(select.value);
      const content = section
        ? snapshot.lines.slice(section.start_line - 1, section.end_line).join('\n')
        : snapshot.original;
      const range = section ? '第 ' + section.start_line + '–' + section.end_line + ' 行' : '';
      const limitNote = snapshot.limited ? '目录显示前 240 节。可在全文内继续查找。' : '';
      summary.textContent = [range, limitNote].filter(Boolean).join(' · ');
      displaySection(content, section || null);
    }

    select.addEventListener('change', show);

    return {
      clear() {
        snapshot = null;
        container.hidden = true;
        select.replaceChildren();
        summary.textContent = '';
      },
      review(details, previous) {
        const original = details.content || '';
        const lines = original.replace(/\r\n/g, '\n').split('\n');
        const sections = new Map();
        for (const section of details.sections || []) {
          if (typeof section.title !== 'string' || !Number.isInteger(section.start_line) ||
              !Number.isInteger(section.end_line) || section.start_line < 1 ||
              section.start_line > section.end_line || section.end_line > lines.length) continue;
          sections.set(key(section), section);
        }
        snapshot = {original, lines, sections, limited: details.sections_limited === true};
        const choices = Array.from(sections, ([value, section]) => {
          const depth = Math.max(0, Math.min((section.level || 1) - 1, 3));
          return option(value, '　'.repeat(depth) + section.title + '（' + section.start_line + ' 行）');
        });
        select.replaceChildren(option('', '整份资料'), ...choices);
        select.value = sections.has(key(previous)) ? key(previous) : '';
        container.hidden = sections.size === 0;
        show();
      },
    };
  }

  root.consultationSourcePath = sourcePath;
  root.createConsultationDraft = createConsultationDraft;
  root.createConsultationLibrary = createConsultationLibrary;
  root.createConsultationOutline = createConsultationOutline;
  if (typeof module !== 'undefined' && module.exports) {
    module.exports = {sourcePath, createConsultationDraft, createConsultationLibrary, createConsultationOutline};
  }
})(globalThis);
