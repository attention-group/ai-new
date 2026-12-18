'use strict';
const {test} = require('node:test');
const assert = require('node:assert/strict');
const {createChatHistoryWorkspace} = require('../chat-history-workspace.js');

class Element {
  constructor(tag, document) {
    this.tagName = tag;
    this.ownerDocument = document;
    this.children = [];
    this.attributes = new Map();
    this.listeners = new Map();
    this.value = '';
    this.hidden = false;
    this.disabled = false;
    this.className = '';
    this.text = '';
  }

  set textContent(value) { this.text = String(value); this.children = []; }
  get textContent() { return this.text + this.children.map(child => child.textContent ?? child).join(''); }
  append(...children) { this.children.push(...children); }
  replaceChildren(...children) { this.children = children; this.text = ''; }
  setAttribute(name, value) { this.attributes.set(name, String(value)); }
  getAttribute(name) { return this.attributes.get(name) ?? null; }
  contains(element) { return Boolean(this.find(node => node === element)); }
  focus() { this.ownerDocument.activeElement = this; }
  addEventListener(name, listener) { this.listeners.set(name, listener); }
  async emit(name) {
    if (this.disabled && name === 'click') return;
    await this.listeners.get(name)?.({preventDefault() {}});
  }
  showModal() { this.open = true; }
  close() { this.open = false; }
  find(predicate) {
    if (predicate(this)) return this;
    for (const child of this.children) {
      const match = child.find?.(predicate);
      if (match) return match;
    }
  }
}

const answer = {
  conversation_id: 'c1', conversation_title: '导出排查', message_id: 'a1', role: 'assistant',
  snippet: 'E201：核对目录权限', at: 1760000000,
};

const context = {
  conversation_id: 'c1', conversation_title: '导出排查', message_id: 'a1',
  messages: [
    {id: 'q1', role: 'user', content: '出现 E201'},
    {id: 'a1', role: 'assistant', content: '<b>核对目录权限</b>',
      sources: [{id: 'kb-1', title: '导出手册'}]},
  ],
};

function setup(handler, editionLabel) {
  const document = {createElement: tag => new Element(tag, document)};
  const dialog = document.createElement('dialog');
  const opener = document.createElement('button');
  const requests = [];
  const messages = [];
  const sources = [];
  let active = true;
  const workspace = createChatHistoryWorkspace({
    dialog,
    request: async (path, options) => {
      requests.push({path, ...options});
      return handler(path, options);
    },
    openMessage: (...args) => messages.push(args),
    openSource: (...args) => sources.push(args),
    isActive: () => active,
    editionLabel,
  });
  const byID = id => dialog.find(node => node.id === id);
  const button = text => dialog.find(node => node.tagName === 'button' && node.textContent === text);
  return {dialog, document, opener, requests, messages, sources, workspace, byID, button,
    deactivate: () => { active = false; }};
}

test('searched results preview nearby messages and sources, then return to the original turn', async () => {
  const ui = setup(path => {
    if (path === '/api/conversation/search') return {items: [answer], next_cursor: ''};
    if (path.startsWith('/api/conversation/context?')) return context;
    if (path === '/api/conversation/saved/a1') return {item: null};
    assert.fail(path);
  });
  ui.workspace.open(ui.opener);
  assert.equal(ui.dialog.getAttribute('aria-labelledby'), 'historyWorkspaceTitle');
  assert.equal(ui.document.activeElement.id, 'historyQuery');
  ui.byID('historyQuery').value = 'E201';
  ui.byID('historyRole').value = 'assistant';
  await ui.byID('historySearchForm').emit('submit');
  assert.deepEqual(ui.requests[0].data, {query: 'E201', role: 'assistant'});
  await ui.button('预览上下文').emit('click');
  assert.equal(ui.requests[1].path, '/api/conversation/context?conversation_id=c1&message_id=a1');
  assert.match(ui.byID('historyContext').textContent, /<b>核对目录权限<\/b>/);
  const source = ui.button('导出手册');
  await source.emit('click');
  assert.deepEqual(ui.sources, [[{id: 'kb-1', title: '导出手册'}, source]]);
  assert.equal(ui.dialog.open, true);
  await ui.byID('historyJump').emit('click');
  assert.deepEqual(ui.messages, [['c1', 'a1', '导出排查']]);
  assert.equal(ui.dialog.open, false);
  assert.notEqual(ui.document.activeElement, ui.opener);
});

test('loading more uses the submitted filters and ignores a late response after switching views', async () => {
  const delayed = {};
  const ui = setup((path, options) => {
    if (path === '/api/conversation/saved') return {items: [], next_cursor: ''};
    if (options.data.cursor) return new Promise(resolve => { delayed.resolve = resolve; });
    return {items: [answer], next_cursor: 'next-A'};
  });
  ui.workspace.open(ui.opener);
  ui.byID('historyQuery').value = 'E201';
  await ui.byID('historySearchForm').emit('submit');
  ui.byID('historyQuery').value = '尚未提交的新查询';
  const more = ui.byID('historyMore').emit('click');
  assert.deepEqual(ui.requests[1].data, {query: 'E201', role: 'all', cursor: 'next-A'});
  await ui.byID('historySavedTab').emit('click');
  assert.equal(ui.requests[1].signal.aborted, true);
  delayed.resolve({items: [{...answer, snippet: '过时的分页'}]});
  await more;
  assert.doesNotMatch(ui.byID('historyResults').textContent, /过时的分页/);
  await ui.byID('historyClose').emit('click');
  assert.equal(ui.document.activeElement, ui.opener);
});

test('invalid search length keeps focus on the query and permits correction without requesting the server', async () => {
  const ui = setup(() => ({items: []}));
  ui.workspace.open(ui.opener);
  const query = ui.byID('historyQuery');
  query.value = '搜🔎'.repeat(61);
  await ui.byID('historySearchForm').emit('submit');
  assert.equal(ui.requests.length, 0);
  assert.equal(ui.document.activeElement, query);
  assert.match(ui.byID('historyListStatus').textContent, /120/);
  query.value = '搜🔎'.repeat(60);
  await ui.byID('historySearchForm').emit('submit');
  assert.equal(ui.requests.length, 1);
});

test('history shows the original editions and renders older citation titles without opening them', async () => {
  const edition = '2026-business';
  const ui = setup(path => {
    if (path === '/api/conversation/search') return {items: [{...answer, edition_id: edition}]};
    if (path === '/api/conversation/saved/a1') return {item: null};
    if (path.startsWith('/api/conversation/context?')) return {...context, messages: [
      {...context.messages[0], edition_id: 'archived-edition'},
      {...context.messages[1], edition_id: edition, sources: [{title: '已归档手册'}]},
    ]};
    assert.fail(path);
  }, id => id === edition ? '导出工具 · 专业版' : '');
  ui.workspace.open(ui.opener);
  ui.byID('historyQuery').value = 'E201';
  await ui.byID('historySearchForm').emit('submit');
  assert.match(ui.byID('historyResults').textContent, /导出工具 · 专业版/);
  await ui.button('预览上下文').emit('click');
  assert.match(ui.byID('historyContext').textContent, /版本 archived-edition/);
  assert.match(ui.byID('historyContext').textContent, /导出工具 · 专业版/);
  assert.match(ui.byID('historyContext').textContent, /已归档手册/);
  assert.equal(ui.button('已归档手册'), undefined);
});

test('a preview cancels pagination and preserves the existing row and its focus', async () => {
  const pending = {};
  const ui = setup((path, options) => {
    if (path.startsWith('/api/conversation/context?')) return context;
    if (path === '/api/conversation/saved/a1') return {item: null};
    if (options.data.cursor) return new Promise(resolve => { pending.resolve = resolve; });
    return {items: [answer], next_cursor: 'next-A'};
  });
  ui.workspace.open(ui.opener);
  ui.byID('historyQuery').value = 'E201';
  await ui.byID('historySearchForm').emit('submit');
  const result = ui.button('预览上下文');
  const more = ui.byID('historyMore').emit('click');
  await result.emit('click');
  assert.equal(ui.requests[1].signal.aborted, true);
  await ui.byID('historyBack').emit('click');
  assert.equal(ui.document.activeElement, result);
  assert.equal(ui.byID('historyResults').getAttribute('aria-busy'), 'false');
  assert.equal(ui.byID('historyMore').getAttribute('aria-disabled'), 'false');
  pending.resolve({items: []});
  await more;
  assert.match(ui.byID('historyResults').textContent, /E201/);
});

test('failed list and context reads can be retried in place', async () => {
  let listFailed = false;
  let contextFailed = false;
  const ui = setup(path => {
    if (path === '/api/conversation/saved') {
      if (!listFailed) {
        listFailed = true;
        throw new Error('暂时无法读取保存列表');
      }
      return {items: [{...answer, note: '待核对网络盘'}]};
    }
    if (path.startsWith('/api/conversation/context?')) {
      if (!contextFailed) {
        contextFailed = true;
        throw new Error('暂时无法读取上下文');
      }
      return context;
    }
    if (path === '/api/conversation/saved/a1') return {item: null};
    assert.fail(path);
  });
  ui.workspace.open(ui.opener);
  await ui.byID('historySavedTab').emit('click');
  assert.match(ui.byID('historyListStatus').textContent, /暂时无法读取保存列表/);
  assert.equal(ui.byID('historyListReload').hidden, false);
  await ui.byID('historyListReload').emit('click');
  assert.equal(ui.byID('historyListReload').hidden, true);
  assert.match(ui.byID('historyResults').textContent, /待核对网络盘/);
  await ui.button('预览上下文').emit('click');
  assert.equal(ui.byID('historyJump').disabled, true);
  assert.match(ui.byID('historyContextStatus').textContent, /暂时无法读取上下文/);
  assert.equal(ui.byID('historyContextReload').hidden, false);
  await ui.byID('historyContextReload').emit('click');
  assert.equal(ui.byID('historyContextReload').hidden, true);
  assert.equal(ui.byID('historyJump').disabled, false);
  assert.match(ui.byID('historyContext').textContent, /核对目录权限/);
});

test('editing a saved note keeps failed input and prevents concurrent writes', async () => {
  let failure = true;
  const pending = {};
  const ui = setup((path, options = {}) => {
    if (path.startsWith('/api/conversation/context?')) return context;
    if (path !== '/api/conversation/saved/a1') assert.fail(path);
    if (options.method === 'PUT') {
      if (failure) throw Object.assign(new Error('网络中断'), {status: 503});
      return new Promise(resolve => { pending.resolve = resolve; });
    }
    if (options.method === 'DELETE') return undefined;
    return {item: null};
  });
  await ui.workspace.openAt(ui.opener, answer);
  const note = ui.byID('historyNote');
  note.value = '已确认目录权限，下次检查网络盘';
  await ui.byID('historyNoteForm').emit('submit');
  assert.equal(note.value, '已确认目录权限，下次检查网络盘');
  assert.match(ui.byID('historyContext').textContent, /网络中断/);
  assert.equal(ui.byID('historyRemove').hidden, true);
  failure = false;
  const save = ui.byID('historyNoteForm').emit('submit');
  await ui.byID('historyNoteForm').emit('submit');
  assert.equal(ui.requests.filter(request => request.method === 'PUT').length, 2);
  pending.resolve({item:{...answer, note: note.value, saved_at: 1760000001}});
  await save;
  assert.equal(ui.byID('historyRemove').hidden, false);
  await ui.byID('historyRemove').emit('click');
  assert.equal(ui.requests.filter(request => request.method === 'DELETE').length, 1);
  assert.equal(note.value, '');
  assert.equal(ui.byID('historyRemove').hidden, true);
});

test('a closed context cannot display received messages after account access has ended', async () => {
  const pending = {};
  const ui = setup((path, options) => {
    if (path.startsWith('/api/conversation/context?')) {
      return new Promise(resolve => { pending.resolve = resolve; });
    }
    assert.equal(path, '/api/conversation/saved/a1');
    return {item: null};
  });
  const read = ui.workspace.openAt(ui.opener, answer);
  const call = ui.requests[0];
  ui.deactivate();
  ui.workspace.close();
  assert.equal(call.signal.aborted, true);
  pending.resolve(context);
  await read;
  assert.equal(ui.dialog.open, false);
  assert.doesNotMatch(ui.dialog.textContent, /核对目录权限/);
});
