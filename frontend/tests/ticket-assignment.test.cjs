const {test} = require('node:test');
const assert = require('node:assert/strict');
const {createTicketAssignment} = require('../ticket-assignment.js');

class Element {
  constructor(tag) {
    this.tag = tag;
    this.children = [];
    this.dataset = {};
    this.listeners = new Map();
    this.text = '';
  }
  set textContent(value) { this.text = value; this.children = []; }
  get textContent() { return this.text + this.children.map(child => child.textContent).join(''); }
  append(...children) { this.children.push(...children); }
  replaceChildren(...children) { this.children = children; this.text = ''; }
  setAttribute() {}
  focus() { this.focused = true; }
  addEventListener(name, handler) { this.listeners.set(name, handler); }
  click() { return this.listeners.get('click')?.(); }
  find(predicate) {
    if (predicate(this)) return this;
    return this.children.map(child => child.find(predicate)).find(Boolean);
  }
}

const nobody = {id: '', name: ''};
const first = {id: 'first', name: '客服甲'};
const second = {id: 'second', name: '客服乙'};
const detail = (revision, owner, available, events = []) => ({
  assignment: {revision, owner, target: nobody, available, events, has_older: false},
});

function fixture(request) {
  let selected = 'ticket-a';
  const permissions = [];
  const changes = [];
  const workspace = createTicketAssignment({
    doc: {createElement: tag => new Element(tag)},
    request,
    isActive: id => id === selected,
    onChanged: id => changes.push(id),
    onPermission: (id, revision) => permissions.push([id, revision]),
    formatTime: () => '2026-12-24',
    requestID: () => 'exact-operation',
  });
  return {
    select(id, host) {
      selected = id;
      return workspace.mount({id, status:'open'}, host);
    },
    permissions,
    changes,
  };
}

test('an uncertain claim is checked with the original request and unlocks replies only after reading its revision', async () => {
  let current = detail(0, nobody, ['claim']);
  const writes = [];
  const ui = fixture(async (path, options) => {
    if (!options) return current;
    writes.push(options.data);
    if (writes.length === 1) {
      current = detail(1, first, ['reply', 'offer', 'release']);
      throw Error('lost response after saving');
    }
    return {applied_revision:1, replayed:true, assignment:current.assignment};
  });
  const host = new Element('section');
  await ui.select('ticket-a', host);
  await host.find(item => item.dataset.assignmentAction === 'claim').click();
  assert.equal(ui.permissions.at(-1)[1], null);
  assert.match(host.textContent,/暂未确认操作是否保存/);
  await host.find(item => item.dataset.assignmentAction === 'retry').click();
  assert.deepEqual(writes, [
    {request_id:'exact-operation', revision:0, action:'claim'},
    {request_id:'exact-operation', revision:0, action:'claim'},
  ]);
  assert.deepEqual(ui.permissions.at(-1), ['ticket-a', 1]);
  assert.deepEqual(ui.changes, ['ticket-a']);
  assert.match(host.textContent,/已核对/);
});

test('a late assignment and internal note cannot replace the ticket opened after it', async () => {
  let finish;
  const ui = fixture(path => {
    if (path.includes('ticket-a')) return new Promise(resolve => { finish = resolve; });
    return detail(1, second, []);
  });
  const previous = new Element('section');
  const current = new Element('section');
  const read = ui.select('ticket-a', previous);
  await ui.select('ticket-b', current);
  finish(detail(8, first, ['reply'], [{actor:first, target:second, action:'offer', note:'内部说明', changed_at:2}]));
  await read;
  assert.match(current.textContent, /客服乙/);
  assert.doesNotMatch(current.textContent, /客服甲|内部说明/);
  assert.deepEqual(ui.permissions.at(-1), ['ticket-b', null]);
});
