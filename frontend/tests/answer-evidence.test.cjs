const {test} = require('node:test');
const assert = require('node:assert/strict');
const {createAnswerEvidence} = require('../answer-evidence.js');

class Element {
  constructor(document, tag) {
    this.ownerDocument = document;
    this.tag = tag;
    this.children = [];
    this.attributes = new Map();
    this.events = new Map();
  }

  set innerHTML(value) { throw new Error('User content must be rendered as text'); }
  set textContent(value) { this.children = []; this.text = String(value); }
  get textContent() { return (this.text || '') + this.children.map(child => child.textContent).join(''); }
  appendChild(child) { this.children.push(child); }
  replaceChildren(...children) { this.text = ''; this.children = children; }
  setAttribute(key, value) { this.attributes.set(key, value); }
  getAttribute(key) { return this.attributes.get(key); }
  addEventListener(name, callback) { this.events.set(name, callback); }
  emit(name) { return this.events.get(name)?.(); }
  focus() { this.ownerDocument.activeElement = this; }
  showModal() { this.open = true; }
  close() { this.open = false; this.emit('close'); }

  findAll(predicate) {
    return this.children.flatMap(child => [
      ...(predicate(child) ? [child] : []),
      ...child.findAll(predicate),
    ]);
  }
}

const byClass = (node, name) => node.findAll(child => child.className.split(' ').includes(name));
const byText = (node, label) => node.findAll(child => child.tag === 'button' && child.textContent === label)[0];
const snapshot = (messageID, items) => ({message_id: messageID, edition_id: 'redis-8-4', items});
const sources = [
  {id: 'a', title: '手册 A', kind: 'manual'},
  {id: 'b', title: '手册 B', kind: 'manual'},
  {title: '无法定位的历史来源'},
];

function panel(request, isActive) {
  const document = {
    createElement: tag => new Element(document, tag),
    createRange: () => ({selectNodeContents(element) { this.element = element; }}),
    getSelection: () => ({
      removeAllRanges() { document.selected = undefined; },
      addRange(range) { document.selected = range.element; },
    }),
  };
  const dialog = document.createElement('dialog');
  const opener = document.createElement('button');
  const opened = [];
  const modal = createAnswerEvidence({dialog, request, openSource: (...args) => opened.push(args), isActive});
  return {dialog, document, opener, opened, modal};
}

test('opens the selected citation and copies and reads only the verified source', async test => {
  const excerpt = '<img onerror=anything>\nSET foo bar';
  const inputs = [];
  const matched = {
    ...sources[1], status: 'matched', title: '<b>手册 B</b>', excerpt,
    before: '<em>前文</em>', after: '后文', step_number: 2, line: 15, document_changed: true,
  };
  const {modal, dialog, opener, opened, document} = panel(async (...args) => {
    inputs.push(args);
    return snapshot('message & 1', [{...sources[0], status: 'legacy'}, matched]);
  });
  const oldNavigator = Object.getOwnPropertyDescriptor(globalThis, 'navigator');
  const copied = [];
  let clipboardAvailable = true;
  Object.defineProperty(globalThis, 'navigator', {configurable: true, value: {clipboard: {
    async writeText(value) {
      if (!clipboardAvailable) throw new Error('Clipboard unavailable');
      copied.push(value);
    },
  }}});
  test.after(() => {
    if (oldNavigator) Object.defineProperty(globalThis, 'navigator', oldNavigator);
    else delete globalThis.navigator;
  });

  await modal.open(opener, {messageID: 'message & 1', sources, selectedSourceID: 'b', editionLabel: 'Redis 8.4'});
  assert.equal(inputs[0][0], '/api/conversation/evidence?message_id=message%20%26%201');
  assert.ok(inputs[0][1].signal instanceof AbortSignal);
  assert.equal(dialog.getAttribute('aria-labelledby'), 'answerEvidenceTitle');
  assert.equal(document.activeElement.textContent, '关闭');
  assert.equal(byClass(dialog, 'answer-evidence-edition')[0].textContent, 'Redis 8.4');
  const choices = byClass(dialog, 'answer-evidence-source');
  assert.deepEqual(choices.map(choice => choice.getAttribute('aria-pressed')), ['false', 'true']);
  assert.equal(byClass(dialog, 'answer-evidence-source-label')[0].textContent, sources[2].title);
  assert.match(dialog.textContent, /<b>手册 B<\/b>/);
  assert.match(dialog.textContent, /资料已更新，仍可核对/);
  assert.equal(byClass(dialog, 'answer-evidence-location')[0].textContent, '原文第 2 步 · 原文第 15 行');
  const context = byClass(dialog, 'answer-evidence-context')[0];
  assert.equal(context.tag, 'details');
  assert.equal(byClass(context, 'answer-evidence-before')[0].textContent, '<em>前文</em>');
  assert.equal(byClass(context, 'answer-evidence-after')[0].textContent, '后文');

  await byText(dialog, '复制引用段落').emit('click');
  assert.deepEqual(copied, [excerpt]);
  assert.match(dialog.textContent, /已复制引用段落/);
  clipboardAvailable = false;
  await byText(dialog, '复制引用段落').emit('click');
  assert.equal(document.selected.textContent, excerpt);
  assert.match(dialog.textContent, /已选中引用段落/);

  const fulltext = byText(dialog, '在原文中查看引用');
  await fulltext.emit('click');
  assert.deepEqual(opened[0], [matched, fulltext, 'message & 1']);
  assert.equal(dialog.open, true);

  await choices[0].emit('click');
  assert.deepEqual(choices.map(choice => choice.getAttribute('aria-pressed')), ['true', 'false']);
  assert.doesNotMatch(dialog.textContent, /SET foo bar|已选中引用段落/);
  assert.match(dialog.textContent, /历史引用未保存段落位置/);
  const legacy = byText(dialog, '查看原文');
  await legacy.emit('click');
  assert.deepEqual(opened[1], [{...sources[0], status: 'legacy'}, legacy, 'message & 1']);
  dialog.close();
  assert.equal(document.activeElement, opener);
  assert.equal(dialog.children.length, 0);
});

test('changed citations can open the current source, while unavailable citations expose no content or entry', async () => {
  const changed = {...sources[0], status: 'changed', excerpt: 'hidden stale excerpt', line: 3};
  const unavailable = {...sources[1], status: 'unavailable', excerpt: 'hidden restricted excerpt', before: 'hidden context'};
  const {modal, dialog, opener, opened} = panel(async () => snapshot('m', [changed, unavailable]));
  await modal.open(opener, {messageID: 'm', sources});
  assert.match(dialog.textContent, /原文第 3 行.*当前原文无法核对/);
  assert.doesNotMatch(dialog.textContent, /hidden|复制引用段落/);
  const read = byText(dialog, '查看原文');
  await read.emit('click');
  assert.deepEqual(opened, [[changed, read, 'm']]);

  await byClass(dialog, 'answer-evidence-source')[1].emit('click');
  assert.match(dialog.textContent, /已下架或当前账号无权访问/);
  assert.doesNotMatch(dialog.textContent, /hidden|查看原文|复制引用段落|原文第 3 行/);
});

test('failed requests can be retried, selecting a source while waiting keeps that selection', async () => {
  let attempts = 0;
  let resolveResponse;
  const {modal, dialog, opener, document} = panel(async () => {
    if (++attempts === 1) throw new Error('Timeout');
    return new Promise(resolve => { resolveResponse = resolve; });
  });
  await modal.open(opener, {messageID: 'm', sources});
  const retry = byText(dialog, '重试');
  assert.equal(retry.hidden, false);
  assert.match(dialog.textContent, /引用核对失败/);
  const loading = retry.emit('click');
  assert.equal(retry.hidden, true);
  assert.equal(document.activeElement.textContent, '关闭');
  assert.match(dialog.textContent, /正在核对引用/);
  await byClass(dialog, 'answer-evidence-source')[1].emit('click');
  resolveResponse(snapshot('m', [
    {...sources[0], status: 'matched', excerpt: 'first'},
    {...sources[1], status: 'matched', excerpt: 'second'},
  ]));
  await loading;
  assert.equal(attempts, 2);
  assert.equal(byClass(dialog, 'answer-evidence-excerpt')[0].textContent, 'second');
});

test('closing or switching answers aborts the old request and discards late evidence', async () => {
  const responses = new Map();
  const {modal, dialog, opener, document} = panel((url, {signal}) =>
    new Promise(resolve => responses.set(url.split('=').at(-1), {resolve, signal})));
  const old = modal.open(opener, {messageID: 'old', sources});
  const next = modal.open(opener, {messageID: 'next', sources});
  assert.equal(responses.get('old').signal.aborted, true);
  responses.get('old').resolve(snapshot('old', [{...sources[0], status: 'matched', excerpt: 'previous answer'}]));
  await old;
  assert.doesNotMatch(dialog.textContent, /previous answer/);

  modal.close();
  assert.equal(responses.get('next').signal.aborted, true);
  responses.get('next').resolve(snapshot('next', [{...sources[0], status: 'matched', excerpt: 'closed answer'}]));
  await next;
  assert.equal(dialog.children.length, 0);
  assert.equal(document.activeElement, opener);
});

test('no-ID sources are readable titles and do not trigger an evidence request', async () => {
  const {modal, dialog, opener} = panel(() => assert.fail('No source has an ID'));
  await modal.open(opener, {messageID: 'm', sources: [{title: '历史标题'}]});
  assert.equal(byClass(dialog, 'answer-evidence-source-label')[0].textContent, '历史标题');
  assert.equal(byClass(dialog, 'answer-evidence-source').length, 0);
  assert.match(dialog.textContent, /没有可核对的引用段落/);
  assert.equal(byText(dialog, '查看原文'), undefined);
});

test('denied evidence offers no full text and an inactive session clears pending evidence', async () => {
  let active = true;
  let rejectResponse;
  const {modal, dialog, opener, document} = panel(() =>
    new Promise((resolve, reject) => { rejectResponse = reject; }), () => active);
  const denied = modal.open(opener, {messageID: 'm', sources});
  rejectResponse(Object.assign(new Error('private error details'), {status: 404}));
  await denied;
  assert.match(dialog.textContent, /引用目前无法访问/);
  assert.doesNotMatch(dialog.textContent, /private error details/);
  assert.equal(byText(dialog, '查看原文'), undefined);
  assert.equal(byText(dialog, '重试').hidden, true);

  const loading = modal.open(opener, {messageID: 'other', sources});
  active = false;
  rejectResponse(new Error('aborted'));
  await loading;
  assert.equal(dialog.open, false);
  assert.equal(dialog.children.length, 0);
  assert.notEqual(document.activeElement, opener);
});
