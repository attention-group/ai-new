const {test} = require('node:test');
const assert = require('node:assert/strict');
const {createTicketResolution} = require('../ticket-resolution.js');

class Element {
  constructor(tag, document) {
    this.tag = tag;
    this.document = document;
    this.children = [];
    this.listeners = {};
    this.attributes = {};
    this.textContent = '';
  }

  append(...children) {
    for (const child of children) child.parent = this;
    this.children.push(...children);
  }

  setAttribute(name, value) { this.attributes[name] = value; }
  addEventListener(type, callback) { this.listeners[type] = callback; }
  emit(type) { return this.listeners[type]?.({preventDefault() {}}); }
  focus() { this.document.activeElement = this; }
  contains(element) { return element === this || this.children.some(child => child.contains(element)); }
  find(match) { return match(this) ? this : this.children.map(child => child.find(match)).find(Boolean); }
  get visible() { return !this.hidden && (this.parent?.visible ?? true); }
  get isConnected() { return this.document.body.contains(this); }
}

function setup({respond, refresh, allowed = true, existingNote, onReopened, ticketStatus = 'in_progress'} = {}) {
  const ticket = {id: 'A/1', status: ticketStatus, resolution: {
    id: 'solution-1', state: 'awaiting_confirmation', summary: '<b>已修复</b>', verification: '重新导出',
    at: 1700000000, replier: '客服小明',
  }};
  const document = {createElement(tag) { return new Element(tag, document); }};
  document.body = document.createElement('body');
  document.activeElement = document.body;
  const calls = [], reads = [];
  let selected = ticket.id, requestCount = 0;
  const resolution = createTicketResolution({document, existingNote, onReopened,
    request: async (path, body) => {
      calls.push({path, body});
      return respond ? respond(body) : {ticket};
    }, canRespond: () => allowed, isCurrent: id => id === selected,
    refresh: id => { reads.push(id); return refresh?.(id); },
    makeRequestID: () => 'request-' + ++requestCount,
  });
  function render(data = ticket) {
    const section = resolution.render(data);
    document.body.children = [];
    if (section) document.body.append(section);
    return section;
  }
  return {ticket, render, resolution, document, calls, reads,
    select(id) { resolution.clear(); selected = id; }};
}

const button = (section, label) => section.find(element => element.tag === 'button' && element.textContent === label);
const status = section => section.find(element => element.attributes.role === 'status');
const field = section => section.find(element => element.tag === 'textarea');
const form = section => section.find(element => element.tag === 'form');

test('legacy and noncurrent tickets omit the panel and terminal or unauthorized tickets omit decision actions', () => {
  const owned = setup();
  const {ticket, render, resolution} = owned;
  assert.equal(render({...ticket, resolution: undefined}), null);
  const section = render();
  assert.equal(section.find(element => element.className === 'ticket-resolution-summary').textContent, '<b>已修复</b>');
  assert.equal(section.find(element => element.className === 'ticket-resolution-verification').textContent, '重新导出');
  assert.equal(section.find(element => element.tag === 'time').dateTime, '2023-11-14T22:13:20.000Z');
  assert.equal(resolution.render({...ticket, id: 'other'}), null);
  assert.equal(button(section, '确认已解决').visible, true);
  const closed = render({...ticket, status: 'closed', resolution: {...ticket.resolution, state: 'closed'}});
  assert.equal(button(closed, '确认已解决').visible, false);
  assert.equal(status(closed).textContent, '工单已关闭');
  assert.equal(button(setup({allowed: false}).render(), '问题仍在'), undefined);
  assert.equal(button(setup({ticketStatus: 'resolved'}).render(), '问题仍在').visible, true);
});

test('confirm submits once across repeated taps and refreshes the selected ticket', async () => {
  let resolve;
  const request = new Promise(done => { resolve = done; });
  const {ticket, render, calls, reads} = setup({respond: () => request});
  const section = render();
  const confirm = button(section, '确认已解决');
  const pending = confirm.emit('click');
  await confirm.emit('click');
  await button(section, '问题仍在').emit('click');
  assert.deepEqual(calls, [{path: '/api/tickets/A%2F1/resolution/response', body: {
    request_id: 'request-1', resolution_id: 'solution-1', decision: 'confirm', note: '',
  }}]);
  resolve({ticket});
  await pending;
  assert.deepEqual(reads, [ticket.id]);
  assert.equal(status(section).textContent, '已确认解决');
  assert.equal(confirm.visible, false);
});

test('reopen restores the plain composer draft, preserves edits on rerender and counts Unicode code points', async () => {
  const reopened = [];
  const {ticket, render, document, calls} = setup({existingNote: () => '旧留言', onReopened: (...args) => reopened.push(args)});
  let section = render();
  await button(section, '问题仍在').emit('click');
  assert.equal(document.activeElement, field(section));
  assert.equal(field(section).value, '旧留言');
  field(section).value = '    ';
  await form(section).emit('submit');
  assert.equal(field(section).attributes['aria-invalid'], 'true');
  field(section).value = '😀'.repeat(1001);
  await form(section).emit('submit');
  assert.equal(calls.length, 0);
  const note = '😀'.repeat(1000);
  field(section).value = ` ${note} `;
  field(section).emit('input');
  section = render({...ticket, resolution: {...ticket.resolution, at: ticket.resolution.at + 1}});
  assert.equal(field(section).value, ` ${note} `);
  assert.equal(form(section).visible, true);
  await form(section).emit('submit');
  assert.equal(calls[0].body.note, note);
  assert.equal(calls[0].body.decision, 'reopen');
  assert.deepEqual(reopened, [[ticket.id, note]]);
});

test('an uncertain request replays the same payload after leaving and returning to the ticket', async () => {
  let tries = 0;
  const page = setup({respond: () => {
    if (++tries === 1) throw new TypeError('network');
    return {ticket: page.ticket};
  }});
  const {ticket, render, select, calls} = page;
  const previous = render();
  await button(previous, '确认已解决').emit('click');
  assert.match(status(previous).textContent, /提交结果未确认/);
  select('other');
  await button(previous, '重试提交').emit('click');
  assert.equal(calls.length, 1);
  select(ticket.id);
  const section = render();
  assert.equal(button(section, '问题仍在').visible, false);
  assert.equal(button(section, '重试提交').visible, true);
  await button(section, '重试提交').emit('click');
  assert.deepEqual(calls, [calls[0], calls[0]]);
});

test('refresh clears an uncertain draft only after finding the exact saved decision', async () => {
  const reopened = [];
  const {ticket, render, calls, resolution} = setup({respond() { throw new TypeError('network'); },
    onReopened: (...args) => reopened.push(args)});
  let section = render();
  await button(section, '问题仍在').emit('click');
  assert.deepEqual(resolution.draftEntries(), []);
  field(section).value = '问题仍在';
  await form(section).emit('submit');
  const reply = {kind: 'resolution_decision', source: 'customer', ...calls[0].body};
  const updated = {...ticket, status: 'open', resolution: {...ticket.resolution, state: 'reopened'}};
  section = render({...updated, replies: [{...reply, request_id: 'other-request'}]});
  assert.deepEqual(resolution.draftEntries(), [[ticket.id, '问题仍在']]);
  assert.equal(field(section).readOnly, true);
  section = render({...updated, replies: [reply]});
  assert.equal(form(section).visible, false);
  assert.deepEqual(resolution.draftEntries(), []);
  assert.deepEqual(reopened, [[ticket.id, '问题仍在']]);
});

test('a conflict refreshes the ticket and keeps the note for an explicit decision on a replacement solution', async () => {
  let tries = 0, latest;
  const page = setup({respond: () => {
    if (++tries === 1) throw Object.assign(new Error('stale'), {status: 409});
    return {ticket: page.ticket};
  }, refresh() {
    latest = page.render({...page.ticket, resolution: {...page.ticket.resolution, id: 'solution-2'}});
  }});
  const {ticket, render, reads, calls} = page;
  const first = render();
  await button(first, '问题仍在').emit('click');
  field(first).value = '重新导出仍然报错';
  await form(first).emit('submit');
  assert.deepEqual(reads, [ticket.id]);
  assert.equal(calls.length, 1);
  assert.match(status(latest).textContent, /已保留/);
  assert.equal(form(latest).visible, false);
  await button(latest, '问题仍在').emit('click');
  assert.equal(field(latest).value, '重新导出仍然报错');
  await form(latest).emit('submit');
  assert.deepEqual(calls[1].body, {
    request_id: 'request-2', resolution_id: 'solution-2', decision: 'reopen', note: '重新导出仍然报错',
  });
});

test('late responses cannot alter the section opened for another ticket', async () => {
  let resolve;
  const request = new Promise(done => { resolve = done; });
  const {ticket, render, select, reads} = setup({respond: () => request});
  const previous = render();
  const pending = button(previous, '确认已解决').emit('click');
  select('other');
  const section = render({...ticket, id: 'other'});
  resolve({ticket});
  await pending;
  assert.deepEqual(reads, []);
  assert.equal(status(section).textContent, '待确认');
  assert.equal(button(section, '确认已解决').visible, true);
});
