const assert = require('node:assert/strict');
const {test} = require('node:test');
const {alignReplies, compareSources, editionGroups, validatePair, describePair} = require('../edition-comparison.js');

const lane = (edition, entries) => ({
  edition, label:edition, conversation:'chat-' + edition, state:'saved',
  answer:{edition_id:edition, conversation_id:'chat-' + edition, message_id:'answer-' + edition, reply:'已回答', sources:entries},
});

test('products with similar labels remain separated, repeated ownership does not offer the same edition twice', () => {
  const product = {id:'a', name:'18', product_id:'p', product:'数据库'};
  const valid = {...product,id:'b',name:'17'};
  assert.deepEqual(editionGroups([product, product, {...product,product_id:'q',id:'c'}, valid]), [
    {id:'p',label:'数据库',versions:[product,valid]},
  ]);
});

test('only stable citation ids are shared, titles alone never merge evidence across editions', () => {
  const entry = id => ({id,title:'导出手册'});
  const pair = {left:lane('pro',[entry('one'),entry('one'),entry('all')]),
    right:lane('basic',[entry('two'),entry('all'),{title:'导出手册'}])};
  assert.deepEqual(compareSources(pair), {common:[entry('all')],left:[entry('one')],right:[entry('two')]});
  pair.right.answer.edition_id = '';
  assert.deepEqual(compareSources(pair).right,[]);
  assert.match(describePair(pair),/只有pro/);
});

test('unrelated or mislabeled replies cannot attach to a selected comparison side', () => {
  const pair={id:'pair',question:'导出',product:'演示软件',left:lane('a',[]),right:lane('b',[])};
  assert.equal(validatePair(pair,'pair'),pair);
  assert.throws(()=>validatePair(pair,'other'));
  pair.right.answer.edition_id='a';
  assert.throws(()=>validatePair(pair,'pair'));
  pair.right.answer.edition_id='b';
  pair.right.answer.conversation_id='another';
  assert.throws(()=>validatePair(pair,'pair'));
});

test('line comparison preserves ordered repeated steps and exposes version numbers in context', () => {
  const a = '打开设置\r\n重试\r\n调整上限 10\r\n重试\r\n结束';
  const b = '打开设置\n调整上限 20\n重试\n结束';
  const alignment=alignReplies(a,b);
  assert.deepEqual(alignment.flatMap(block=>block.left),a.split('\r\n'));
  assert.deepEqual(alignment.flatMap(block=>block.right),b.split('\n'));
  assert.deepEqual(alignment.filter(block=>!block.same).flatMap(block=>block.right),['调整上限 20']);
  assert.equal(alignReplies('x\n'.repeat(351),'x'),null);
  assert.deepEqual(alignReplies('相同','  相同\n\n').map(block=>block.same),[true]);
});
