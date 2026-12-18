const {test} = require('node:test');
const assert = require('node:assert/strict');
const {createChatFork} = require('../chat-fork.js');

const origin = {conversationID: 'origin & /', messageID: 'answer + 1'};
const preview = {
  origin_title: '原会话', question: '选中的问题', answer: '<img src=x>选中的回答',
  edition_id: 'redis-8-4', copied_turns: 3, context_truncated: true, can_create: true,
};
const fork = {id: 'fork', title: '分支会话'};

function node() {
  const listeners = new Map();
  return {
    children: [],
    appendChild(child) { this.children.push(child); },
    replaceChildren(...children) { this.children = children; },
    addEventListener(type, listener) { listeners.set(type, listener); },
    fire(type, event) { return listeners.get(type)?.(event); },
  };
}

function setup(handler, {listBranches = () => ({items: []}), ...options} = {}) {
  const nodes = {};
  const dialog = Object.assign(node(), {
    open: false,
    ownerDocument: {createElement: node},
    querySelector(selector) { return nodes[selector.slice('#chatFork'.length)] ||= node(); },
    showModal() { this.open = true; },
    close() { this.open = false; this.fire('close'); },
  });
  const opener = {isConnected: true, focus() { this.focused = true; }};
  const calls = [];
  const created = [];
  let issued = 0;
  const controller = createChatFork({
    dialog,
    request(path, opts) {
      calls.push({path, ...opts});
      const {searchParams} = new URL(path, 'https://example.com');
      if (searchParams.get('view') === 'branches') return listBranches(searchParams, opts);
      return handler(path, opts);
    },
    onCreated(item, element) { created.push({item, element, open: dialog.open}); },
    editionLabel: id => id === 'redis-8-4' ? 'Redis 8.4' : '',
    isActive: () => true,
    makeRequestID: () => `request-${++issued}`,
    ...options,
  });
  return {dialog, opener, nodes, calls, created, controller,
    open: (point = origin) => controller.open(opener, point),
    selectBranch: index => nodes.BranchList.children[index].children[0].fire('click'),
    confirm: () => nodes.Confirm.fire('click')};
}

function error(status, code) {
  return Object.assign(new Error(code), {status, code});
}

test('opens a read-only preview and creates only on confirmation', async () => {
  const state = setup((_, {method}) => method === 'POST' ? fork : preview);
  await state.open();
  const {Answer, Context, Edition, Origin, Question, Warning} = state.nodes;
  assert.equal(state.calls.length, 2);
  assert.equal(state.calls[0].method, undefined);
  const query = new URL(state.calls[0].path, 'https://example.com');
  assert.equal(query.pathname, '/api/conversation/fork');
  assert.equal(query.searchParams.get('conversation_id'), origin.conversationID);
  assert.equal(query.searchParams.get('message_id'), origin.messageID);
  assert.equal(Origin.textContent, '原会话');
  assert.equal(Edition.textContent, 'Redis 8.4');
  assert.equal(Question.textContent, '选中的问题');
  assert.equal(Answer.textContent, preview.answer);
  assert.match(Context.textContent, /3 轮完整问答.*截止到这条回答/);
  assert.equal(Warning.hidden, false);
  assert.match(Warning.textContent, /截断/);
  await state.confirm();
  assert.deepEqual(state.calls[2].body, {conversation_id: origin.conversationID,
    message_id: origin.messageID, request_id: 'request-1'});
  assert.equal(state.calls[2].path, '/api/conversation/fork');
  assert.deepEqual(state.created, [{item: fork, element: state.opener, open: false}]);
  assert.equal(state.opener.focused, true);
});

test('Escape aborts the preview, restores focus and ignores a late response', async () => {
  let respond;
  const state = setup(() => new Promise(resolve => { respond = resolve; }));
  const loading = state.open();
  let prevented = false;
  state.dialog.fire('cancel', {preventDefault() { prevented = true; }});
  assert.equal(prevented, true);
  assert.equal(state.calls[0].signal.aborted, true);
  assert.equal(state.calls[1].signal.aborted, true);
  assert.equal(state.opener.focused, true);
  assert.equal(state.dialog.open, false);
  respond(preview);
  await loading;
  assert.equal(state.nodes.Preview.hidden, true);
  assert.equal(state.nodes.Branches.hidden, true);
  assert.equal(state.calls.length, 2);
});

test('retries a lost creation response with the same ID after a reopen', async () => {
  let submissions = 0;
  const state = setup((_, {method}) => {
    if (method !== 'POST') return preview;
    if (++submissions === 1) throw new TypeError('connection lost');
    return fork;
  });
  await state.open();
  await state.confirm();
  assert.match(state.nodes.Status.textContent, /结果待确认/);
  state.controller.close();
  await state.open();
  assert.equal(submissions, 1);
  assert.equal(state.nodes.Confirm.textContent, '重试创建');
  await state.confirm();
  const posts = state.calls.filter(call => call.method === 'POST');
  assert.deepEqual(posts.map(call => call.body.request_id), ['request-1', 'request-1']);
  assert.equal(state.created.length, 1);
});

test('pending result survives closing mid-request and an unavailable preview', async () => {
  const requestCache = new Map();
  let respond;
  let oldPosts = 0;
  const old = setup((_, {method}) => {
    if (method !== 'POST') return preview;
    oldPosts++;
    return new Promise(resolve => { respond = resolve; });
  }, {requestCache});
  await old.open();
  const posting = old.confirm();
  assert.equal(old.nodes.Confirm.disabled, true);
  await old.confirm();
  assert.equal(oldPosts, 1);
  old.nodes.Cancel.fire('click');
  assert.equal(old.calls[2].signal.aborted, true);
  respond(fork);
  await posting;
  assert.deepEqual(old.created, []);

  const next = setup((_, {method}) => {
    if (method === 'POST') return fork;
    throw error(403, 'fork_edition_unavailable');
  }, {requestCache, makeRequestID() { assert.fail('must reuse original ID'); }});
  await next.open();
  assert.equal(next.calls.length, 2);
  assert.equal(next.nodes.Confirm.textContent, '重试创建');
  await next.confirm();
  assert.equal(next.calls[2].body.request_id, 'request-1');
  assert.equal(next.created.length, 1);
  assert.equal(requestCache.size, 0);
});

test('pending IDs belong to the matching origin and answer', async () => {
  const requestCache = new Map();
  const state = setup((_, {method}) => {
    if (method === 'POST') throw new TypeError('offline');
    return preview;
  }, {requestCache});
  await state.open();
  await state.confirm();
  await state.open({...origin, messageID: 'another answer'});
  assert.equal(state.nodes.Confirm.textContent, '创建分支');
  await state.confirm();
  assert.deepEqual(state.calls.filter(call => call.method === 'POST').map(call => call.body.request_id),
    ['request-1', 'request-2']);
});

test('preview failure can be retried without submitting a creation request', async () => {
  let reads = 0;
  const state = setup((_, {method}) => {
    assert.equal(method, undefined);
    if (++reads === 1) throw new TypeError('connection lost');
    return {...preview, question: '🙂'.repeat(241), context_truncated: false};
  });
  await state.open();
  assert.equal(state.nodes.Confirm.textContent, '重试预览');
  await state.confirm();
  assert.equal(reads, 2);
  assert.equal(state.nodes.Confirm.textContent, '创建分支');
  assert.equal(state.nodes.Warning.hidden, true);
  assert.equal(state.nodes.Question.textContent, '🙂'.repeat(240) + '…');
});

test('unavailable, missing and unsupported answers cannot create a new fork', async () => {
  const cases = [
    [() => ({...preview, can_create: false}), /版本当前不可咨询/],
    [() => { throw error(403, 'fork_edition_unavailable'); }, /版本当前不可咨询/],
    [() => { throw error(404); }, /找不到原会话或回答/],
    [() => { throw error(409, 'fork_unsupported'); }, /无法作为分支起点/],
  ];
  for (const [handler, message] of cases) {
    const state = setup(handler);
    await state.open();
    assert.equal(state.nodes.Confirm.disabled, true);
    assert.match(state.nodes.Status.textContent, message);
    await state.confirm();
    assert.equal(state.calls.length, 2);
  }
});

test('a definitive creation conflict stops retrying that request ID', async () => {
  const requestCache = new Map();
  const state = setup((_, {method}) => {
    if (method === 'POST') throw error(409, 'fork_request_conflict');
    return preview;
  }, {requestCache});
  await state.open();
  await state.confirm();
  assert.equal(state.nodes.Confirm.disabled, true);
  assert.match(state.nodes.Status.textContent, /冲突/);
  assert.equal(requestCache.size, 0);
  assert.equal(state.dialog.open, true);
});

test('an expired edition still allows opening an existing branch without a POST', async () => {
  const existing = {...fork, origin_conversation_id: origin.conversationID,
    origin_message_id: origin.messageID, copied_turns: 3, edition_id: 'redis-8-4', created_at: 1700000000};
  const state = setup(() => ({...preview, can_create: false}), {
    listBranches(query) {
      assert.equal(query.get('conversation_id'), origin.conversationID);
      assert.equal(query.get('message_id'), origin.messageID);
      assert.equal(query.has('cursor'), false);
      return {items: [existing]};
    },
  });
  await state.open();
  assert.equal(state.nodes.Confirm.disabled, true);
  assert.match(state.nodes.Status.textContent, /版本当前不可咨询/);
  const [choice, meta] = state.nodes.BranchList.children[0].children;
  assert.equal(choice.textContent, existing.title);
  assert.match(meta.textContent, /Redis 8.4.*已复制 3 轮问答/);
  await state.selectBranch(0);
  assert.deepEqual(state.created, [{item: existing, element: state.opener, open: false}]);
  assert.equal(state.opener.focused, true);
  assert.equal(state.calls.length, 2);
});

test('branch pagination retries a failed page independently and appends unique rows', async () => {
  const cursors = [];
  const cursor = 'page + 2 /';
  const state = setup(() => preview, {
    listBranches(query) {
      cursors.push(query.get('cursor'));
      if (cursors.length === 1) return {items: [fork], next_cursor: cursor};
      if (cursors.length === 2) throw new TypeError('network');
      return {items: [fork, {id: 'second', title: '另一个分支'}]};
    },
  });
  await state.open();
  assert.equal(state.nodes.BranchMore.hidden, false);
  await state.nodes.BranchMore.fire('click');
  assert.equal(state.nodes.BranchList.children.length, 1);
  assert.equal(state.nodes.BranchRetry.hidden, false);
  assert.match(state.nodes.BranchStatus.textContent, /加载失败/);
  assert.equal(state.nodes.Status.textContent, '');
  assert.equal(state.nodes.Confirm.disabled, false);
  await state.nodes.BranchRetry.fire('click');
  assert.deepEqual(cursors, [null, cursor, cursor]);
  assert.equal(state.nodes.BranchList.children.length, 2);
  assert.equal(state.nodes.BranchMore.hidden, true);
  assert.equal(state.nodes.BranchRetry.hidden, true);
  await state.selectBranch(1);
  assert.equal(state.created[0].item.id, 'second');
  assert.ok(state.calls.every(call => call.method === undefined));
});

test('a late list response from another origin cannot replace current choices', async () => {
  let respond;
  const next = {...origin, messageID: 'another answer'};
  const other = {id: 'other', origin_message_id: next.messageID};
  const state = setup(() => preview, {
    listBranches(query) {
      if (query.get('message_id') === origin.messageID) return new Promise(resolve => { respond = resolve; });
      return {items: [other]};
    },
  });
  const first = state.open();
  await state.open(next);
  assert.equal(state.calls[1].signal.aborted, true);
  respond({items: [fork]});
  await first;
  assert.equal(state.nodes.BranchList.children.length, 1);
  await state.selectBranch(0);
  assert.equal(state.created[0].item, other);
});

test('a list cannot offer malformed IDs or branches of a different answer', async () => {
  for (const bad of [{id: 123}, {id: ' '}, {id: origin.conversationID},
    {id: 'other', origin_conversation_id: 'different'}, {id: 'other', origin_message_id: 'different'}]) {
    const state = setup(() => preview, {listBranches: () => ({items: [bad]})});
    await state.open();
    assert.equal(state.nodes.BranchList.children.length, 0);
    assert.equal(state.nodes.BranchRetry.hidden, false);
    assert.equal(state.nodes.Confirm.disabled, false);
  }
});
