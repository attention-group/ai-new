(function(root) {
  'use strict';

  const lanes = ['left', 'right'];
  const api = '/api/chat/comparisons';
  const names = {left: '版本 A', right: '版本 B'};
  const idPattern = /^[a-f0-9]{32}$/;

  function editionGroups(editions) {
    const groups = new Map();
    for (const item of editions) {
      if (!item?.product_id || !item.id || !item.name) continue;
      if (!groups.has(item.product_id)) {
        groups.set(item.product_id, {id: item.product_id, label: item.product, versions: []});
      }
      const group = groups.get(item.product_id);
      if (!group.versions.some(version => version.id === item.id)) group.versions.push(item);
    }
    return Array.from(groups.values()).filter(group => group.versions.length > 1);
  }

  function sourceMap(lane) {
    const result = new Map();
    const sources = lane.answer?.sources;
    if (!Array.isArray(sources) || lane.answer.edition_id !== lane.edition) return result;
    for (const item of sources) {
      if (typeof item?.id === 'string' && item.id && !result.has(item.id)) result.set(item.id, item);
    }
    return result;
  }

  function compareSources(pair) {
    const left = sourceMap(pair.left);
    const right = sourceMap(pair.right);
    const groups = {common: [], left: [], right: []};
    for (const [id, source] of left) {
      if (right.has(id)) groups.common.push(source);
      else groups.left.push(source);
    }
    for (const [id, source] of right) {
      if (!left.has(id)) groups.right.push(source);
    }
    return groups;
  }

  function answerLines(answer) {
    return answer.split(/\r?\n/).map(text => text.trimEnd()).filter(text => text.trim());
  }

  // Preserve duplicate lines and relative order. A shared operation in the wrong
  // sequence must not be collapsed into one shared checklist item.
  function alignReplies(first, second) {
    if (first.length + second.length > 100000) return null;
    const a = answerLines(first);
    const b = answerLines(second);
    if (a.length > 350 || b.length > 350) return null;
    const left = a.map(line => line.trim());
    const right = b.map(line => line.trim());
    const scores = Array.from({length: a.length + 1}, () => new Uint16Array(b.length + 1));
    for (let i = a.length - 1; i >= 0; --i) {
      for (let j = b.length - 1; j >= 0; --j) {
        scores[i][j] = left[i] === right[j] ? 1 + scores[i + 1][j + 1] :
          Math.max(scores[i + 1][j], scores[i][j + 1]);
      }
    }
    const blocks = [];
    let i = 0;
    let j = 0;
    while (i < a.length || j < b.length) {
      const same = i < a.length && j < b.length && left[i] === right[j];
      let block = blocks.at(-1);
      if (!block || block.same !== same) {
        block = {same, left: [], right: []};
        blocks.push(block);
      }
      if (same) {
        block.left.push(a[i++]);
        block.right.push(b[j++]);
      } else if (j === b.length || (i < a.length && scores[i + 1][j] >= scores[i][j + 1])) {
        block.left.push(a[i++]);
      } else {
        block.right.push(b[j++]);
      }
    }
    return blocks;
  }

  function validatePair(data, id) {
    if (data?.id !== id || !data.question || !data.product || !data.left?.edition || !data.right?.edition ||
        data.left.edition === data.right.edition) throw new Error('读取到的版本对照不完整，请重试。');
    for (const key of lanes) {
      const lane = data[key];
      if (!['ready', 'running', 'unavailable', 'saved'].includes(lane.state)) throw new Error('版本结果暂时无法核对。');
      if (lane.state === 'saved') {
        const answer = lane.answer;
        if (!answer?.message_id || !lane.conversation || answer.conversation_id !== lane.conversation ||
            typeof answer.reply !== 'string' || (answer.edition_id && answer.edition_id !== lane.edition)) {
          throw new Error('回答与选定版本不一致，请重新读取。');
        }
      }
    }
    return data;
  }

  function describePair(pair) {
    const stored = lanes.filter(key => pair[key].state === 'saved');
    const grounded = stored.filter(key => sourceMap(pair[key]).size);
    if (stored.length < 2) {
      if (pair.left.state === 'running' || pair.right.state === 'running') return '回答仍在生成，可以稍后核对。';
      return stored.length ? '已保存一份回答。可以单独完成另一份。' : '等待两个版本的回答。';
    }
    if (!grounded.length) return '两个版本都缺少可引用的资料。请补充功能名称或完整报错后重新对照。';
    if (grounded.length === 1) {
      return '只有' + pair[grounded[0]].label + '返回了可核对的来源。请结合原文判断适用范围。';
    }
    return '两份回答都有可核对的来源。可以按段对照，或进入其中一个版本继续追问。';
  }

  function createEditionComparison({dialog, request, isActive, canNavigate, currentEdition, readDraft,
    openSource, openTurn, newID}) {
    const doc = dialog.ownerDocument;
    const drafts = {question: '', product: '', left: '', right: ''};
    const sending = new Map();
    const creationKeys = new Map();
    let groups = [];
    let page = [];
    let next = '';
    let current = null;
    let sequence = 0;
    let listSequence = 0;
    let opener;
    let view = 'new';
    let creating = false;
    let mode = 'answers';
    let reading = false;

    function el(tag, text = '', className = '') {
      const target = doc.createElement(tag);
      if (text) target.textContent = text;
      if (className) target.className = className;
      return target;
    }

    function control(label, action, key, primary = false) {
      const button = el('button', label, 'ticket-control' + (primary ? ' ticket-primary' : ''));
      button.type = 'button';
      if (key) button.dataset.compareAction = key;
      button.addEventListener('click', action);
      return button;
    }

    function field(name, input, id) {
      const wrapper = el('label', name, 'comparison-field');
      input.id = id;
      wrapper.htmlFor = id;
      wrapper.append(input);
      return wrapper;
    }

    function option(id, label) {
      const item = el('option', label);
      item.value = id;
      return item;
    }

    const heading = el('h2', '对照版本', 'comparison-heading');
    heading.id = 'comparisonHeading';
    heading.tabIndex = -1;
    const close = control('关闭', () => hide(true), 'close');
    const head = el('header', '', 'drawer-head');
    head.append(heading, close);
    const body = el('div', '', 'drawer-body comparison-scroll');
    const tabs = el('nav', '', 'history-tabs ticket-toolbar');
    tabs.setAttribute('aria-label', '版本对照');
    const start = control('新建对照', () => changeView('new'), 'new');
    const history = control('对照记录', () => changeView('history'), 'history');
    tabs.append(start, history);
    const status = el('p', '', 'ticket-note comparison-status');
    status.setAttribute('role', 'status');
    const retryRead = control('重新读取', () => refreshIndex(false), 'retry-index');

    const form = el('form', '', 'comparison-form');
    const products = el('select', '', 'ticket-control');
    const left = el('select', '', 'ticket-control');
    const right = el('select', '', 'ticket-control');
    const versions = el('div', '', 'comparison-versions');
    versions.append(field('版本 A', left, 'comparisonLeft'), field('版本 B', right, 'comparisonRight'));
    const question = el('textarea', '', 'ticket-control');
    question.rows = 4;
    question.placeholder = '例如：导出时提示 E407，怎么检查目录权限？';
    const useDraft = control('带入当前输入框的问题', () => {
      const value = readDraft();
      if (!value.trim()) {
        status.textContent = '当前会话的输入框为空。';
        return;
      }
      if (question.value.trim() && question.value !== value && !root.confirm('用当前会话的问题替换对照问题？')) return;
      question.value = drafts.question = value;
      question.focus();
      validateInput();
    }, 'use-draft');
    const submit = el('button', '分别向两个版本提问', 'ticket-control ticket-primary');
    submit.type = 'submit';
    submit.id = 'sendComparison';
    const notice = el('p', '同一个问题会在两个独立会话中分别提问一次。请写出完整问题，省略只属于某一版的版本号。', 'ticket-note');
    const checks = el('p', '', 'ticket-note');
    checks.setAttribute('role', 'status');
    form.append(field('所购产品', products, 'comparisonProduct'), versions,
      field('对照问题', question, 'comparisonQuestion'), useDraft, notice, checks, submit);
    const list = el('ol', '', 'history-list');
    list.id = 'comparisonHistory';
    const more = control('加载更多记录', () => refreshIndex(true), 'more');
    const output = el('section', '', 'comparison-output');
    output.id = 'comparisonResults';
    body.append(tabs, status, retryRead, form, list, more, output);
    dialog.replaceChildren(head, body);
    dialog.setAttribute('aria-labelledby', heading.id);
    dialog.addEventListener('cancel', event => {
      event.preventDefault();
      hide(true);
    });

    const visible = () => dialog.open && isActive();
    const isViewing = pair => visible() && view === 'result' && current === pair;

    function hide(restore) {
      sequence++;
      listSequence++;
      reading = false;
      if (!current && view === 'result') view = 'history';
      if (dialog.open) dialog.close();
      if (restore && isActive()) opener?.focus();
    }

    function open(button, selectedQuestion, selectedEdition) {
      if (dialog.open || !isActive()) return;
      if (selectedQuestion) {
        if (creating) return;
        if (drafts.question.trim() && drafts.question !== selectedQuestion && !root.confirm('用选中的问题替换对照草稿？')) return;
        drafts.question = selectedQuestion;
        drafts.product = '';
        drafts.left = selectedEdition || currentEdition();
        drafts.right = '';
        view = 'new';
        current = null;
      }
      opener = button;
      dialog.showModal();
      heading.focus();
      if (current && view === 'result') {
        renderLayout();
        readPair(current.id);
        return;
      }
      if (!drafts.question) drafts.question = readDraft();
      question.value = drafts.question;
      renderLayout();
      refreshIndex(false);
    }

    function changeView(nextView) {
      if (!visible() || creating) return;
      sequence++;
      view = nextView;
      current = null;
      status.textContent = '';
      retryRead.hidden = true;
      body.scrollTop = 0;
      renderLayout();
      refreshIndex(false);
    }

    function renderLayout() {
      start.setAttribute('aria-pressed', String(view === 'new'));
      history.setAttribute('aria-pressed', String(view === 'history'));
      start.disabled = history.disabled = creating;
      form.hidden = view !== 'new';
      list.hidden = view !== 'history';
      output.hidden = view !== 'result';
      more.hidden = view !== 'history' || !next;
      more.disabled = reading;
      retryRead.hidden = true;
      submit.disabled = creating || reading || !groups.length;
      for (const input of [products, left, right, question, useDraft]) input.disabled = creating;
    }

    function restoreProducts() {
      const chosen = currentEdition();
      const missingEdition = [drafts.left, drafts.right].some(id =>
        id && !groups.some(group => group.versions.some(item => item.id === id)));
      if (missingEdition && groups.length) {
        products.replaceChildren(option('', '原版本当前无法对照，请重新选择产品'),
          ...groups.map(group => option(group.id, group.label)));
        products.value = drafts.product = '';
        left.replaceChildren();
        right.replaceChildren();
        validateInput();
        return;
      }
      const preferred = groups.find(item => item.id === drafts.product) ||
        groups.find(item => item.versions.some(version => version.id === drafts.left)) ||
        groups.find(item => item.versions.some(version => version.id === chosen)) || groups[0];
      products.replaceChildren(...groups.map(item => option(item.id, item.label)));
      products.value = preferred?.id || '';
      drafts.product = products.value;
      if (!drafts.left && preferred?.versions.some(version => version.id === chosen)) drafts.left = chosen;
      restoreVersions();
    }

    function restoreVersions() {
      const group = groups.find(item => item.id === drafts.product);
      const items = group?.versions || [];
      const chosen = items.find(item => item.id === drafts.left) || items[0];
      left.replaceChildren(...items.map(item => option(item.id, item.name)));
      left.value = drafts.left = chosen?.id || '';
      const alternatives = items.filter(item => item.id !== drafts.left);
      right.replaceChildren(...alternatives.map(item => option(item.id, item.name)));
      right.value = drafts.right = alternatives.find(item => item.id === drafts.right)?.id || alternatives[0]?.id || '';
      validateInput();
    }

    products.addEventListener('change', () => {
      drafts.product = products.value;
      drafts.left = drafts.right = '';
      restoreVersions();
    });
    left.addEventListener('change', () => {
      const prior = drafts.left;
      drafts.left = left.value;
      if (drafts.left === drafts.right) drafts.right = prior;
      restoreVersions();
    });
    right.addEventListener('change', () => { drafts.right = right.value; validateInput(); });
    question.addEventListener('input', () => { drafts.question = question.value; validateInput(); });

    function validateInput() {
      const length = [...question.value.trim()].length;
      const ready = Boolean(products.value && left.value && right.value && left.value !== right.value &&
        left.value === drafts.left && right.value === drafts.right);
      checks.textContent = !ready ? '需要同一产品的两个有效版本。可通过「对照记录」查看之前的回答。' :
        length > 10000 ? '问题超过 10000 字，请精简后发送。' : '';
      submit.disabled = !ready || creating || reading || !length || length > 10000;
    }

    async function refreshIndex(append) {
      if (!visible() || view === 'result') return;
      const mark = ++listSequence;
      const prior = append ? next : '';
      reading = true;
      status.textContent = append ? '正在读取更多对照…' : '正在读取版本和记录…';
      retryRead.hidden = true;
      more.disabled = submit.disabled = true;
      try {
        const result = await request(api + (prior ? '?before=' + encodeURIComponent(prior) : ''));
        if (!visible() || mark !== listSequence || view === 'result') return;
        if (!Array.isArray(result?.items) || !Array.isArray(result.editions)) throw new Error('读取记录失败，请重试。');
        groups = editionGroups(result.editions);
        const existing = prior ? page : [];
        const seen = new Set(existing.map(item => item.id));
        page = [...existing, ...result.items.filter(item => !seen.has(item.id))];
        next = result.next_before;
        status.textContent = view === 'history' ? (page.length ? '已读取 ' + page.length + ' 组对照。' : '还没有版本对照。') : '';
        renderHistory();
        restoreProducts();
      } catch (error) {
        if (!visible() || mark !== listSequence || view === 'result') return;
        status.textContent = error.message || '读取失败，请重试。';
        retryRead.hidden = false;
      } finally {
        if (mark === listSequence) {
          reading = false;
          more.disabled = false;
          more.hidden = view !== 'history' || !next;
          validateInput();
        }
      }
    }

    function renderHistory() {
      const rows = page.map(item => {
        const row = el('li', '', 'history-result');
        const time = new Date(item.created_at * 1000).toLocaleString('zh-CN');
        const label = item.product + ' · ' + item.left + ' / ' + item.right;
        const details = el('p', time + ' · 已保存 ' + item.saved + ' / 2', 'history-meta');
        const viewPair = control('查看对照', () => readPair(item.id), 'view');
        viewPair.setAttribute('aria-label', '查看对照：' + label + '，' + item.question);
        row.append(el('h3', label, 'history-result-title'), el('p', item.question, 'history-excerpt'), details, viewPair);
        return row;
      });
      list.replaceChildren(...rows);
    }

    function failureText(error) {
      if (error.status === 429) return '提问较频繁，稍后再试。';
      if (error.status === 409) return '该会话正在生成其他回答，请先核对进度。';
      if (error.status === 422 || error.status === 403) return error.message;
      return '请求结果待确认。请先核对保存状态。';
    }

    function turnKey(pair, side) {
      return pair.id + '/' + side;
    }

    function validateAsk(pair, side, result) {
      const lane = pair[side];
      if (!result?.message_id || !result.conversation_id || typeof result.reply !== 'string' ||
          (lane.conversation && lane.conversation !== result.conversation_id) ||
          (result.edition_id && result.edition_id !== lane.edition)) {
        throw new Error('回答暂时无法对应到所选版本。');
      }
    }

    async function ask(pair, side) {
      const key = turnKey(pair, side);
      const lane = pair[side];
      if (!isViewing(pair) || lane.state !== 'ready' || sending.has(key)) return;
      const run = request(api + '/' + key, {method: 'POST', data: {}, timeout: 120000});
      sending.set(key, run);
      lane.error = '';
      renderResults(pair);
      try {
        const saved = await run;
        if (!isActive()) return;
        validateAsk(pair, side, saved);
        lane.answer = saved;
        lane.state = 'saved';
        lane.conversation = saved.conversation_id;
        lane.uncertain = false;
      } catch (error) {
        if (!isActive()) return;
        lane.error = failureText(error);
        lane.uncertain = ![403, 409, 422, 429].includes(error.status);
        if (error.status === 409) lane.state = 'running';
        if (error.status === 422 || error.status === 403) lane.state = 'unavailable';
      } finally {
        if (sending.get(key) === run) sending.delete(key);
        if (isViewing(pair)) renderResults(pair);
        else if (visible() && current?.id === pair.id && !sending.has(turnKey(pair, otherSide(side)))) {
          readPair(pair.id);
        }
      }
    }

    const otherSide = side => side === 'left' ? 'right' : 'left';

    function startReady(pair) {
      for (const side of lanes) {
        if (pair[side].state === 'ready') ask(pair, side);
      }
    }

    form.addEventListener('submit', async event => {
      event.preventDefault();
      validateInput();
      if (submit.disabled || view !== 'new' || !visible()) return;
      const snapshot = {question: question.value.trim(), left: drafts.left, right: drafts.right};
      const key = JSON.stringify([snapshot.question, snapshot.left, snapshot.right]);
      const id = creationKeys.get(key) || newID();
      creationKeys.set(key, id);
      const mark = ++sequence;
      creating = true;
      renderLayout();
      status.textContent = '正在保存本次问题与两个版本…';
      try {
        const result = validatePair(await request(api, {method: 'POST', data: {...snapshot, id}}), id);
        if (!visible() || mark !== sequence) return;
        if (result.question !== snapshot.question || result.left.edition !== snapshot.left || result.right.edition !== snapshot.right) {
          throw new Error('本次问题与已保存记录不一致。');
        }
        creationKeys.delete(key);
        drafts.question = question.value = '';
        showPair(result);
        startReady(result);
      } catch (error) {
        if (!visible() || mark !== sequence) return;
        status.textContent = error.status === 422 || error.status === 409 ? error.message :
          '暂时无法确认记录是否创建。可以用原问题重试，或查看对照记录。';
      } finally {
        creating = false;
        if (visible() && view === 'new') {
          renderLayout();
          validateInput();
        }
        if (visible() && view === 'result') start.disabled = history.disabled = false;
      }
    });

    async function readPair(id) {
      if (!visible() || !idPattern.test(id)) return;
      const mark = ++sequence;
      listSequence++;
      reading = false;
      view = 'result';
      const original = current?.id === id ? current : null;
      current = original;
      renderLayout();
      if (!original) output.replaceChildren();
      status.textContent = '正在核对两个版本的回答…';
      try {
        const result = validatePair(await request(api + '/' + id), id);
        if (mark !== sequence || !visible()) return;
        for (const side of lanes) {
          if (original?.[side].state === 'saved' && result[side].state !== 'saved') {
            result[side] = original[side];
          }
        }
        showPair(result);
      } catch (error) {
        if (mark !== sequence || !visible()) return;
        status.textContent = error.status === 404 ? '这条对照记录已不可用。' : '核对失败，可以重新读取。';
        if (error.status !== 404) {
          status.append(control('重试核对', () => readPair(id), 'retry-read'));
        }
      }
    }

    function showPair(pair) {
      if (current?.id !== pair.id) mode = 'answers';
      current = pair;
      view = 'result';
      renderLayout();
      renderResults(pair);
      body.scrollTop = 0;
      heading.focus();
    }

    function reviseQuestion(pair) {
      if (!isViewing(pair) || creating) return;
      if (drafts.question.trim() && drafts.question !== pair.question && !root.confirm('用这次的问题替换已有的对照草稿？')) return;
      drafts.question = pair.question;
      question.value = drafts.question;
      drafts.product = '';
      drafts.left = pair.left.edition;
      drafts.right = pair.right.edition;
      changeView('new');
      question.focus();
    }

    function openFollowUp(pair, side, button) {
      if (!isViewing(pair)) return;
      const lane = pair[side];
      if (!canNavigate()) {
        status.textContent = '当前会话仍在处理，请稍后再返回原会话。';
        return;
      }
      const error = openTurn(pair, lane);
      if (error) {
        status.textContent = error;
        button.focus();
        return;
      }
      hide(false);
    }

    function sourceControl(source, prefix = '') {
      const title = prefix + (source.title || '查看来源');
      const action = control(title, () => {
        if (visible()) openSource(source, action);
      }, 'source');
      return action;
    }

    function renderLane(pair, side) {
      const lane = pair[side];
      const section = el('section', '', 'compare-lane');
      section.dataset.compareSide = side;
      const label = el('h3', names[side] + ' · ' + lane.label);
      label.tabIndex = -1;
      section.append(label);
      const writing = sending.has(turnKey(pair, side));
      if (writing) {
        section.append(el('p', '正在询问此版本…', 'ticket-note'));
        return section;
      }
      if (lane.state !== 'saved') {
        const text = lane.error || {
          unavailable: '当前版本已不在服务期内。',
          running: '服务仍在处理，请稍后核对。',
          ready: '尚未记录回答。',
        }[lane.state];
        section.append(el('p', text, 'ticket-note'));
        if (lane.uncertain || lane.state === 'running') {
          section.append(control('核对保存状态', () => readPair(pair.id), 'check'));
        } else if (lane.state === 'ready') {
          section.append(control('只问这个版本', () => ask(pair, side), 'ask', true));
        }
        return section;
      }
      const answer = lane.answer;
      const sources = sourceMap(lane);
      const badge = !answer.edition_id ? '回答未确认适用版本' :
        sources.size ? '有 ' + sources.size + ' 份可核对来源' : '这份回答没有引用资料';
      section.append(el('p', badge, 'ticket-note'), el('div', answer.reply, 'comparison-copy'));
      const links = el('div', '', 'ticket-toolbar');
      for (const source of sources.values()) links.append(sourceControl(source));
      section.append(links);
      const jump = control('回到这个版本继续问', () => openFollowUp(pair, side, jump), 'continue', true);
      section.append(jump);
      return section;
    }

    function renderEvidence(pair) {
      const container = el('section', '', 'comparison-evidence');
      const grouped = compareSources(pair);
      const labels = {common: '两边都引用', left: '仅版本 A 引用', right: '仅版本 B 引用'};
      for (const [key, sources] of Object.entries(grouped)) {
        if (!sources.length) continue;
        const section = el('section');
        section.append(el('h3', labels[key]));
        const actions = el('div', '', 'ticket-toolbar');
        for (const source of sources) actions.append(sourceControl(source));
        section.append(actions);
        container.append(section);
      }
      if (!container.children.length) container.append(el('p', '这次对照里没有可核对的引用。'));
      else container.append(el('p', '按资料编号归组。相同标题可能对应不同的资料。', 'ticket-note'));
      return container;
    }

    function renderDifference(pair) {
      const region = el('section', '', 'comparison-differences');
      const aligned = alignReplies(pair.left.answer.reply, pair.right.answer.reply);
      if (!aligned) {
        region.append(el('p', '回答较长，请切换到完整回答逐段查看。'));
        return region;
      }
      const changes = aligned.filter(block => !block.same);
      if (!changes.length) {
        region.append(el('p', '忽略行首尾空白和空行后，两份回答逐行一致。'));
        return region;
      }
      region.append(el('p', '以下按原文行序对照文字变化。不同表述可以有相同含义。', 'ticket-note'));
      for (const block of aligned) {
        if (block.same) {
          const summary = el('details', '', 'comparison-common');
          summary.append(el('summary', '相同内容 · ' + block.left.length + ' 行'),
            el('div', block.left.join('\n'), 'comparison-copy'));
          region.append(summary);
          continue;
        }
        const columns = el('div', '', 'comparison-columns');
        for (const key of lanes) {
          const side = el('section', '', 'compare-lane');
          side.append(el('h4', names[key] + ' · ' + pair[key].label),
            el('div', block[key].length ? block[key].join('\n') : '此处没有对应文字。', 'comparison-copy'));
          columns.append(side);
        }
        region.append(columns);
      }
      return region;
    }

    function renderResults(pair) {
      if (!isViewing(pair)) return;
      const both = lanes.every(side => pair[side].state === 'saved');
      const sendingAny = lanes.some(side => sending.has(turnKey(pair, side)));
      const verified = both && lanes.every(side => pair[side].answer.edition_id === pair[side].edition);
      if (!both || (!verified && mode === 'diff')) mode = 'answers';
      status.textContent = sendingAny ? '正在分别读取回答。已保存的一侧可以先查看。' : describePair(pair);
      const title = el('h3', pair.product + ' · ' + pair.left.label + ' / ' + pair.right.label);
      const question = el('p', pair.question, 'comparison-question');
      const tools = el('div', '', 'ticket-toolbar comparison-tools');
      const refresh = control('核对进度', () => readPair(pair.id), 'refresh');
      refresh.disabled = sendingAny;
      const revise = control('修改问题再对照', () => reviseQuestion(pair), 'revise');
      revise.disabled = sendingAny;
      tools.append(refresh, revise);
      if (both) {
        const views = [['answers', '完整回答'], ['sources', '并排核对来源']];
        if (verified) views.push(['diff', '逐行核对']);
        for (const [value, label] of views) {
          const action = control(label, () => {
            if (!isViewing(pair)) return;
            mode = value;
            renderResults(pair);
            toolsNextFocus(value);
          }, value);
          action.setAttribute('aria-pressed', String(value === mode));
          tools.append(action);
        }
      }
      const content = el('div');
      if (mode === 'diff') content.append(renderDifference(pair));
      else if (mode === 'sources') content.append(renderEvidence(pair));
      else {
        const columns = el('div', '', 'comparison-columns');
        columns.append(renderLane(pair, 'left'), renderLane(pair, 'right'));
        content.append(columns);
      }
      output.replaceChildren(title, question, tools, content);
    }

    function toolsNextFocus(mode) {
      output.querySelector('[data-compare-action="' + mode + '"]')?.focus();
    }

    return {
      open,
      close: () => hide(false),
    };
  }

  root.createEditionComparison = createEditionComparison;
  if (typeof module !== 'undefined' && module.exports) {
    module.exports = {editionGroups, compareSources, alignReplies, validatePair, describePair};
  }
})(globalThis);
