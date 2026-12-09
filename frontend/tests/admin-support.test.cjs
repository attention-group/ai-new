const {test} = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const root = path.join(__dirname, '..');
const base = '/api/knowledge/support';
const json = (value, status = 200) => new Response(JSON.stringify(value), {status});
const settle = async () => {
  for (let i = 0; i < 6; i++) await new Promise(setImmediate);
};

class Element {
  constructor(tag, hidden = false) {
    this.tag = tag;
    this.hidden = hidden;
    this.children = [];
    this.handlers = {};
    this.attributes = {};
    this.value = '';
    this.checked = false;
    this.disabled = false;
    this.classList = {toggle() {}};
    this.text = '';
  }
  append(...children) { this.children.push(...children); }
  appendChild(child) { this.append(child); return child; }
  replaceChildren(...children) { this.children = children; this.text = ''; }
  get textContent() { return this.text + this.children.map(c => c.textContent).join(''); }
  set textContent(text) { this.replaceChildren(); this.text = String(text); }
  set innerHTML(html) { this.replaceChildren(); this.text = html; }
  setAttribute(name, value) { this.attributes[name] = value; }
  addEventListener(event, handler) { (this.handlers[event] ||= []).push(handler); }
  async emit(event) {
    if (event === 'click' && this.disabled) return;
    for (const handler of this.handlers[event] || []) await handler({preventDefault() {}});
    await settle();
  }
  all(tag) { return this.children.flatMap(c => [...(c.tag === tag ? [c] : []), ...c.all(tag)]); }
  focus() {}
}

function page({role = 'admin', handle = () => null} = {}) {
  const html = fs.readFileSync(path.join(root, 'admin.html'), 'utf8');
  const elements = {};
  const collect = markup => {
    const ids = [];
    for (const match of markup.matchAll(/<([\w-]+)\b[^>]*\bid="([^"]+)"[^>]*>/g)) {
      elements[match[2]] = new Element(match[1], /\bhidden\b/.test(match[0]));
      ids.push(match[2]);
    }
    return ids;
  };
  collect(html);
  const detail = elements.detailPane;
  let detailIds = [];
  Object.defineProperty(detail, 'innerHTML', {set(value) {
    this.text = value;
    for (const id of detailIds) delete elements[id];
    detailIds = collect(value);
  }});
  const calls = [];
  const location = {};
  const context = vm.createContext({
    console, URLSearchParams, AbortSignal,
    window: {location, confirm: () => true},
    localStorage: {getItem: k => k === 'token' ? 'test-token' : null, removeItem() {}},
    document: {getElementById: id => elements[id] || null, createElement: tag => new Element(tag)},
    fetch: async (url, options) => {
      calls.push({url, ...options});
      const custom = await handle(url, options);
      if (custom) return custom;
      if (url === '/api/me') return json({user: {role, name:'客服'}});
      if (url === '/api/admin/product-catalog') return json({products:[{id:'csv',name:'CSV 工具'}],
        editions:[{id:'csv-pro',product_id:'csv',name:'专业版'}]});
      const ticket = {id:'T001', status:'resolved', description:'原工单', user_name:'客户', created_at:1};
      if (url.startsWith('/api/tickets?')) return json({tickets:[ticket],total:1,page:1,pages:1});
      if (url === '/api/tickets/T001') return json({ticket});
      if (url === '/api/tickets/stats') return json({stats:{status_counts:{}}});
      if (url.startsWith(base + '/feedback')) return json({
        items: [{message_id:'a1', action:'unhelpful', reason:'wrong_answer', comment:'<b>导出失败</b>', question:'CSV 怎么导出？', reply:'检查权限。', updated_at:1, sources:[{title:'导出手册'}]}],
        total: 1, metrics: {eligible_answers: 4, rated_answers: 2, helpful_answers: 1, unhelpful_answers: 1, feedback_rate: 0.5, satisfaction_rate: 0.5, handoffs: 1},
      });
      if (url.startsWith(base + '/drafts?')) return json({items:[], total:0});
      throw new Error('Unexpected URL ' + url);
    },
  });
  for (const [, src, inline] of html.matchAll(/<script(?: src="\/assets\/([^"]+)")?>([\s\S]*?)<\/script>/g)) {
    vm.runInContext(src ? fs.readFileSync(path.join(root, src), 'utf8') : inline, context, {filename:src || 'admin-inline.js'});
  }
  return {elements, calls, location};
}

test('admin sees feedback reasons, original question and scoped metrics', async () => {
  const {elements:e, calls} = page();
  await settle();
  await e.feedbackNav.emit('click');
  assert.equal(e.feedbackView.hidden, false);
  assert.equal(e.ticketsView.hidden, true);
  assert.match(e.feedbackRows.textContent, /答错了/);
  assert.match(e.feedbackRows.textContent, /CSV 怎么导出/);
  assert.match(e.feedbackRows.textContent, /<b>导出失败<\/b>/);
  assert.match(e.feedbackMetrics.textContent, /50%/);
  e.feedbackAction.value = 'unhelpful';
  await e.feedbackAction.emit('change');
  const call = calls.at(-1);
  assert.equal(new URLSearchParams(call.url.split('?')[1]).get('action'), 'unhelpful');
  assert.equal(call.headers.Authorization, 'Bearer test-token');
});

test('resolved ticket opens a draft, publish requires saved consent, and withdrawal can be verified', async () => {
  const draft = {id:'D1', ticket_id:'T001', status:'draft', title:'', content:'', source:'', revision:1, edition_ids:['csv-pro']};
  let saved = draft;
  const {elements:e, calls} = page({handle: (url, options) => {
    if (url === base + '/drafts' && options.method === 'POST') return json({draft:saved});
    if (url.startsWith(base + '/drafts?')) return json({items:[saved], total:1});
    if (url === base + '/drafts/D1' && options.method === 'PUT') {
      saved = {...saved, ...JSON.parse(options.body), revision:2};
      return json({draft:saved});
    }
    if (url === base + '/drafts/D1/publish') {
      saved = {...saved, status:'published', revision:3, knowledge_id:'K1'};
      return json({draft:saved});
    }
    if (url === base + '/drafts/D1/withdraw') {
      saved = {...saved, status:'withdrawn', revision:4};
      return json({draft:saved});
    }
    if (url === base + '/drafts/D1/verify') return json({matched:saved.status === 'published', items:[], knowledge_id:'K1'});
    return null;
  }});
  await settle();
  await e.draftTicketBtn.emit('click');
  assert.equal(e.draftView.hidden, false);
  assert.equal(e.draftEditions.children[0].selected, true);
  assert.deepEqual(JSON.parse(calls.find(c => c.url === base + '/drafts').body), {ticket_id:'T001'});
  e.draftTitle.value = 'CSV 导出';
  e.draftContent.value = '在设置中开启权限。';
  e.draftSource.value = '产品手册 v2';
  e.draftEditions.children[0].selected = true;
  await e.draftForm.emit('input');
  await e.publishDraft.emit('click');
  assert.equal(calls.some(c => c.url.endsWith('/publish')), false);
  await e.draftForm.emit('submit');
  await e.publishDraft.emit('click');
  assert.equal(calls.some(c => c.url.endsWith('/publish')), false);
  e.publishReviewed.checked = true;
  await e.publishReviewed.emit('change');
  await e.publishDraft.emit('click');
  assert.deepEqual(JSON.parse(calls.find(c => c.url.endsWith('/publish')).body), {revision:2});
  e.verifyQuery.value = '如何导出 CSV？';
  await e.verifyDraftForm.emit('submit');
  assert.deepEqual(JSON.parse(calls.find(c => c.url.endsWith('/verify')).body), {query:'如何导出 CSV？', revision:3, edition_id:'csv-pro'});
  assert.match(e.verifyStatus.textContent, /命中/);
  await e.withdrawDraft.emit('click');
  assert.match(e.draftState.textContent, /已下架/);
  await e.verifyDraftForm.emit('submit');
  assert.match(e.verifyStatus.textContent, /未命中/);
});

test('a published solution can be revised with the existing editor and reviewed before replacement', async () => {
  let draft = {id:'D1', ticket_id:'T001', status:'published', title:'CSV 导出', content:'旧导出面板', source:'手册', revision:3,
    knowledge_id:'K1', edition_ids:['csv-pro']};
  const {elements:e, calls} = page({handle(url, options) {
    if (url === base + '/drafts') return json({draft});
    if (url === base + '/drafts/D1/revise') {
      draft = {...draft, status:'draft', revision:4};
      return json({draft});
    }
    if (url === base + '/drafts/D1' && options.method === 'PUT') {
      draft = {...draft, ...JSON.parse(options.body), revision:5};
      return json({draft});
    }
    if (url === base + '/drafts/D1/verify') return json({
      preview:true, matched:true, items:[{title:'CSV 导出'}], reply:'《CSV 导出》\n核对目标目录的写入权限。',
    });
    if (url === base + '/drafts/D1/publish') {
      draft = {...draft, status:'published', revision:6, knowledge_id:'K2'};
      return json({draft});
    }
    return null;
  }});
  await settle();
  await e.draftTicketBtn.emit('click');
  assert.equal(e.reviseDraft.hidden, false);
  assert.equal(e.draftFields.disabled, true);
  await e.reviseDraft.emit('click');
  assert.deepEqual(JSON.parse(calls.find(call => call.url.endsWith('/revise')).body), {revision:3});
  assert.equal(e.reviseDraft.hidden, true);
  assert.equal(e.draftLiveNotice.hidden, false);
  assert.equal(e.draftContent.value, '旧导出面板');
  e.draftContent.value = '改用导出向导';
  e.draftEditions.children[0].selected = true;
  await e.draftForm.emit('input');
  await e.draftForm.emit('submit');
  e.verifyQuery.value = '如何导出 CSV？';
  await e.verifyDraftForm.emit('submit');
  assert.match(e.verifyStatus.textContent, /预览检索已命中/);
  assert.equal(e.verifyAnswer.hidden, false);
  assert.equal(e.verifyReply.textContent, '《CSV 导出》\n核对目标目录的写入权限。');
  assert.equal(e.verifyItems.textContent, '');
  await e.publishDraft.emit('click');
  assert.equal(calls.some(call => call.url.endsWith('/publish')), false);
  e.publishReviewed.checked = true;
  await e.publishReviewed.emit('change');
  await e.publishDraft.emit('click');
  assert.deepEqual(JSON.parse(calls.find(call => call.url.endsWith('/publish')).body), {revision:5});
  assert.equal(e.draftLiveNotice.hidden, true);
  assert.match(e.draftState.textContent, /已发布/);
  assert.equal(e.draftContent.value, '改用导出向导');
});

test('non-admin identity never loads tickets or review data', async () => {
  const {elements:e, calls, location} = page({role:'customer'});
  await settle();
  await e.feedbackNav.emit('click');
  assert.equal(location.href, '/');
  assert.deepEqual(calls.map(c => c.url), ['/api/me']);
});

test('after a save conflict, an editor can review or explicitly replace unsaved changes', async () => {
  const draft = {id:'D1', ticket_id:'T001', status:'draft', title:'原解法', content:'原正文', source:'手册', revision:1};
  let latest = draft;
  const {elements:e} = page({handle: (url, options) => {
    if (url === base + '/drafts' && options.method === 'POST') return json({draft});
    if (url.startsWith(base + '/drafts?')) return json({items:[latest], total:1});
    if (url === base + '/drafts/D1') {
      latest = {...draft, title:'其他管理员的新标题', revision:2};
      return json({detail:'草稿版本已变更'}, 409);
    }
    return null;
  }});
  await settle();
  await e.draftTicketBtn.emit('click');
  e.draftTitle.value = '我尚未保存的标题';
  await e.draftForm.emit('input');
  await e.draftForm.emit('submit');
  assert.equal(e.draftTitle.value, '我尚未保存的标题');
  assert.match(e.draftStatus.textContent, /草稿版本已变更/);
  await e.draftRows.all('button')[0].emit('click');
  assert.equal(e.draftTitle.value, '其他管理员的新标题');
});
test('lost publish response reconciles the draft by ID even when it is absent from the list', async () => {
  const draft = {id:'D1',ticket_id:'T001',status:'draft',title:'权限',content:'检查权限',source:'手册',revision:2};
  let status = 'draft';
  let attempts = 0;
  const {elements:e, calls} = page({handle: (url, options) => {
    if (url === base + '/drafts') return json({draft});
    if (url.startsWith(base + '/drafts?')) return json({items:[],total:0});
    if (url === base + '/drafts/D1') return json({draft:{...draft,status}});
    if (url === base + '/drafts/D1/publish') {
      assert.equal(JSON.parse(options.body).revision, 2);
      if (++attempts === 1) {
        status = 'publishing';
        return json({detail:'发布请求超时'}, 504);
      }
      return json({draft:{...draft,status:'published',revision:3,knowledge_id:'D1'}});
    }
    return null;
  }});
  await settle();
  await e.draftTicketBtn.emit('click');
  e.publishReviewed.checked = true;
  await e.publishReviewed.emit('change');
  await e.publishDraft.emit('click');
  assert.ok(calls.some(call => call.url === base + '/drafts/D1' && call.method === 'GET'));
  assert.match(e.draftState.textContent, /发布处理中/);
  assert.equal(e.draftFields.disabled, true);
  assert.equal(e.publishDraft.textContent, '继续发布');
  e.publishReviewed.checked = true;
  await e.publishReviewed.emit('change');
  await e.publishDraft.emit('click');
  assert.match(e.draftState.textContent, /已发布/);
});

test('changing a verification query clears the result and discards the previous pending response', async () => {
  const draft = {id:'D1',ticket_id:'T001',status:'draft',title:'权限',content:'检查权限',source:'手册',revision:2};
  let release;
  const {elements:e} = page({handle: url => {
    if (url === base + '/drafts') return json({draft});
    if (url === base + '/drafts/D1/verify') return new Promise(resolve => { release = resolve; });
    return null;
  }});
  await settle();
  await e.draftTicketBtn.emit('click');
  e.verifyQuery.value = '旧问题';
  const verify = e.verifyDraftForm.emit('submit');
  await settle();
  assert.match(e.verifyStatus.textContent, /正在检索/);
  e.verifyQuery.value = '新问题';
  await e.verifyQuery.emit('input');
  release(json({preview:true,matched:true,items:[{title:'旧结果'}],reply:'旧回答'}));
  await verify;
  assert.equal(e.verifyStatus.textContent, '');
  assert.equal(e.verifyItems.textContent, '');
  assert.equal(e.verifyReply.textContent, '');
  assert.equal(e.verifyAnswer.hidden, true);
});

test('staff queue combines filters and pagination and displays customer messages separately', async () => {
  const ticket = {
    id:'T2', status:'open', description:'导出问题', user_name:'林女士', created_at:1,
    replies:[{replier:'林女士', source:'customer', content:'发生在 <PDF> 导出时', at:2}],
  };
  const {elements:e, calls} = page({handle: url => {
    if (url.startsWith('/api/tickets?')) {
      const query = new URLSearchParams(url.split('?')[1]);
      const page = Number(query.get('page'));
      return json({tickets:[ticket], page, total:24, pages:2, has_more:page===1});
    }
    if (url === '/api/tickets/T2') return json({ticket});
    if (url === '/api/tickets/stats') return json({stats:{status_counts:{open:11,transferred_human:3}}});
  }});
  await settle();
  assert.match(e.queuePage.textContent, /1 \/ 2/);
  assert.match(e.ticketList.textContent, /客户留言/);
  assert.match(e.detailPane.textContent, /客户 · 林女士/);
  assert.match(e.detailPane.textContent, /&lt;PDF&gt;/);
  assert.equal(e.openCount.textContent, '14');
  await e.queueNext.emit('click');
  assert.match(e.queuePage.textContent, /2 \/ 2/);
  e.queueStatus.value = 'open,transferred_human';
  await e.queueStatus.emit('change');
  assert.match(e.queuePage.textContent, /1 \/ 2/);
  const last = calls.filter(call => call.url.startsWith('/api/tickets?')).at(-1);
  const filters = new URLSearchParams(last.url.split('?')[1]);
  assert.equal(filters.get('order'), 'customer_reply_desc');
  assert.equal(filters.get('status'), 'open,transferred_human');
  assert.equal(filters.get('page'), '1');
});

test('staff can request the waiting queue from page one and read waiting time', async () => {
  const ticket = {id:'T2', status:'open', user_name:'客户', created_at:1, waiting_since:Date.now() / 1000 - 600};
  const {elements:e, calls} = page({handle: url => {
    if (url.startsWith('/api/tickets?')) return json({tickets:[ticket], page:1, total:1, pages:1});
    if (url === '/api/tickets/T2') return json({ticket});
  }});
  await settle();
  e.queueStatus.value = 'open';
  e.queueAwaiting.checked = true;
  await e.queueAwaiting.emit('change');
  const url = new URL(calls.filter(call => call.url.startsWith('/api/tickets?')).at(-1).url, 'https://test.invalid');
  assert.equal(url.searchParams.get('awaiting_reply'), '1');
  assert.equal(url.searchParams.get('status'), 'open');
  assert.equal(url.searchParams.get('page'), '1');
  assert.match(e.ticketList.textContent, /等待 10 分钟/);
});

test('staff see the linked edition after opening and updating a ticket', async () => {
  const ticket = {id:'T001', status:'open', description:'导出失败', user_name:'客户', created_at:1};
  const handoff_edition = {id:'csv-pro', product:'CSV <工具>', name:'专业版'};
  const {elements:e} = page({handle(url) {
    if (url === '/api/tickets/T001') return json({
      ticket:{...ticket, handoff_edition},
    });
    if (url === '/api/tickets/status') {
      ticket.status = 'in_progress';
      return json({ticket});
    }
  }});
  await settle();
  assert.match(e.detailPane.textContent, /转人工时的版本.*CSV &lt;工具&gt; · 专业版/);
  await e.startTicketBtn.emit('click');
  assert.match(e.detailPane.textContent, /转人工时的版本.*CSV &lt;工具&gt; · 专业版/);
});

for (const success of [true, false]) test('updating a queue snapshot restores the linked edition even when save ' + (success ? 'succeeds' : 'fails'), async () => {
  const ticket = {id:'T001', status:'open', description:'导出失败', user_name:'客户', created_at:1};
  const handoff_edition = {id:'csv-pro', product:'CSV 工具', name:'专业版'};
  let releaseDetail;
  let completeUpdate;
  const {elements:e, calls} = page({handle(url) {
    if (url.startsWith('/api/tickets?')) return json({tickets:[ticket], total:1, page:1, pages:1});
    if (url === '/api/tickets/T001') {
      if (releaseDetail) return json({ticket:{...ticket, handoff_edition}});
      return new Promise(resolve => { releaseDetail = () => resolve(json({ticket:{...ticket, handoff_edition}})); });
    }
    if (url === '/api/tickets/status') return new Promise(resolve => {
      completeUpdate = () => {
        if (success) ticket.status = 'in_progress';
        resolve(success ? json({ticket}) : json({detail:'保存失败'}, 500));
      };
    });
  }});
  await settle();
  const saved = e.startTicketBtn.emit('click');
  await settle();
  releaseDetail();
  await settle();
  completeUpdate();
  await saved;
  assert.equal(calls.filter(call => call.url === '/api/tickets/T001').length, 2);
  assert.match(e.detailPane.textContent, /转人工时的版本.*CSV 工具 · 专业版/);
  if (!success) assert.match(e.ticketActionStatus.textContent, /保存失败/);
});

for (const outcome of ['committed', 'conflict']) {
  test('draft save reconciles lost response and preserves conflicting input: ' + outcome, async () => {
    let saved = {id:'D1', ticket_id:'T001', status:'draft', title:'旧标题', content:'旧操作', source:'手册', revision:1, edition_ids:['csv-pro']};
    const {elements:e, calls} = page({handle: (url, options) => {
      if (url === base + '/drafts' && options.method === 'POST') return json({draft:saved});
      if (url.startsWith(base + '/drafts?')) return json({items:[saved], total:1});
      if (url === base + '/drafts/D1' && options.method === 'PUT') {
        const data = JSON.parse(options.body);
        saved = {...saved, ...data, revision:2};
        if (outcome === 'conflict') saved.edition_ids = [];
        throw new TypeError('连接中断');
      }
      if (url === base + '/drafts/D1') return json({draft:saved});
      return null;
    }});
    await settle();
    await e.draftTicketBtn.emit('click');
    e.draftContent.value = '在设置中启用导出权限。';
    await e.draftForm.emit('input');
    await e.draftForm.emit('submit');
    assert.equal(e.draftContent.value, '在设置中启用导出权限。');
    assert.equal(e.draftEditions.children[0].selected, true);
    assert.equal(e.publishReviewed.checked, false);
    assert.equal(calls.filter(c => c.url === base + '/drafts/D1' && c.method === 'PUT').length, 1);
    assert.equal(calls.filter(c => c.url === base + '/drafts/D1' && c.method === 'GET').length, 1);
    if (outcome === 'committed') {
      assert.match(e.draftState.textContent, /第 2 版/);
      assert.match(e.draftStatus.textContent, /草稿已保存/);
      assert.equal(e.saveDraft.disabled, true);
      assert.equal(e.verifyDraft.disabled, false);
    } else {
      assert.match(e.draftState.textContent, /第 1 版/);
      assert.match(e.draftStatus.textContent, /草稿版本已变化/);
      assert.equal(e.saveDraft.disabled, false);
      assert.equal(e.verifyDraft.disabled, true);
    }
  });
}
