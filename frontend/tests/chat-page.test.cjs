const {test} = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');
const {webcrypto} = require('node:crypto');
const root = path.join(__dirname, '..');
const html = fs.readFileSync(path.join(root, 'index.html'), 'utf8');
const settle = async () => { for (let i=0;i<8;i++) await new Promise(setImmediate); };
const json = (data, status=200) => ({ok:status>=200&&status<300,status,json:async()=>data});

// 只实现实际脚本使用的 DOM 接口，不验证布局、HTML解析或真实时间。
class Element {
  constructor(tag='div') { this.tag=tag; this.children=[]; this.listeners={}; this.style={}; this.value=''; this.hidden=false; this.disabled=false; this.className=''; this.text=''; }
  appendChild(child) { this.children.push(child); return child; }
  replaceChildren(...children) { this.children=children; this.text=''; }
  set textContent(value) { this.text=value; this.children=[]; }
  get textContent() { return this.text+this.children.map(x=>x.textContent).join(''); }
  set innerHTML(value) {
    this.replaceChildren();
    for (const match of value.matchAll(/<(?:div|button) class="([^"]+)"/g)) {
      const child=new Element(); child.className=match[1]; this.appendChild(child);
    }
  }
  querySelector(selector) { return this.querySelectorAll(selector)[0] || null; }
  querySelectorAll(selector) {
    return this.children.flatMap(child=>[
      ...(selector.slice(1).split('.').every(name=>child.className.split(' ').includes(name))?[child]:[]), ...child.querySelectorAll(selector),
    ]);
  }
  addEventListener(name, fn) { (this.listeners[name] ||= []).push(fn); }
  async emit(name, extra={}) {
    for (const fn of this.listeners[name] || []) fn({preventDefault(){},...extra});
    await settle();
  }
  setAttribute(name,value) { this[name]=value; }
  focus() { this.focused=true; }
  scrollIntoView() {}
  select() { this.selected=true; }
  showModal() { this.open=true; }
  close() { this.open=false; this.emit('close'); }
}

function page(handler=()=>null, rows=[{role:'user',content:'saved'}]) {
  const elements={};
  for (const match of html.matchAll(/<([\w-]+)\b[^>]*\bid="([^"]+)"[^>]*>/g)) {
    const element=elements[match[2]]=new Element(match[1]); element.hidden=/\bhidden\b/.test(match[0]);
  }
  elements.chatLog.textContent='welcome';
  const chatScroll=Object.assign(new Element(),{
    clientHeight:100,
  });
  Object.defineProperties(chatScroll,{
    scrollHeight:{get(){return Math.max(this.clientHeight,elements.chatLog.children.length*20);}},
    scrollTop:{
      get(){return this.position||0;},
      set(value){this.position=Math.max(0,Math.min(value,this.scrollHeight-this.clientHeight));},
    },
  });
  const historyOpens=[];
  const calls=[], timers=[], timeouts=[], browser=new Element(), storage=new Map([
    ['token','test-token'],['user',JSON.stringify({id:'u',name:'客户',role:'customer'})],
  ]);
  browser.location={href:'/'};
  browser.crypto=webcrypto;
  let reloads=0;
  browser.location.reload=()=>{reloads++;};
  const navigator={onLine:true};
  const document={getElementById:id=>{assert.ok(elements[id],`missing ${id}`); return elements[id];},
    addEventListener(){}, createElement:tag=>new Element(tag), createTextNode:text=>Object.assign(new Element('#text'), {textContent:text}),
    querySelector:selector=>selector==='.chat-scroll'?chatScroll:new Element(), querySelectorAll:()=>[]};
  elements.sourceContent.ownerDocument=document;
  const context=vm.createContext({console, navigator, AbortController, TextDecoder, URL, URLSearchParams, clearTimeout(){}, window:browser, document,
    localStorage:{getItem:key=>storage.get(key),setItem:(key,value)=>storage.set(key,value),removeItem:key=>storage.delete(key)},
    AbortSignal:{timeout:budget=>{
      const signal={budget,throwIfAborted(){}};
      timeouts.push(signal);
      return signal;
    },any:signals=>{signals[0].budget=signals[1].budget;return signals[0];}},
    setTimeout:fn=>{timers.push(fn);return timers.length;},
    fetch:async(url,options)=>{
      calls.push({url,...options}); const response=await handler(url,options); if(response) return response;
      if(url==='/api/me')return json({user:{id:'u'}});
      if(url.startsWith('/api/conversation?')) {
        const offset=Number(new URLSearchParams(url.split('?')[1]).get('offset'));
        return json({messages:rows.slice(offset,offset+100),total:rows.length});
      }
      if(url==='/api/chat')return json({reply:'answer',sources:[],trace:[],suggest_ticket:false});
      if(url==='/api/order')return json({order:null});
      if(url==='/api/conversations')return json({conversations:[]});
      if(url==='/api/tickets' && !options.method)return json({tickets:[],total:0,page:1,pages:0});
      throw Error('unexpected URL '+url);
    },
  });
  const scripts=[...html.matchAll(/<script(?: src="([^"]+)")?>([\s\S]*?)<\/script>/g)];
  assert.deepEqual(scripts.filter(x=>x[1]).map(x=>x[1]),[
    '/assets/chat-recovery.js','/assets/knowledge-links.js','/assets/answer-evidence.js','/assets/chat-history-workspace.js',
  ]);
  const evidenceOpens = [];
  for (const [,src,inline] of scripts) {
    if (src === '/assets/answer-evidence.js') {
      context.createAnswerEvidence = () => ({
        open(opener, context) { evidenceOpens.push({opener, ...context}); },
        close() {},
      });
    } else if (src === '/assets/chat-history-workspace.js') {
      context.createChatHistoryWorkspace = () => ({open(){},openAt(_,anchor){historyOpens.push(anchor);},close(){}});
    } else {
      vm.runInContext(src?fs.readFileSync(path.join(root,src.replace('/assets/','')),'utf8'):inline,context,{filename:src||'index-inline.js'});
    }
  }
  return {elements,calls,browser,navigator,timers,timeouts,storage,chatScroll,evidenceOpens,historyOpens,
    showSource:context.showSource,fillAndSend:context.fillAndSend,openHistoryMessage:context.openHistoryMessage,get reloads(){return reloads;},
    async retry(){assert.ok(timers.length);timers.shift()();await settle();}};
}
const reads = calls => calls.filter(x=>x.url.startsWith('/api/conversation?'));
const contents = log => log.children.map(x=>x.querySelector('.bubble').textContent);
const rows = Array.from({length:205},(_,i)=>({role:i%2?'assistant':'user',content:`saved-${i}`}));

test('quick questions follow the authorized consultation product', async () => {
  const {elements:e,calls} = page(url => {
    if (url === '/api/my-products') return json({items:[
      {product:'PostgreSQL',version:'18',edition_id:'postgresql-18',can_ask:true,order_id:'p',expires_at:2000000000},
      {product:'Redis',version:'8.4',edition_id:'redis-8-4',can_ask:true,order_id:'r',expires_at:2000000000},
    ]});
    return null;
  });
  await settle();
  assert.equal(e.productSuggestions.hidden,true);
  e.consultEdition.value='redis-8-4';
  await e.consultEdition.emit('change');
  assert.equal(e.productSuggestions.hidden,false);
  assert.match(e.productQuestions.textContent,/TTL/);
  await e.productQuestions.children[0].emit('click');
  const chat = calls.find(request=>request.url==='/api/chat');
  assert.equal(JSON.parse(chat.body).edition_id,'redis-8-4');
});

test('switching conversations restores the edition with its draft and uses it when sending', async () => {
  const {elements:e, calls} = page(url => {
    if (url === '/api/conversations') return json({conversations:[{id:'a',title:'数据库备份'}, {id:'b',title:'缓存排查'}]});
    if (url === '/api/my-products') return json({items:[
      {product:'PostgreSQL',version:'18',edition_id:'postgresql-18',can_ask:true,order_id:'p',expires_at:2000000000},
      {product:'Redis',version:'8.4',edition_id:'redis-8-4',can_ask:true,order_id:'r',expires_at:2000000000},
    ]});
    if (url.startsWith('/api/conversation?')) {
      const id = new URLSearchParams(url.split('?')[1]).get('conversation_id');
      return json({messages:[],total:0,conversation_id:id});
    }
    return null;
  }, []);
  await settle();
  e.consultEdition.value = 'postgresql-18';
  await e.consultEdition.emit('change');
  e.msgInput.value = '备份期间可以继续写入吗？';
  await e.conversationList.children[1].emit('click');
  assert.equal(e.consultEdition.value, '');
  assert.equal(e.productSuggestions.hidden, true);
  e.consultEdition.value = 'redis-8-4';
  await e.consultEdition.emit('change');
  e.msgInput.value = 'TTL 为什么返回 -2？';

  e.conversationSelect.value = 'a';
  await e.conversationSelect.emit('change');
  assert.equal(e.consultEdition.value, 'postgresql-18');
  assert.match(e.productQuestions.textContent, /pg_dump/);
  assert.equal(e.msgInput.value, '备份期间可以继续写入吗？');
  await e.sendBtn.emit('click');
  const request = JSON.parse(calls.find(request => request.url === '/api/chat').body);
  assert.equal(request.conversation_id, 'a');
  assert.equal(request.edition_id, 'postgresql-18');
  await e.conversationList.children[1].emit('click');
  assert.equal(e.consultEdition.value, 'redis-8-4');
  assert.match(e.productQuestions.textContent, /TTL/);
  assert.equal(e.msgInput.value, 'TTL 为什么返回 -2？');
});

test('rate limits keep a draft and a manual retry reuses the original request ID', async () => {
  let posts = 0;
  const {elements: e, calls} = page(url => {
    if (url !== '/api/chat') return null;
    return ++posts === 1 ? json({detail:'当前请求过多。'}, 429) : json({reply:'已回答'});
  });
  await settle();
  e.msgInput.value = '需要保留的问题';
  await e.sendBtn.emit('click');
  assert.equal(e.msgInput.value, '需要保留的问题');
  assert.equal(e.uncertainQuestions.hidden, true);
  assert.match(e.connectionStatus.textContent, /当前请求过多/);
  await e.chatLog.querySelector('.retry-chat').emit('click');
  const sends = calls.filter(call => call.url === '/api/chat').map(call => JSON.parse(call.body));
  assert.equal(sends.length, 2);
  assert.equal(sends[0].request_id, sends[1].request_id);
  assert.match(e.chatLog.textContent, /已回答/);
});

for (const retryByButton of [true, false]) {
  test(`first interrupted send can retry after syncing an empty conversation (${retryByButton ? 'retry button' : 'composer'})`, async () => {
    let posts = 0;
    const question = '第一次提问时连接中断';
    const {elements: e, calls} = page(url => {
      if (url.startsWith('/api/conversation?')) {
        return json({messages: [], total: 0, ...(posts && {conversation_id: 'first-empty'})});
      }
      if (url === '/api/chat') {
        if (++posts === 1) throw new TypeError('Network connection lost');
        return json({reply: '已回答', conversation_id: 'first-empty'});
      }
      return null;
    }, []);
    await settle();
    e.consultEdition.value = 'original-edition';
    e.msgInput.value = question;
    await e.sendBtn.emit('click');
    assert.equal(e.uncertainQuestions.hidden, false);
    assert.equal(e.conversationSelect.value, '');

    await e.syncHistory.emit('click');
    assert.equal(e.conversationSelect.value, 'first-empty');
    if (retryByButton) {
      e.consultEdition.value = 'different-edition';
      e.msgInput.value = '下一条草稿';
      await e.chatLog.querySelector('.retry-chat').emit('click');
      assert.equal(e.msgInput.value, '下一条草稿');
    } else {
      e.msgInput.value = question;
      await e.sendBtn.emit('click');
    }

    const sends = calls.filter(call => call.url === '/api/chat');
    assert.equal(sends.length, 2);
    assert.equal(sends[1].body, sends[0].body);
    const {request_id, ...payload} = JSON.parse(sends[0].body);
    assert.match(request_id, /^[a-f0-9-]+$/);
    assert.deepEqual(payload, {message: question, edition_id: 'original-edition'});
    assert.equal(e.uncertainQuestions.hidden, true);
    assert.match(e.chatLog.textContent, /已回答/);
  });
}

test('new replies can be rated without replacing the rendered transcript', async () => {
  const {elements: e, calls} = page((url, options) => {
    if (url === '/api/chat') return json({reply:'建议', message_id:'answer-1', sources:[], trace:[]});
    if (url === '/api/chat/feedback') {
      const {message_id, ...feedback} = JSON.parse(options.body);
      assert.equal(message_id, 'answer-1');
      return json({ok:true, feedback});
    }
    return null;
  });
  await settle();
  const historyReadCount = reads(calls).length;
  e.msgInput.value = '怎么导出';
  await e.sendBtn.emit('click');
  assert.equal(reads(calls).length, historyReadCount);
  const helpful = e.chatLog.querySelector('.rating-helpful');
  const unhelpful = e.chatLog.querySelector('.rating-unhelpful');
  await unhelpful.emit('click');
  assert.equal(unhelpful['aria-pressed'], 'true');
  const details = e.chatLog.querySelector('.rating-details');
  assert.equal(details.hidden, false);
  details.querySelector('.rating-reason').value = 'steps_did_not_work';
  details.querySelector('.rating-comment').value = '第一步已经试过了';
  await details.querySelector('.rating-save').emit('click');
  await helpful.emit('click');
  assert.equal(helpful['aria-pressed'], 'true');
  assert.equal(unhelpful['aria-pressed'], 'false');
  assert.equal(details.hidden, true);
  assert.deepEqual(calls.filter(call => call.url === '/api/chat/feedback').map(call => JSON.parse(call.body)), [
    {message_id:'answer-1', action:'unhelpful'},
    {message_id:'answer-1', action:'unhelpful', reason:'steps_did_not_work', comment:'第一步已经试过了'},
    {message_id:'answer-1', action:'helpful'},
  ]);
  assert.ok(e.chatLog.textContent.includes('建议'));
  assert.equal(e.sendBtn.disabled, false);
});

test('history restores answer rating and offers handoff for that answer independently of rating', async () => {
  const ticket = {id:'T-8', message_id:'a1', description:'怎么导出', status:'open'};
  const {elements: e, calls} = page((url, options) => {
    if (url === '/api/conversations') return json({conversations:[{id:'c1', title:'导出'}]});
    if (url === '/api/chat/handoff') return json({ticket, created: true});
    if (url === '/api/tickets/T-8') return json({ticket});
    if (url === '/api/tickets?conversation_id=c1&page=1&page_size=100&include_handoffs=1') return json({tickets:[ticket]});
    return null;
  }, [
    {id:'q1', role:'user', content:'怎么导出'},
    {id:'a1', role:'assistant', question_message_id:'q1', content:'建议', sources:[{title:'导出手册'}],
      feedback:{action:'unhelpful', reason:'wrong_answer', comment:'页面和说明不同'}},
  ]);
  await settle();
  assert.equal(e.chatLog.querySelector('.rating-unhelpful')['aria-pressed'], 'true');
  assert.equal(e.chatLog.querySelector('.rating-reason').value, 'wrong_answer');
  assert.ok(e.chatLog.textContent.includes('导出手册'));
  await e.chatLog.querySelector('.answer-handoff').emit('click');
  assert.equal(e.handoffPanel.hidden, false);
  assert.equal(e.handoffDescription.value, '怎么导出');
  assert.equal(calls.filter(call => call.url === '/api/chat/handoff').length, 0);
  await e.confirmHandoff.emit('click');
  assert.deepEqual(JSON.parse(calls.find(call => call.url === '/api/chat/handoff').body), {
    conversation_id:'c1', message_id:'a1', description:'怎么导出', include_recent_context:true,
  });
  assert.match(e.handoffStatus.textContent, /T-8.*待处理/);
  assert.equal(calls.filter(call => call.url === '/api/chat/feedback').length, 0);
  assert.match(e.chatLog.querySelector('.ticket-card').textContent, /T-8/);
  assert.equal(e.handoffPanel.hidden, true);
  assert.equal(e.ticketDrawer.open, true);
  assert.match(e.ticketDetail.textContent, /T-8/);
});

test('handoff before the first reply creates a conversation and can retry the same request', async () => {
  let attempts = 0;
  const {elements: e, calls} = page((url, options) => {
    if (url === '/api/conversations' && options.method === 'POST') return json({id:'fresh'});
    if (url === '/api/chat/handoff') {
      if (++attempts === 1) return json({}, 500);
      return json({ticket:{id:'T-2', status:'open', description:'需要帮助'}, created:false});
    }
    if (url === '/api/tickets?conversation_id=fresh&page=1&page_size=100&include_handoffs=1') return json({tickets:[]});
    return null;
  }, []);
  await settle();
  await e.openHandoff.emit('click');
  e.handoffDescription.value = '需要帮助';
  await e.confirmHandoff.emit('click');
  assert.match(e.handoffStatus.textContent, /重试/);
  assert.equal(e.conversationSelect.disabled, false);
  assert.equal(e.createConversation.disabled, false);
  assert.equal(e.handoffDescription.value, '需要帮助');
  await e.confirmHandoff.emit('click');
  assert.equal(calls.filter(call => call.url === '/api/conversations' && call.method === 'POST').length, 1);
  assert.deepEqual(calls.filter(call => call.url === '/api/chat/handoff').map(call => JSON.parse(call.body)), [
    {conversation_id:'fresh', description:'需要帮助'}, {conversation_id:'fresh', description:'需要帮助'},
  ]);
  assert.match(e.handoffStatus.textContent, /T-2.*待处理/);
});

test('streamed replies get rating controls when the done event provides a saved message ID', async () => {
  const {elements: e, calls} = page((url, options) => {
    if (url === '/health') return json({stream:true});
    if (url === '/api/chat/stream') {
      const frames = ['event: delta\ndata: {"text":"建议"}\n\n',
        'event: done\ndata: {"reply":"建议","message_id":"stream-a1","conversation_id":"stream-c1"}\n\n'];
      return {ok:true, body:{getReader:() => ({read:async () => frames.length
        ? {done:false, value:new TextEncoder().encode(frames.shift())} : {done:true}})}};
    }
    if (url === '/api/chat/feedback') return json({feedback:{action:'helpful'}});
    if (url === '/api/tickets?conversation_id=stream-c1&page=1&page_size=100&include_handoffs=1') return json({tickets:[]});
    return null;
  });
  await settle();
  e.msgInput.value = '怎么导出';
  await e.sendBtn.emit('click');
  await e.chatLog.querySelector('.rating-helpful').emit('click');
  assert.deepEqual(JSON.parse(calls.find(call => call.url === '/api/chat/feedback').body),
    {message_id:'stream-a1', action:'helpful'});
  await e.openHandoff.emit('click');
  assert.equal(e.handoffDescription.value, '怎么导出');
});

test('history replay preserves reading position and follows new messages at the bottom',async()=>{
  const history=rows.slice(0,10);
  const {elements:e,chatScroll}=page(()=>null,history);
  await settle();
  const original=e.chatLog.children[0];
  assert.equal(chatScroll.scrollTop,100);
  chatScroll.scrollTop=40;
  history.push(rows[10]);
  await e.syncHistory.emit('click');
  assert.equal(chatScroll.scrollTop,40);
  assert.equal(e.chatLog.children[0],original);
  assert.equal(e.chatLog.children.length,11);
  chatScroll.scrollTop=119;
  history.push(rows[11]);
  await e.syncHistory.emit('click');
  assert.equal(chatScroll.scrollTop,140);
  assert.equal(e.chatLog.children[0],original);
  assert.equal(e.chatLog.children.length,12);
});

test('unchanged saved history keeps message nodes while equal-count edits refresh them',async()=>{
  const history=rows.slice(0,10);
  const {elements:e,browser,chatScroll}=page(()=>null,history);
  await settle();
  const original=e.chatLog.children[0];
  chatScroll.scrollTop=40;
  await browser.emit('online');
  assert.equal(e.chatLog.children[0],original);
  assert.equal(chatScroll.scrollTop,40);
  history[0]={...history[0],content:'edited message'};
  await e.syncHistory.emit('click');
  assert.notEqual(e.chatLog.children[0],original);
  assert.equal(contents(e.chatLog)[0],'edited message');
  const editedNode=e.chatLog.children[0];
  history.unshift({role:'assistant',content:'inserted earlier'});
  await e.syncHistory.emit('click');
  assert.notEqual(e.chatLog.children[1],editedNode);
  assert.deepEqual(contents(e.chatLog),history.map(row=>row.content));
});

test('a local send invalidates the previously rendered history',async()=>{
  const {elements:e}=page();
  await settle();
  e.msgInput.value='unsaved message';
  await e.sendBtn.emit('click');
  assert.match(e.chatLog.textContent,/unsaved message/);
  await e.syncHistory.emit('click');
  assert.deepEqual(contents(e.chatLog),['saved']);
});

test('return to latest is available while reading and jumps without sending a request',async()=>{
  const {elements:e,chatScroll,calls}=page(()=>null,rows);
  await settle();
  assert.equal(e.jumpLatest.hidden,true);
  chatScroll.scrollTop=40;
  await chatScroll.emit('scroll');
  assert.equal(e.jumpLatest.hidden,false);
  e.msgInput.value='draft';
  const callCount=calls.length;
  await e.jumpLatest.emit('click');
  assert.equal(chatScroll.scrollTop,chatScroll.scrollHeight-chatScroll.clientHeight);
  assert.equal(e.jumpLatest.hidden,true);
  assert.equal(chatScroll.focused,true);
  assert.equal(e.msgInput.value,'draft');
  assert.equal(calls.length,callCount);
});

test('pagehide cancels paging and cached return synchronizes without losing the draft',async()=>{
  let release,hold=true;
  const {elements:e,calls,browser}=page(url=>hold&&url.includes('offset=100')?new Promise(r=>release=r):null,rows);
  await settle();e.msgInput.value='draft';const oldSignal=reads(calls)[0].signal;
  await browser.emit('pagehide',{persisted:true});assert.equal(oldSignal.aborted,true);
  const count=calls.length;await browser.emit('online');assert.equal(calls.length,count);
  hold=false;await browser.emit('pageshow',{persisted:true});
  assert.equal(e.chatLog.children.length,205);assert.equal(e.msgInput.value,'draft');
  release(json({messages:rows.slice(100,200),total:205}));await settle();
  assert.equal(e.chatLog.children.length,205);assert.equal(reads(calls).length,5);
});

test('ordinary pageshow does not duplicate initial synchronization',async()=>{
  const {calls,browser}=page();await settle();await browser.emit('pageshow',{persisted:false});
  assert.equal(reads(calls).length,1);
});

test('queued history waits for cached return when a send finishes off-page',async()=>{
  let reply;const {elements:e,calls,browser}=page(url=>url==='/api/chat'?new Promise(r=>reply=r):null);
  await settle();e.msgInput.value='question';await e.sendBtn.emit('click');await browser.emit('online');
  await browser.emit('pagehide',{persisted:true});reply(json({reply:'answer'}));await settle();
  assert.equal(reads(calls).length,1);
  await browser.emit('pageshow',{persisted:true});assert.equal(reads(calls).length,2);
  assert.equal(calls.filter(x=>x.method==='POST').length,1);
});

test('cached return reloads after credentials change before reading history',async()=>{
  const state=page(url=>url==='/api/chat'?json({reply:'answer',suggest_ticket:true}):null);
  await settle();state.elements.msgInput.value='initial';await state.elements.sendBtn.emit('click');
  const confirm=state.elements.chatLog.querySelector('.ct-btn');assert.ok(confirm);
  await state.browser.emit('pagehide',{persisted:true});
  state.storage.set('token','changed');await state.browser.emit('pageshow',{persisted:true});
  assert.equal(state.reloads,1);assert.equal(reads(state.calls).length,1);
  state.elements.msgInput.value='draft';await state.elements.sendBtn.emit('click');await confirm.emit('click');
  assert.equal(state.calls.filter(x=>x.method==='POST').length,1);
  assert.equal(state.elements.msgInput.value,'draft');
});

test('actual scripts initialize all pages, manual sync replaces and preserves draft',async()=>{
  const {elements:e,calls}=page(()=>null,rows); await settle();
  assert.deepEqual(contents(e.chatLog),rows.map(x=>x.content)); assert.equal(reads(calls).length,3);
  assert.ok(calls.filter(x=>x.url==='/api/me'||x.url.startsWith('/api/conversation?')).every(x=>x.headers.Authorization==='Bearer test-token'));
  assert.ok(calls.filter(x=>x.url==='/api/me'||x.url.startsWith('/api/conversation?')).every(x=>x.cache==='no-store'));
  assert.ok(reads(calls).every(x=>x.signal===reads(calls)[0].signal && x.signal.budget===10000));
  e.msgInput.value='draft'; await e.syncHistory.emit('click');
  assert.equal(e.msgInput.value,'draft'); assert.equal(e.chatLog.children.length,205);
  assert.equal(reads(calls).length,6); assert.equal(e.sendBtn.disabled,false);
});

test('later page blocks send and preserves old display until all pages complete',async()=>{
  let release; const {elements:e,calls}=page(url=>url.includes('offset=100')?new Promise(r=>release=r):null,rows);
  await settle(); assert.equal(e.chatLog.textContent,'welcome'); assert.equal(e.sendBtn.disabled,true);
  assert.match(e.connectionStatus.textContent,/已读取 100\/205 条/);
  e.msgInput.value='draft'; await e.sendBtn.emit('click');
  assert.equal(calls.some(x=>x.method==='POST'),false); assert.equal(e.msgInput.value,'draft');
  release(json({messages:rows.slice(100,200),total:205})); await settle();
  assert.equal(e.chatLog.children.length,205); assert.equal(e.sendBtn.disabled,false);
});

test('cancel button aborts paging, preserves draft and ignores late page without more reads',async()=>{
  let release,hold=true;
  const {elements:e,calls}=page(url=>hold&&url.includes('offset=100')?new Promise(r=>release=r):null,rows);
  await settle();assert.equal(e.cancelHistory.hidden,false);e.msgInput.value='draft';
  const signal=reads(calls)[0].signal;
  await e.cancelHistory.emit('click');assert.equal(signal.aborted,true);
  assert.equal(e.cancelHistory.hidden,true);assert.equal(e.sendBtn.disabled,false);
  assert.equal(e.msgInput.value,'draft');assert.equal(e.chatLog.textContent,'welcome');
  const count=calls.length,status=e.connectionStatus.textContent;
  release(json({messages:rows.slice(100,200),total:205}));await settle();
  assert.equal(calls.length,count);assert.equal(e.connectionStatus.textContent,status);
  hold=false;await e.syncHistory.emit('click');assert.equal(e.chatLog.children.length,205);
});

test('cancel during retry wait does not resume after the old timer fires',async()=>{
  const state=page(url=>url.startsWith('/api/conversation?')?json({},503):null);
  await settle();assert.equal(state.elements.cancelHistory.hidden,false);
  await state.elements.cancelHistory.emit('click');const count=state.calls.length;
  await state.retry();assert.equal(state.calls.length,count);assert.match(state.elements.connectionStatus.textContent,/已取消/);
});

test('cancel during final identity check prevents complete history from being displayed',async()=>{
  let ids=0,release;const {elements:e}=page(url=>url==='/api/me'&&++ids===2?new Promise(r=>release=r):null);
  await settle();await e.cancelHistory.emit('click');
  release(json({user:{id:'u'}}));await settle();
  assert.equal(e.chatLog.textContent,'welcome');assert.match(e.connectionStatus.textContent,/已取消/);
});

test('online event synchronizes while offline event and offline reads preserve draft',async()=>{
  const {elements:e,calls,browser,navigator}=page(); await settle();
  const count=reads(calls).length; e.msgInput.value='draft'; navigator.onLine=false;
  await browser.emit('offline'); await e.syncHistory.emit('click');
  assert.equal(reads(calls).length,count); assert.match(e.connectionStatus.textContent,/断开/);
  navigator.onLine=true; await browser.emit('online');
  assert.equal(reads(calls).length,count+1); assert.equal(e.msgInput.value,'draft');
});

test('quick reconnect aborts an old page read and starts fresh without waiting for it',async()=>{
  let release,hold=false;
  const history=rows.map(row=>({...row}));
  const state=page(url=>{
    if (hold && url.includes('offset=100') && !release) return new Promise(resolve=>release=resolve);
  },history);
  const {elements:e,calls,browser,navigator}=state;
  await settle();
  const original=e.chatLog.children[0];
  hold=true;
  const initialReads=reads(calls).length;
  await e.syncHistory.emit('click');
  const signal=reads(calls).at(-1).signal;
  e.msgInput.value='draft';
  navigator.onLine=false;
  await browser.emit('offline');
  assert.equal(signal.aborted,true);
  assert.equal(e.cancelHistory.hidden,true);
  assert.match(e.connectionStatus.textContent,/网络已断开/);
  assert.equal(e.chatLog.children[0],original);
  assert.deepEqual(contents(e.chatLog),rows.map(row=>row.content));
  const offlineReads=reads(calls).length;
  await e.syncHistory.emit('click');
  assert.equal(reads(calls).length,offlineReads);
  history[0]={...history[0],content:'updated while offline'};
  navigator.onLine=true;
  await browser.emit('online');
  assert.deepEqual(reads(calls).slice(initialReads).map(call=>new URLSearchParams(call.url.split('?')[1]).get('offset')),['0','100','0','100','200']);
  release(json({},401));
  await settle();
  assert.equal(e.reloginLink.hidden,true);
  assert.deepEqual(contents(e.chatLog),history.map(row=>row.content));
  assert.equal(e.msgInput.value,'draft');
  assert.match(e.connectionStatus.textContent,/历史已同步/);
  assert.equal(state.calls.filter(call=>call.method==='POST').length,0);
});

test('quick reconnect bypasses the old retry timer and never repeats its read',async()=>{
  let fail=true;
  const state=page(url=>fail&&url.startsWith('/api/conversation?')?json({},503):null);
  const {elements:e,calls,browser,navigator,timers}=state;
  await settle();
  assert.equal(timers.length,1);
  navigator.onLine=false;
  await browser.emit('offline');
  fail=false;
  navigator.onLine=true;
  await browser.emit('online');
  assert.equal(reads(calls).length,2);
  assert.match(e.connectionStatus.textContent,/历史已同步/);
  const count=calls.length;
  await state.retry();
  assert.equal(calls.length,count);
  assert.match(e.connectionStatus.textContent,/历史已同步/);
});

test('retry after a partial read restarts at zero and never paints the partial page',async()=>{
  let failed=false,release;
  const state=page(url=>{if(url.includes('offset=100')){
    if(!failed){failed=true;throw Error('network');}
    return new Promise(r=>release=r);
  }},rows);
  await settle(); assert.equal(state.elements.chatLog.textContent,'welcome');
  await state.retry();
  assert.match(state.elements.connectionStatus.textContent,/重试同步历史（2\/3）.*已读取 100\/205 条/);
  release(json({messages:rows.slice(100,200),total:205})); await settle();
  assert.deepEqual(reads(state.calls).map(x=>new URLSearchParams(x.url.split('?')[1]).get('offset')),['0','100','0','100','200']);
  assert.equal(state.elements.chatLog.children.length,205);
});

test('final history failure describes the last attempt and preserves display and draft',async()=>{
  const timeout=Object.assign(new Error('private timeout detail'),{name:'TimeoutError'});
  const service=json({detail:'private service detail'},503);
  const cases=[
    {failures:[service,service,timeout],message:/同步超时/},
    {failures:[timeout,timeout,service],message:/服务暂时异常/},
    {failures:[service,service,json({},422)],message:/历史同步失败/},
  ];
  for (const {failures,message} of cases) {
    let fail=false, attempt=0;
    const state=page(url=>{
      if (!fail || !url.startsWith('/api/conversation?')) return null;
      const result=failures[attempt++];
      if (result instanceof Error) throw result;
      return result;
    });
    const e=state.elements;
    await settle();
    const before=e.chatLog.textContent;
    e.msgInput.value='draft';
    fail=true;
    await e.syncHistory.emit('click');
    await state.retry();
    await state.retry();
    assert.equal(attempt,3);
    assert.match(e.connectionStatus.textContent,message);
    assert.doesNotMatch(e.connectionStatus.textContent,/private|重新登录/);
    assert.equal(e.chatLog.textContent,before);
    assert.equal(e.msgInput.value,'draft');
    assert.equal(e.syncHistory.disabled,false);
    fail=false;
    await e.syncHistory.emit('click');
    assert.match(e.connectionStatus.textContent,/历史已同步/);
  }
});

test('exhausted history changes ask the user to sync later and keep the displayed history',async()=>{
  const firstPage={messages:rows.slice(0,100),total:205,conversation_id:'first',history_revision:'before'};
  const secondPage={...firstPage,messages:rows.slice(100,200)};
  const cases=[
    {...secondPage,total:206},
    {...secondPage,conversation_id:'second'},
    {...secondPage,history_revision:'after'},
  ];
  for (const changedPage of cases) {
    let changing=false;
    let recovered=false;
    const recoveredRows=rows.map(row=>({...row,content:'recovered '+row.content}));
    const state=page(url=>{
      if (!url.startsWith('/api/conversation?')) return null;
      if (recovered) {
        const offset=Number(new URLSearchParams(url.split('?')[1]).get('offset'));
        return json({messages:recoveredRows.slice(offset,offset+100),total:recoveredRows.length,
          conversation_id:'recovered',history_revision:'stable'});
      }
      if (!changing) return null;
      return json(url.includes('offset=0&')?firstPage:changedPage);
    });
    const e=state.elements;
    await settle();
    e.msgInput.value='draft';
    changing=true;
    await e.syncHistory.emit('click');
    await state.retry();
    await state.retry();
    assert.equal(reads(state.calls).length,7);
    assert.equal(state.timers.length,0);
    assert.match(e.connectionStatus.textContent,/历史.*变化.*稍后.*同步历史/);
    assert.deepEqual(contents(e.chatLog),['saved']);
    assert.equal(e.msgInput.value,'draft');
    assert.equal(e.syncHistory.disabled,false);
    assert.equal(e.cancelHistory.hidden,true);
    assert.deepEqual(reads(state.calls).slice(1).map(call=>
      Number(new URLSearchParams(call.url.split('?')[1]).get('offset'))),[0,100,0,100,0,100]);
    changing=false;
    recovered=true;
    await e.syncHistory.emit('click');
    assert.match(e.connectionStatus.textContent,/历史已同步/);
    assert.deepEqual(contents(e.chatLog),recoveredRows.map(row=>row.content));
    assert.equal(e.msgInput.value,'draft');
    assert.equal(state.timers.length,0);
    assert.equal(state.calls.filter(call=>call.method==='POST').length,0);
  }
});

test('history body abort uses the active attempt timeout reason',async()=>{
  let fail=false;
  const state=page(url=>{
    if (!fail || !url.startsWith('/api/conversation?')) return null;
    return {ok:true,json:async()=>{
      Object.assign(state.timeouts.at(-1),{aborted:true,reason:{name:'TimeoutError'}});
      throw Object.assign(new Error('body aborted'),{name:'AbortError'});
    }};
  });
  await settle();
  fail=true;
  await state.elements.syncHistory.emit('click');
  await state.retry();
  await state.retry();
  assert.match(state.elements.connectionStatus.textContent,/同步超时/);
});

test('equal-sized history from another conversation forces a fresh read without mixing pages',async()=>{
  let readsStarted=0;
  const newRows=rows.map(row=>({...row,content:'new-'+row.content}));
  const state=page(url=>{
    if (!url.startsWith('/api/conversation?')) return null;
    const offset=Number(new URLSearchParams(url.split('?')[1]).get('offset'));
    const first=readsStarted++===0;
    const source=first?rows:newRows;
    return json({messages:source.slice(offset,offset+100),total:205,conversation_id:first?'first':'second'});
  });
  await settle();
  state.elements.msgInput.value='draft';
  assert.equal(state.elements.chatLog.textContent,'welcome');
  assert.equal(state.timers.length,1);
  await state.retry();
  assert.deepEqual(reads(state.calls).map(call=>new URLSearchParams(call.url.split('?')[1]).get('offset')),['0','100','0','100','200']);
  assert.deepEqual(contents(state.elements.chatLog),newRows.map(row=>row.content));
  assert.equal(state.elements.msgInput.value,'draft');
});

test('a changed history revision restarts paging even when conversation and count match',async()=>{
  let readsStarted=0;
  const edited=[{...rows[0],content:'edited first message'},...rows.slice(1)];
  const state=page(url=>{
    if (!url.startsWith('/api/conversation?')) return null;
    const offset=Number(new URLSearchParams(url.split('?')[1]).get('offset'));
    const first=readsStarted++===0;
    return json({messages:(first?rows:edited).slice(offset,offset+100),total:205,
      conversation_id:'same',history_revision:first?'before':'after'});
  });
  await settle();
  state.elements.msgInput.value='draft';
  assert.equal(state.elements.chatLog.children.length,0);
  await state.retry();
  assert.equal(readsStarted,5);
  assert.deepEqual(contents(state.elements.chatLog),edited.map(row=>row.content));
  assert.equal(state.elements.msgInput.value,'draft');
});

test('history change shows the next retry during the wait and allows cancellation',async()=>{
  let changing=false;
  const stableRows=rows.map(row=>({...row,content:'stable '+row.content}));
  const state=page(url=>{
    if (!url.startsWith('/api/conversation?')) return null;
    const offset=Number(new URLSearchParams(url.split('?')[1]).get('offset'));
    return json({
      messages:(changing?rows:stableRows).slice(offset,offset+100),
      total:rows.length,
      conversation_id:'same',
      history_revision:changing&&offset===0?'before':'after',
    });
  });
  await settle();
  const e=state.elements;
  e.msgInput.value='draft';
  const original=e.chatLog.children[0];
  changing=true;
  await e.syncHistory.emit('click');
  assert.match(e.connectionStatus.textContent,/历史.*变化.*1 秒后.*从首页.*2\/3/);
  assert.doesNotMatch(e.connectionStatus.textContent,/已读取/);
  await state.retry();
  assert.match(e.connectionStatus.textContent,/历史.*变化.*2 秒后.*从首页.*3\/3/);
  assert.equal(e.cancelHistory.hidden,false);
  await e.cancelHistory.emit('click');
  const count=state.calls.length;
  await state.retry();
  assert.equal(state.calls.length,count);
  assert.match(e.connectionStatus.textContent,/已取消/);
  assert.equal(e.chatLog.children[0],original);
  assert.deepEqual(contents(e.chatLog),stableRows.map(row=>row.content));
  assert.equal(e.msgInput.value,'draft');
  assert.equal(e.syncHistory.disabled,false);
  assert.equal(e.cancelHistory.hidden,true);
  changing=false;
  stableRows[0]={...stableRows[0],content:'updated after cancellation'};
  await e.syncHistory.emit('click');
  assert.match(e.connectionStatus.textContent,/历史已同步/);
  assert.deepEqual(contents(e.chatLog),stableRows.map(row=>row.content));
  assert.equal(e.msgInput.value,'draft');
  assert.deepEqual(reads(state.calls).slice(-3).map(call=>
    Number(new URLSearchParams(call.url.split('?')[1]).get('offset'))),[0,100,200]);
  assert.equal(state.timers.length,0);
  assert.equal(state.calls.filter(call=>call.method==='POST').length,0);
});

test('last page progress waits for final identity before reporting success',async()=>{
  let identities=0,release;
  const {elements:e}=page(url=>url==='/api/me'&&++identities===2?new Promise(r=>release=r):null);
  await settle(); assert.match(e.connectionStatus.textContent,/已读取 1\/1 条.*正在核对身份/);
  assert.equal(e.chatLog.textContent,'welcome');
  release(json({user:null}));await settle();
  assert.match(e.connectionStatus.textContent,/重新登录/);assert.equal(e.chatLog.textContent,'welcome');
});

test('empty history preserves the display, draft and any unresolved send',async()=>{
  for (const uncertain of [false,true]) {
    let empty=false;
    const state=page(url=>{
      if(url==='/api/chat')return json({},503);
      if(empty&&url.startsWith('/api/conversation?'))return json({messages:[],total:0});
    });
    const {elements:e,calls,timers}=state;
    await settle();
    if (uncertain) {
      e.msgInput.value='unconfirmed';
      await e.sendBtn.emit('click');
    }
    const before=e.chatLog.textContent;
    e.msgInput.value='draft';
    empty=true;
    await e.syncHistory.emit('click');
    assert.match(e.connectionStatus.textContent,/未读取到已保存的历史.*保留/);
    if(uncertain){
      assert.match(e.connectionStatus.textContent,/勿重复提交/);
      assert.match(e.uncertainTexts.textContent,/unconfirmed/);
    }
    assert.equal(e.chatLog.textContent,before);
    assert.equal(e.msgInput.value,'draft');
    assert.equal(e.syncHistory.disabled,false);
    assert.equal(e.reloginLink.hidden,true);
    assert.equal(timers.length,0);
    assert.equal(calls.filter(x=>x.method==='POST').length,Number(uncertain));
    empty=false;
    await e.syncHistory.emit('click');
    assert.match(e.connectionStatus.textContent,/已同步/);
  }
});

test('uncertain POST is never retried and its text survives full history sync',async()=>{
  const {elements:e,calls}=page(url=>url==='/api/chat'?json({},503):null); await settle();
  e.msgInput.value='unconfirmed'; await e.sendBtn.emit('click');
  assert.equal(e.uncertainQuestions.hidden,false); assert.match(e.uncertainTexts.textContent,/unconfirmed/);
  e.msgInput.value='new draft'; await e.syncHistory.emit('click');
  assert.match(e.uncertainTexts.textContent,/unconfirmed/); assert.equal(e.msgInput.value,'new draft');
  assert.equal(calls.filter(x=>x.method==='POST').length,1);
});

test('online sync during a write is deferred and send cannot duplicate',async()=>{
  let release; const {elements:e,calls,browser}=page(url=>url==='/api/chat'?new Promise(r=>release=r):null);
  await settle(); e.msgInput.value='question'; await e.sendBtn.emit('click');
  const count=reads(calls).length; await browser.emit('online'); e.msgInput.value='next draft'; await e.sendBtn.emit('click');
  assert.equal(reads(calls).length,count); assert.equal(calls.filter(x=>x.method==='POST').length,1);
  release(json({reply:'answer',sources:[],trace:[]})); await settle();
  assert.equal(reads(calls).length,count+1); assert.equal(e.msgInput.value,'next draft');
});

test('final identity mismatch cannot repaint history and is not retried',async()=>{
  let identities=0; const {elements:e,calls,timers}=page(url=>url==='/api/me'?json({user:{id:++identities===1?'u':'other'}}):null);
  await settle(); assert.equal(e.chatLog.textContent,'welcome'); assert.match(e.connectionStatus.textContent,/重新登录/);
  assert.equal(timers.length,0); assert.equal(reads(calls).length,1); assert.equal(e.sendBtn.disabled,true);
  assert.equal(e.reloginLink.hidden,false);
});

for (const status of [401,403]) {
  test('HTTP '+status+' during paging stops retries and keeps display',async()=>{
    const {elements:e,calls,timers}=page(url=>url.startsWith('/api/conversation?')?json({},status):null);
    await settle(); assert.equal(e.chatLog.textContent,'welcome'); assert.match(e.connectionStatus.textContent,/重新登录/);
    assert.equal(reads(calls).length,1); assert.equal(timers.length,0); assert.equal(e.syncHistory.disabled,true);
    assert.equal(e.reloginLink.hidden,false);
  });
}

test('expired identity keeps existing display, draft and uncertain text and locks existing writes',async()=>{
  let expired=false, sends=0;
  const {elements:e,calls,browser,fillAndSend}=page(url=>{
    if(url==='/api/me'&&expired)return json({user:null});
    if(url==='/api/chat')return ++sends===1?json({reply:'answer',suggest_ticket:true}):json({},503);
  });
  await settle();assert.equal(e.reloginLink.hidden,true);
  e.msgInput.value='first';await e.sendBtn.emit('click');const confirm=e.chatLog.querySelector('.ct-btn.primary');assert.ok(confirm);
  e.msgInput.value='unconfirmed';await e.sendBtn.emit('click');
  e.msgInput.value='draft';const before=e.chatLog.textContent;expired=true;
  await e.syncHistory.emit('click');
  assert.equal(e.reloginLink.hidden,false);assert.equal(e.sendBtn.disabled,true);assert.equal(confirm.disabled,true);
  const count=calls.length;await e.sendBtn.emit('click');await confirm.emit('click');await browser.emit('online');await browser.emit('offline');
  fillAndSend('suggested question');await settle();
  assert.equal(calls.length,count);assert.match(e.connectionStatus.textContent,/重新登录/);
  assert.equal(e.chatLog.textContent,before);assert.equal(e.msgInput.value,'draft');assert.match(e.uncertainTexts.textContent,/unconfirmed/);
});

test('expired page copies the current draft and each uncertain question without navigation or requests',async()=>{
  let expired=false;
  const {elements:e,calls,browser,navigator}=page(url=>{
    if(url==='/api/me'&&expired)return json({user:null});
    if(url==='/api/chat')return json({},503);
  });
  const copied=[];
  navigator.clipboard={writeText:async text=>copied.push(text)};
  await settle();
  assert.equal(e.copyUnsaved.hidden,true);
  for(const question of ['问题一\n第二行','问题二']){
    e.msgInput.value=question;
    await e.sendBtn.emit('click');
  }
  expired=true;
  await e.syncHistory.emit('click');
  e.msgInput.value='  最新草稿\n保留换行  ';
  assert.equal(e.copyUnsaved.hidden,false);
  const count=calls.length;
  await e.copyUnsaved.emit('click');
  assert.deepEqual(copied,['未发送草稿\n  最新草稿\n保留换行  \n\n发送结果待核对\n问题一\n第二行\n\n问题二']);
  assert.match(e.copyUnsavedStatus.textContent,/已复制/);
  assert.equal(e.msgInput.value,'  最新草稿\n保留换行  ');
  assert.equal(e.uncertainTexts.children.length,2);
  assert.equal(calls.length,count);
  assert.equal(browser.location.href,'/');
});

test('expired ticket reply can be copied with other unfinished ticket drafts', async () => {
  const tickets = [
    {id:'T-20', status:'open', description:'导出失败'},
    {id:'T-21', status:'open', description:'无法打印'},
  ];
  const {elements:e, calls, navigator} = page(url => {
    if (url === '/api/tickets') return json({tickets, total:2, pages:1});
    if (url === '/api/tickets/T-21/messages') return json({}, 401);
    const ticket = tickets.find(ticket => url === '/api/tickets/' + ticket.id);
    if (ticket) return json({ticket});
    return null;
  });
  const copied = [];
  navigator.clipboard = {writeText: async text => copied.push(text)};
  await settle();
  await e.openMyTickets.emit('click');
  await e.ticketList.children[0].children[1].emit('click');
  e.ticketMessage.value = '导出日志\n第 4 行仍报错';
  await e.ticketMessage.emit('input');
  await e.backToTickets.emit('click');
  await e.ticketList.children[1].children[1].emit('click');
  e.ticketMessage.value = '  打印重试后仍是白纸  ';
  await e.ticketMessage.emit('input');
  await e.ticketCompose.emit('submit');
  assert.match(e.ticketMessageStatus.textContent, /复制未保存内容/);
  await e.closeTickets.emit('click');
  const count = calls.length;
  await e.copyUnsaved.emit('click');
  assert.deepEqual(copied, ['工单 #T-20 未发送留言\n导出日志\n第 4 行仍报错\n\n工单 #T-21 留言发送结果待核对\n  打印重试后仍是白纸  ']);
  assert.equal(calls.length, count);
});

test('expired page selects a manual copy fallback when clipboard access is denied or unavailable',async()=>{
  for(const clipboard of [undefined,{writeText:async()=>{throw Error('denied');}}]){
    const {elements:e,navigator}=page(url=>url==='/api/me'?json({user:null}):null);
    navigator.clipboard=clipboard;
    await settle();
    e.msgInput.value='草稿';
    await e.copyUnsaved.emit('click');
    assert.equal(e.copyUnsavedText.hidden,false);
    assert.equal(e.copyUnsavedText.value,'未发送草稿\n草稿');
    assert.equal(e.copyUnsavedText.selected,true);
    assert.match(e.copyUnsavedStatus.textContent,/手动复制/);
    assert.match(e.connectionStatus.textContent,/重新登录/);
  }
});

test('expired page with only whitespace does not write to the clipboard',async()=>{
  const {elements:e,navigator}=page(url=>url==='/api/me'?json({user:null}):null);
  let writes=0;
  navigator.clipboard={writeText:async()=>{writes++;}};
  await settle();
  e.msgInput.value=' \n ';
  await e.copyUnsaved.emit('click');
  assert.equal(writes,0);
  assert.equal(e.copyUnsavedText.hidden,true);
  assert.match(e.copyUnsavedStatus.textContent,/没有可复制/);
});

test('editing an expired draft clears the previous copy feedback and manual text',async()=>{
  const {elements:e,navigator}=page(url=>url==='/api/me'?json({user:null}):null);
  const writes=[];
  navigator.clipboard={writeText:async text=>{writes.push(text);throw Error('denied');}};
  await settle();
  e.msgInput.value='旧草稿';
  await e.copyUnsaved.emit('click');
  assert.equal(e.copyUnsavedText.hidden,false);
  e.msgInput.value='新草稿';
  await e.msgInput.emit('input');
  assert.equal(e.copyUnsavedStatus.textContent,'');
  assert.equal(e.copyUnsavedText.hidden,true);
  assert.equal(e.copyUnsavedText.value,'');
  await e.copyUnsaved.emit('click');
  assert.deepEqual(writes,['未发送草稿\n旧草稿','未发送草稿\n新草稿']);
  assert.equal(e.copyUnsavedText.value,'未发送草稿\n新草稿');
});

test('late clipboard completion cannot show feedback for an edited draft',async()=>{
  for (const denied of [false,true]) {
    const {elements:e,navigator}=page(url=>url==='/api/me'?json({user:null}):null);
    let complete;
    navigator.clipboard={writeText:()=>new Promise((resolve,reject)=>{
      complete=denied?()=>reject(Error('denied')):resolve;
    })};
    await settle();
    e.msgInput.value='旧草稿';
    await e.copyUnsaved.emit('click');
    assert.equal(e.copyUnsaved.disabled,true);
    e.msgInput.value='新草稿';
    await e.msgInput.emit('input');
    complete();
    await settle();
    assert.equal(e.copyUnsavedStatus.textContent,'');
    assert.equal(e.copyUnsavedText.hidden,true);
    assert.equal(e.copyUnsavedText.focused,undefined);
    assert.equal(e.copyUnsaved.disabled,false);
  }
});

test('a late uncertain question invalidates the expired page copy feedback',async()=>{
  let sends=0, reply;
  const {elements:e,navigator}=page((url, options)=>{
    if(url==='/api/chat')return ++sends===1?json({reply:'answer',suggest_ticket:true}):new Promise(resolve=>reply=resolve);
    if(url==='/api/tickets' && options.method==='POST')return json({},401);
  });
  const copied=[];
  navigator.clipboard={writeText:async text=>copied.push(text)};
  await settle();
  e.msgInput.value='first';
  await e.sendBtn.emit('click');
  const confirm=e.chatLog.querySelector('.ct-btn.primary');
  e.msgInput.value='待核对原文';
  await e.sendBtn.emit('click');
  await confirm.emit('click');
  e.msgInput.value='草稿';
  await e.copyUnsaved.emit('click');
  assert.match(e.copyUnsavedStatus.textContent,/已复制/);
  reply(json({},503));
  await settle();
  assert.equal(e.copyUnsavedStatus.textContent,'');
  await e.copyUnsaved.emit('click');
  assert.deepEqual(copied,['未发送草稿\n草稿','未发送草稿\n草稿\n\n发送结果待核对\n待核对原文']);
});

test('ticket 401 locks identity and cancels a history request already in flight',async()=>{
  let hold=false,release;
  const {elements:e,calls}=page((url, options)=>{
    if(url==='/api/chat')return json({reply:'answer',suggest_ticket:true});
    if(url==='/api/tickets' && options.method==='POST')return json({},401);
    if(hold&&url.startsWith('/api/conversation?'))return new Promise(r=>release=r);
  });
  await settle();e.msgInput.value='question';await e.sendBtn.emit('click');
  const confirm=e.chatLog.querySelector('.ct-btn.primary');hold=true;await e.syncHistory.emit('click');
  const request=reads(calls).at(-1);await confirm.emit('click');
  assert.equal(request.signal.aborted,true);assert.equal(e.reloginLink.hidden,false);assert.equal(confirm.disabled,true);
  release(json({messages:[{role:'user',content:'late'}],total:1}));await settle();
  assert.doesNotMatch(e.chatLog.textContent,/late/);assert.match(e.connectionStatus.textContent,/重新登录/);
});

test('chat 401 keeps the question and leaves send disabled after the request finishes',async()=>{
  const {elements:e,calls}=page(url=>url==='/api/chat'?json({},401):null);
  await settle();e.msgInput.value='question';await e.sendBtn.emit('click');
  assert.equal(e.reloginLink.hidden,false);assert.equal(e.sendBtn.disabled,true);
  assert.match(e.uncertainTexts.textContent,/question/);assert.match(e.connectionStatus.textContent,/重新登录/);
  e.msgInput.value='draft';await e.sendBtn.emit('click');
  assert.equal(calls.filter(x=>x.method==='POST').length,1);assert.equal(e.msgInput.value,'draft');
});

test('ticket 403 retains the confirmation without classifying it as session expiry',async()=>{
  const {elements:e}=page((url, options)=>url==='/api/chat'?json({reply:'answer',suggest_ticket:true}):url==='/api/tickets' && options.method==='POST'?json({},403):null);
  await settle();e.msgInput.value='question';await e.sendBtn.emit('click');
  const confirm=e.chatLog.querySelector('.ct-btn.primary');await confirm.emit('click');
  assert.equal(e.reloginLink.hidden,true);assert.equal(e.sendBtn.disabled,false);
  assert.equal(confirm.disabled,false);assert.equal(e.chatLog.querySelector('.ct-btn.primary'),confirm);
});

test('exhausted page failures preserve old messages and permit manual sync',async()=>{
  let fail=false; const state=page(url=>fail&&url.startsWith('/api/conversation?')?json({},503):null);
  await settle(); const before=state.elements.chatLog.textContent; fail=true;
  await state.elements.syncHistory.emit('click'); await state.retry(); await state.retry();
  assert.match(state.elements.connectionStatus.textContent,/同步失败/);
  assert.equal(state.elements.chatLog.textContent,before); assert.equal(state.elements.syncHistory.disabled,false);
  fail=false; await state.elements.syncHistory.emit('click');
  assert.match(state.elements.connectionStatus.textContent,/历史已同步/);
});

test('submitting a suggested ticket confirms the draft and opens its detail', async () => {
  const ticket = {id: 'T-1', description: '导出失败', status: 'pending_confirm'};
  let stored = false;
  const {elements: e, calls} = page((url, options) => {
    if (url === '/api/chat') return json({reply: '需要人工跟进', suggest_ticket: true});
    if (url === '/api/tickets' && options.method === 'POST') {
      stored = true;
      return json({ticket});
    }
    if (url === '/api/tickets/confirm') {
      assert.deepEqual(JSON.parse(options.body), {ticket_id: 'T-1'});
      ticket.status = 'open';
      return json({ticket});
    }
    if (url === '/api/tickets/T-1' && stored) return json({ticket});
  });
  await settle();
  e.msgInput.value = ticket.description;
  await e.sendBtn.emit('click');
  await e.chatLog.querySelector('.ct-btn.primary').emit('click');
  assert.match(e.ticketDetail.textContent, /T-1.*待处理.*导出失败/);
  assert.ok(calls.filter(call => call.url.startsWith('/api/tickets'))
    .every(call => call.headers.Authorization === 'Bearer test-token'));
});

test('a saved draft stays visible and can be submitted from my tickets', async () => {
  const ticket = {id: 'T-2', description: '激活失败', status: 'pending_confirm'};
  const {elements: e} = page(url => {
    if (url === '/api/tickets/confirm') {
      ticket.status = 'open';
      return json({ticket});
    }
    if (url === '/api/tickets') return json({tickets: [ticket], total: 1, page: 1, pages: 1});
  });
  await settle();
  await e.openMyTickets.emit('click');
  assert.match(e.ticketList.textContent, /待确认/);
  await e.ticketList.children[0].children[2].emit('click');
  assert.match(e.ticketList.textContent, /待处理/);
});

test('creating and switching conversations isolates history, drafts and newly sent messages', async () => {
  const conversations = [{id: 'first', title: '问题一'}];
  const histories = {first: [{role: 'user', content: '第一条会话原文'}], second: []};
  const {elements: e, calls} = page((url, options) => {
    if (url === '/api/conversations' && options.method === 'POST') {
      const item = {id: 'second', title: ''};
      conversations.unshift(item);
      return json(item, 201);
    }
    if (url === '/api/conversations') return json({conversations});
    if (url.startsWith('/api/conversation?')) {
      const id = new URLSearchParams(url.split('?')[1]).get('conversation_id');
      return json({messages: histories[id], total: histories[id].length, conversation_id: id});
    }
  });
  await settle();
  assert.match(e.chatLog.textContent, /第一条会话原文/);
  e.msgInput.value = '第一条会话草稿';
  await e.createConversation.emit('click');
  assert.doesNotMatch(e.chatLog.textContent, /第一条会话原文/);
  assert.equal(e.msgInput.value, '');
  e.msgInput.value = '第二条会话的新问题';
  await e.sendBtn.emit('click');
  const sent = calls.find(call => call.url === '/api/chat');
  const {request_id, ...sentMessage} = JSON.parse(sent.body);
  assert.match(request_id, /^[a-f0-9-]+$/);
  assert.deepEqual(sentMessage, {message: '第二条会话的新问题', conversation_id: 'second'});
  await e.conversationList.children[1].emit('click');
  assert.match(e.chatLog.textContent, /第一条会话原文/);
  assert.doesNotMatch(e.chatLog.textContent, /第二条会话的新问题/);
  assert.equal(e.msgInput.value, '第一条会话草稿');
});

test('opening a history result selects its conversation and exact message while preserving the other draft', async () => {
  const first = [{id:'first-q',role:'user',content:'正在编辑另一件事'}];
  const later = [
    {id:'old-q',role:'user',content:'旧报错 E201'},
    {id:'target-a',role:'assistant',question_message_id:'old-q',content:'检查共享目录'},
    {id:'latest-q',role:'user',content:'最近询问'},
  ];
  const {elements:e, calls, openHistoryMessage} = page((url) => {
    if (url === '/api/conversations') return json({conversations:[{id:'first',title:'当前'}, {id:'second',title:'排查'}]});
    if (url.startsWith('/api/conversation?')) {
      const id = new URLSearchParams(url.split('?')[1]).get('conversation_id');
      const messages = id === 'first' ? first : later;
      return json({messages,total:messages.length,conversation_id:id,history_revision:id});
    }
    if (url.startsWith('/api/tickets?conversation_id=')) return json({tickets:[],total:0});
    return null;
  });
  await settle();
  e.msgInput.value = '当前未发送的草稿';
  assert.equal(typeof openHistoryMessage, 'function');
  openHistoryMessage('second','target-a','排查');
  await settle();
  assert.equal(e.conversationSelect.value, 'second');
  const selected = e.chatLog.querySelectorAll('.msg').map(node => node.querySelector('.body') || node)
    .find(node => node['data-history-target'] === 'true');
  assert.ok(selected?.focused);
  assert.match(selected.textContent, /检查共享目录/);
  assert.equal(calls.some(call => call.url === '/api/chat'), false);
  await e.conversationList.children[0].emit('click');
  assert.equal(e.msgInput.value, '当前未发送的草稿');
});


test('the answer history entry stays closed while a newer reply is in flight', async () => {
  let finishReply;
  const reply = new Promise(resolve => { finishReply = resolve; });
  const rows = [
    {id:'previous-user',role:'user',content:'之前的问题'},
    {id:'previous-answer',role:'assistant',content:'之前保存的解法'},
  ];
  const {elements:e, historyOpens} = page(url => {
    if (url === '/api/conversations') return json({conversations:[{id:'first',title:'排查'}]});
    if (url.startsWith('/api/conversation?')) {
      return json({messages:rows,total:rows.length,conversation_id:'first',history_revision:'first'});
    }
    if (url === '/api/chat') return reply;
  });
  await settle();
  const answerButton = e.chatLog.querySelector('.answer-save-history');
  e.msgInput.value = '正在提交的下一问';
  await e.sendBtn.emit('click');
  assert.equal(answerButton.disabled, true);
  await answerButton.emit('click');
  assert.equal(historyOpens.length, 0);
  finishReply(json({reply:'继续排查', sources:[], trace:[]}));
  await settle();
  assert.equal(answerButton.disabled, false);
  await answerButton.emit('click');
  assert.equal(historyOpens[0]?.message_id, 'previous-answer');
});

test('customer can open a ticket and read its description, evidence and replies', async () => {
  const ticket = {id: 'T-20', status: 'open', description: '无法导出', evidence: '导出指南',
    reply_timeline: {items: [{replier: '客服', content: '已收到'}]}};
  const {elements: e, calls} = page(url => {
    if (url === '/api/tickets') return json({tickets: [ticket], total: 1, pages: 1});
    if (url === '/api/tickets/T-20') return json({ticket});
  });
  await settle();
  await e.openMyTickets.emit('click');
  await e.ticketList.children[0].children[1].emit('click');
  assert.equal(e.ticketDetailView.hidden, false);
  assert.match(e.ticketDetail.textContent, /无法导出/);
  assert.match(e.ticketDetail.textContent, /导出指南/);
  assert.match(e.ticketDetail.textContent, /客服：已收到/);
  assert.equal(calls.find(call => call.url === '/api/tickets/T-20').headers.Authorization, 'Bearer test-token');
});

test('conversation tickets attach to their original answer and open the shared drawer', async () => {
  const ticket = {id: 'T-21', message_id: 'a1', status: 'open', description: '无法导出', evidence: '导出指南'};
  const {elements: e} = page(url => {
    if (url === '/api/conversations') return json({conversations: [{id: 'a', title: '导出'}, {id: 'b', title: '退款'}]});
    if (url === '/api/tickets?conversation_id=a&page=1&page_size=100&include_handoffs=1') return json({tickets: [ticket]});
    if (url === '/api/tickets?conversation_id=b&page=1&page_size=100&include_handoffs=1') return json({tickets: []});
    if (url === '/api/tickets/T-21') return json({ticket});
    if (url.startsWith('/api/conversation?') && url.includes('conversation_id=b')) {
      return json({messages:[{id:'b1', role:'assistant', content:'退款说明'}],total:1,conversation_id:'b'});
    }
  }, [{id:'a1',role:'assistant',content:'导出说明'}]);
  await settle();
  assert.match(e.conversationTickets.textContent, /本会话工单（1）/);
  const card = e.chatLog.querySelector('.ticket-card');
  assert.match(card.textContent, /无法导出.*T-21.*待处理/);
  await card.emit('click');
  assert.equal(e.ticketDrawer.open, true);
  assert.match(e.ticketDetail.textContent, /导出指南/);
  await e.closeTickets.emit('click');
  await e.conversationList.children[1].emit('click');
  assert.equal(e.conversationTickets.hidden, true);
  assert.equal(e.chatLog.querySelector('.ticket-card'), null);
  await e.conversationList.children[0].emit('click');
  assert.match(e.chatLog.querySelector('.ticket-card').textContent, /T-21/);
});

test('an interrupted stream keeps the question for recovery and never resubmits it', async () => {
  let first = true;
  const {elements: e, calls} = page(url => {
    if (url === '/health') return json({stream:true});
    if (url === '/api/chat/stream') {
      return {ok:true, body:{getReader:() => ({read:async () => {
        if (!first) return {done:true};
        first = false;
        return {done:false, value:new TextEncoder().encode('event: delta\ndata: {"text":"部分回答"}\n\n')};
      }})}};
    }
    return null;
  });
  await settle();
  e.msgInput.value = '怎么导出';
  await e.sendBtn.emit('click');
  assert.equal(calls.filter(call => call.url === '/api/chat/stream').length, 1);
  assert.equal(calls.filter(call => call.url === '/api/chat').length, 0);
  assert.equal(e.chatLog.querySelector('.rating-helpful'), null);
  assert.equal(e.uncertainTexts.textContent, '怎么导出');
});

test('an unsupported stream route can safely fall back to one ordinary request', async () => {
  const {elements: e, calls} = page(url => {
    if (url === '/health') return json({stream:true});
    if (url === '/api/chat/stream') return json({},404);
    return null;
  });
  await settle();
  e.msgInput.value = '怎么导出';
  await e.sendBtn.emit('click');
  assert.equal(calls.filter(call => call.url === '/api/chat/stream').length, 1);
  assert.equal(calls.filter(call => call.url === '/api/chat').length, 1);
  assert.equal(e.uncertainTexts.textContent, '');
});
test('AI recommendations use the same handoff as the customer entry point', async () => {
  const {elements: e, calls} = page(url => {
    if (url === '/api/chat') return json({reply:'建议人工确认',sources:[],suggest_ticket:true,message_id:'a1',conversation_id:'c1'});
    if (url === '/api/chat/handoff') return json({ticket:{id:'T-1', status:'open'},created:true});
    if (url === '/api/tickets?conversation_id=c1&page=1&page_size=100&include_handoffs=1') return json({tickets:[]});
    return null;
  });
  await settle();
  e.msgInput.value = '无法导出';
  await e.sendBtn.emit('click');
  assert.equal(e.chatLog.querySelector('.ct-btn.primary'), null);
  const recommendation = e.chatLog.querySelector('.answer-handoff');
  assert.match(recommendation.textContent, /建议/);
  await recommendation.emit('click');
  await e.confirmHandoff.emit('click');
  assert.deepEqual(JSON.parse(calls.find(call => call.url === '/api/chat/handoff').body),
    {conversation_id:'c1',message_id:'a1',description:'无法导出',include_recent_context:true});
});
test('first-turn recovery binds handoff to the saved conversation after a lost completion', async () => {
  let saved = false;
  const question = '首次导出失败';
  const {elements:e, calls} = page((url, options) => {
    if (url === '/health') return json({stream:true});
    if (url === '/api/chat/stream') {
      saved = true;
      return {ok:true, body:{getReader:() => ({read:async () => ({done:true})})}};
    }
    if (url.startsWith('/api/conversation?')) return json(saved ? {
      conversation_id:'recovered-c1', history_revision:'v1', total:2, messages:[
        {id:'question1',role:'user',content:question},
        {id:'answer1',role:'assistant',content:'检查配置',question_message_id:'question1'},
      ],
    } : {messages:[],total:0});
    if (url === '/api/conversations' && options.method === 'POST') return json({id:'wrong-new-conversation'});
    if (url === '/api/chat/handoff') return json({ticket:{id:'T1',status:'open'},created:true});
    if (url === '/api/tickets?conversation_id=recovered-c1&page=1&page_size=100&include_handoffs=1') return json({tickets:[]});
    return null;
  }, []);
  await settle();
  e.msgInput.value = question;
  await e.sendBtn.emit('click');
  await e.syncHistory.emit('click');
  const answerHandoff = e.chatLog.querySelector('.answer-handoff');
  assert.ok(answerHandoff);
  await answerHandoff.emit('click');
  await e.confirmHandoff.emit('click');
  assert.deepEqual(JSON.parse(calls.find(call => call.url === '/api/chat/handoff').body),
    {conversation_id:'recovered-c1', message_id:'answer1', description:question, include_recent_context:true});
  assert.ok(!calls.some(call => call.url === '/api/conversations' && call.method === 'POST'));
});
test('customer can omit earlier conversation details from a selected handoff', async () => {
  const {elements:e, calls} = page(url => {
    if (url === '/api/conversations') return json({conversations:[{id:'c1',title:'导出'}]});
    if (url === '/api/chat/handoff') return json({ticket:{id:'T1',status:'open'},created:true});
    if (url === '/api/tickets?conversation_id=c1&page=1&page_size=100&include_handoffs=1') return json({tickets:[]});
    return null;
  }, [
    {id:'q1',role:'user',content:'已经换过目录'},
    {id:'a1',role:'assistant',content:'建议核对磁盘空间'},
    {id:'q2',role:'user',content:'还是不行'},
    {id:'a2',role:'assistant',question_message_id:'q2',content:'请联系人工客服'},
  ]);
  await settle();
  await e.chatLog.querySelectorAll('.answer-handoff').at(-1).emit('click');
  assert.equal(e.handoffRecentLabel.hidden, false);
  assert.equal(e.handoffIncludeRecent.checked, true);
  e.handoffIncludeRecent.checked = false;
  await e.confirmHandoff.emit('click');
  assert.deepEqual(JSON.parse(calls.find(call => call.url === '/api/chat/handoff').body),
    {conversation_id:'c1',message_id:'a2',description:'还是不行'});
});

test('customer ticket messages reuse retry IDs, preserve drafts and mark staff replies read per account', async () => {
  const ticket = {
    id:'T-40', description:'导出失败', status:'in_progress',
    replies:[{replier:'客服', source:'human', content:'请补充版本号', at:10}],
  };
  let attempts = 0;
  const {elements:e, storage, calls} = page((url, options) => {
    if (url === '/api/tickets') return json({tickets:[ticket], total:1, pages:1});
    if (url === '/api/tickets/T-40') return json({ticket:{...ticket, reply_timeline:{items:ticket.replies}}});
    if (url === '/api/tickets/T-40/messages') {
      if (++attempts === 1) return json({}, 503);
      ticket.replies.push({source:'customer', replier:'客户', content:JSON.parse(options.body).content, at:15});
      return json({saved:true});
    }
  });
  await e.openMyTickets.emit('click');
  assert.match(e.ticketList.textContent, /新回复/);
  await e.ticketList.children[0].children[1].emit('click');
  assert.equal(e.ticketCompose.hidden, false);
  assert.equal(storage.get('support-ticket-read:u:T-40'), '1');
  e.ticketMessage.value = '版本 1.2\n复现时选择 PDF';
  await e.ticketMessage.emit('input');
  await e.ticketCompose.emit('submit');
  assert.match(e.ticketMessageStatus.textContent, /可重试/);
  await e.closeTickets.emit('click');
  await e.openMyTickets.emit('click');
  assert.doesNotMatch(e.ticketList.textContent, /新回复/);
  await e.ticketList.children[0].children[1].emit('click');
  assert.equal(e.ticketMessage.value, '版本 1.2\n复现时选择 PDF');
  await e.ticketCompose.emit('submit');
  assert.equal(e.ticketMessage.value, '');
  assert.match(e.ticketDetail.querySelector('.ticket-reply.customer').textContent, /版本 1.2\n复现时选择 PDF/);
  const writes = calls.filter(call => call.url.endsWith('/messages')).map(call => JSON.parse(call.body));
  assert.match(writes[0].request_id, /^[0-9a-f]{32}$/);
  assert.deepEqual(writes[1], writes[0]);
  ticket.status = 'resolved';
  await e.refreshTicketDetail.emit('click');
  assert.equal(e.ticketCompose.hidden, false);
  assert.match(e.sendTicketMessage.textContent, /重新打开工单并发送/);
});

test('Chinese IME confirmation stays in the chat draft and subsequent Enter sends', async () => {
  const {elements:e, calls} = page();
  await settle();
  e.msgInput.value = '导出失败';
  await e.msgInput.emit('keydown', {key:'Enter', isComposing:true});
  await e.msgInput.emit('keydown', {key:'Enter', keyCode:229});
  assert.ok(!calls.some(call => call.url === '/api/chat'));
  assert.equal(e.msgInput.value, '导出失败');
  await e.msgInput.emit('keydown', {key:'Enter'});
  assert.equal(calls.filter(call => call.url === '/api/chat').length, 1);
});

test('customer can open authorized sources and gets a scoped error for unavailable sources', async () => {
  const {elements:e, calls} = page(url => {
    if (url === '/api/sources/k1') return json({title:'专业版手册', content:'<p>原文按纯文本显示</p>'});
    if (url === '/api/sources/k2') return json({detail:'来源不存在'}, 404);
  }, [{id:'a1',role:'assistant',content:'参见资料',sources:[
    {id:'k1',kind:'manual',title:'手册'},
    {id:'k2',kind:'faq',title:'旧版手册'},
  ]}]);
  await settle();
  const [first, second] = e.chatLog.querySelectorAll('.src-chip');
  await first.emit('click');
  assert.equal(e.sourceDrawer.open, true);
  assert.equal(e.sourceContent.textContent, '<p>原文按纯文本显示</p>');
  assert.equal(calls.find(call => call.url === '/api/sources/k1').headers.Authorization, 'Bearer test-token');
  await e.closeSource.emit('click');
  await second.emit('click');
  assert.match(e.sourceContent.textContent, /无权访问/);
});

test('source reader finds literal excerpts without changing links or requesting the source again', async () => {
  const {elements:e, calls} = page(url => {
    if (url === '/api/sources/k1') return json({title:'排查手册', content:'概览\nError [E201]\nhttps://redis.io/docs/[e201]\n<E201>'});
    if (url === '/api/sources/k2') return json({title:'配置手册', content:'其他内容'});
  }, [{id:'a1',role:'assistant',content:'参考资料',sources:[
    {id:'k1',kind:'manual',title:'排查'}, {id:'k2',kind:'manual',title:'配置'},
  ]}]);
  await settle();
  const [first, second] = e.chatLog.querySelectorAll('.src-chip');
  await first.emit('click');
  assert.ok(e.sourceSearch, 'the loaded source should provide manual search');
  e.sourceQuery.value = '[e201]';
  await e.sourceSearch.emit('submit');
  const marks = e.sourceContent.querySelectorAll('.source-match');
  assert.equal(marks.length, 2);
  assert.equal(marks[0].textContent, '[E201]');
  assert.equal(marks[0]['aria-current'], 'true');
  assert.equal(e.sourceContent.children.find(node => node.tag === 'a').href, 'https://redis.io/docs/[e201]');
  assert.match(e.sourceStatus.textContent, /第 1 \/ 2/);
  await e.sourceNext.emit('click');
  assert.equal(marks[1]['aria-current'], 'true');
  await e.sourcePrevious.emit('click');
  assert.equal(marks[0]['aria-current'], 'true');
  assert.equal(calls.filter(call => call.url === '/api/sources/k1').length, 1);
  e.sourceQuery.value = '[different]';
  await e.sourceSearch.emit('submit');
  assert.match(e.sourceStatus.textContent, /没有找到/);
  assert.equal(e.sourceNext.disabled, true);
  assert.equal(e.sourceContent.querySelectorAll('.source-match').length, 0);
  await e.closeSource.emit('click');
  await second.emit('click');
  assert.equal(e.sourceQuery.value, '');
  assert.equal(e.sourceStatus.textContent, '');
  assert.equal(e.sourceContent.querySelectorAll('.source-match').length, 0);
});


test('a source with a recorded passage opens the saved answer evidence for that source', async () => {
  const source = {id:'manual-1', title:'报错手册', kind:'manual', passage:{start:10,end:20}};
  const {elements:e, calls, evidenceOpens} = page(() => null, [
    {id:'answer-1', role:'assistant', content:'排查步骤', edition_id:'pro', sources:[source]},
  ]);
  await settle();
  const chip = e.chatLog.querySelector('.src-chip');
  await chip.emit('click');
  assert.deepEqual(evidenceOpens.map(({messageID,selectedSourceID})=>({messageID,selectedSourceID})), [
    {messageID:'answer-1',selectedSourceID:'manual-1'},
  ]);
  assert.equal(calls.some(call=>call.url.startsWith('/api/sources/')), false);
});

test('the cited full source is read within the answer scope and highlights exactly the returned passage', async () => {
  const original = '🔎重复 重复\nhttps://redis.io/docs/manual\n收尾';
  const excerpt = '重复\nhttps://redis.io/docs/manual';
  const {elements:e, calls, showSource} = page(url => {
    if (url === '/api/conversation/evidence?message_id=answer-1&source_id=manual-1') {
      return json({title:'原手册', content:original, line:1, column:5, excerpt});
    }
  });
  await settle();
  const opener = new Element('button');
  await showSource({id:'manual-1',title:'旧标题',status:'matched'}, opener, 'answer-1');
  assert.equal(calls.find(call=>call.url.includes('source_id=')).headers.Authorization, 'Bearer test-token');
  assert.equal(e.sourceContent.textContent, original);
  assert.equal(e.sourceContent.querySelectorAll('.source-citation-mark').map(node=>node.textContent).join(''), excerpt);
  assert.equal(e.sourceContent.children.find(node=>node.tag==='a').href, 'https://redis.io/docs/manual');
  e.sourceQuery.value = '收尾';
  await e.sourceSearch.emit('submit');
  assert.equal(e.sourceContent.querySelector('.source-match').textContent, '收尾');
  await e.sourceLocateCitation.emit('click');
  assert.equal(e.sourceContent.querySelectorAll('.source-citation-mark').map(node=>node.textContent).join(''), excerpt);
  await e.closeSource.emit('click');
  assert.equal(e.sourceContent.textContent, '');
  assert.ok(opener.focused);
});

test('the cited reader retries the same authorized scope and does not highlight a mismatched location', async () => {
  let attempts = 0;
  const {elements:e, showSource} = page(url => {
    if (url === '/api/conversation/evidence?message_id=answer-1&source_id=manual-1') {
      if (++attempts === 1) return json({detail:'服务超时'}, 503);
      return json({title:'更新版', content:'相同 相同\n另一个段落', line:1, excerpt:'相同'});
    }
  });
  await settle();
  await showSource({id:'manual-1',title:'旧标题',status:'matched'}, new Element('button'), 'answer-1');
  assert.equal(e.sourceReload.hidden, false);
  await e.sourceReload.emit('click');
  assert.equal(attempts, 2);
  assert.equal(e.sourceReload.hidden, true);
  assert.equal(e.sourceContent.querySelectorAll('.source-citation-mark').length, 0);
  assert.match(e.sourceStatus.textContent,/无法定位/);
});


test('asking support from a citation preserves the original question and submits only an opted-in source', async () => {
  const payloads = [];
  const messages = [
    {id:'q1',role:'user',content:'共享目录怎么导出'},
    {id:'a1',role:'assistant',content:'参见手册',question_message_id:'q1',sources:[
      {id:'k1',title:'导出手册',kind:'manual',passage:{start:10,end:20}},
    ]},
  ];
  const {elements:e,evidenceOpens} = page((url, options) => {
    if (url === '/api/conversations') return json({conversations:[{id:'c1',title:'导出问题'}]});
    if (url.startsWith('/api/conversation?')) return json({conversation_id:'c1',messages,total:messages.length});
    if (url === '/api/chat/handoff') {
      payloads.push(JSON.parse(options.body));
      return json({ticket:{id:'T-81',status:'resolved'},created:false,source_attached:false});
    }
    if (url === '/api/tickets/T-81') return json({ticket:{id:'T-81',status:'resolved',description:'共享目录怎么导出'}});
  });
  await settle();
  const opener = e.chatLog.querySelector('.src-chip');
  await opener.emit('click');
  const source = {id:'k1',title:'导出手册'};
  let dismissed = 0;
  assert.equal(evidenceOpens[0].askSupport(source, opener, () => dismissed++), true);
  assert.equal(dismissed, 1);
  assert.equal(e.handoffDescription.value, '共享目录怎么导出');
  assert.equal(e.handoffIncludeCitation.checked, true);
  assert.match(e.handoffCitationText.textContent, /导出手册/);
  assert.equal(evidenceOpens[0].askSupport(source, opener, () => dismissed++), false);
  await e.confirmHandoff.emit('click');
  assert.equal(payloads[0].source_id, 'k1');
  assert.equal(payloads[0].message_id, 'a1');
  assert.match(e.handoffStatus.textContent, /引用未附上/);
  assert.equal(e.handoffExistingTicket.hidden, false);
  assert.equal(e.chatLog.querySelector('.ticket-card'), null, 'unconfirmed attachment must not replace an answer link');
  await e.handoffExistingTicket.emit('click');
  assert.equal(e.ticketDrawer.open, true);
});

test('omitting the selected citation still hands off the original answer', async () => {
  let sent;
  const messages = [
    {id:'q1',role:'user',content:'仍然报错'},
    {id:'a1',role:'assistant',content:'参见手册',question_message_id:'q1',sources:[
      {id:'k1',title:'导出手册',kind:'manual',passage:{start:10,end:20}},
    ]},
  ];
  const {elements:e,evidenceOpens} = page((url, options) => {
    if (url === '/api/conversations') return json({conversations:[{id:'c1',title:'导出问题'}]});
    if (url.startsWith('/api/conversation?')) return json({conversation_id:'c1',messages,total:messages.length});
    if (url === '/api/chat/handoff') {
      sent = JSON.parse(options.body);
      return json({ticket:{id:'T-82',status:'open'},created:true});
    }
    if (url === '/api/tickets/T-82') return json({ticket:{id:'T-82',status:'open',description:'仍然报错'}});
  });
  await settle();
  const opener = e.chatLog.querySelector('.src-chip');
  await opener.emit('click');
  evidenceOpens[0].askSupport({id:'k1',title:'导出手册'}, opener, () => {});
  e.handoffIncludeCitation.checked = false;
  await e.confirmHandoff.emit('click');
  assert.equal(sent.message_id, 'a1');
  assert.equal(Object.hasOwn(sent, 'source_id'), false);
  assert.equal(e.ticketDrawer.open, true);
});

test('an account change clears a pending citation handoff and blocks its submission', async () => {
  const rows = [{id:'a1', role:'assistant', content:'排查答案', sources:[
    {id:'k1',title:'导出手册',kind:'manual',passage:{start:10,end:20}},
  ]}];
  const {elements:e,evidenceOpens,browser,storage,calls} = page(url => {
    if (url === '/api/conversations') return json({conversations:[{id:'c1',title:'排查'}]});
    if (url.startsWith('/api/conversation?')) return json({conversation_id:'c1',messages:rows,total:rows.length});
  });
  await settle();
  const opener = e.chatLog.querySelector('.src-chip');
  await opener.emit('click');
  evidenceOpens[0].askSupport({id:'k1',title:'导出手册'}, opener, () => {});
  e.handoffDescription.value = '账户一的未提交内容';
  storage.set('token','other-account');
  await e.confirmHandoff.emit('click');
  assert.equal(calls.some(call=>call.url==='/api/chat/handoff'), false);
  await browser.emit('storage',{key:'token'});
  assert.equal(e.handoffPanel.hidden, true);
  assert.equal(e.handoffDescription.value, '');
});

test('customer can reopen a resolved ticket with a message even when the first response is lost', async () => {
  const ticket = {id:'T-41', description:'导出失败', status:'resolved', replies:[]};
  const {elements:e, calls} = page((url, options) => {
    if (url === '/api/tickets') return json({tickets:[ticket], total:1, pages:1});
    if (url === '/api/tickets/T-41') return json({ticket:{...ticket, reply_timeline:{items:ticket.replies}}});
    if (url === '/api/tickets/T-41/messages') {
      if (ticket.status === 'resolved') {
        ticket.status = 'open';
        ticket.replies.push({source:'customer', content:JSON.parse(options.body).content});
        return json({}, 503);
      }
      return json({saved:true});
    }
  });
  await e.openMyTickets.emit('click');
  await e.ticketList.children[0].children[1].emit('click');
  assert.equal(e.ticketCompose.hidden, false);
  assert.match(e.sendTicketMessage.textContent, /重新打开/);
  e.ticketMessage.value = '导出仍然失败';
  await e.ticketMessage.emit('input');
  await e.ticketCompose.emit('submit');
  await e.refreshTicketDetail.emit('click');
  assert.equal(e.sendTicketMessage.textContent, '重试发送留言');
  await e.ticketCompose.emit('submit');
  const writes = calls.filter(call => call.url.endsWith('/messages')).map(call => JSON.parse(call.body));
  assert.equal(writes.length, 2);
  assert.equal(writes[0].reopen, true);
  assert.deepEqual(writes[1], writes[0]);
  assert.match(e.ticketMessageStatus.textContent, /工单已重新打开/);
  assert.match(e.ticketDetail.querySelector('.ticket-reply.customer').textContent, /导出仍然失败/);
  ticket.status = 'closed';
  await e.refreshTicketDetail.emit('click');
  assert.equal(e.ticketCompose.hidden, true);
});

test('a rejected normal reply can be resubmitted to reopen with the same text', async () => {
  const ticket = {id:'T-42', description:'导出失败', status:'open'};
  let report;
  const {elements:e, calls} = page((url, options) => {
    if (url === '/api/tickets') return json({tickets:[ticket], total:1, pages:1});
    if (url === '/api/tickets/T-42') return json({ticket:{...ticket}});
    if (url === '/api/tickets/T-42/messages') {
      report = JSON.parse(options.body);
      if (!report.reopen) {
        ticket.status = 'resolved';
        return json({error:'当前工单状态下无法留言', error_code:'TICKET_REPLY_CLOSED'}, 409);
      }
      ticket.status = 'open';
      return json({saved:true});
    }
  });
  await e.openMyTickets.emit('click');
  await e.ticketList.children[0].children[1].emit('click');
  e.ticketMessage.value = '导出仍然失败';
  await e.ticketMessage.emit('input');
  await e.ticketCompose.emit('submit');
  assert.match(e.sendTicketMessage.textContent, /重新打开/);
  assert.equal(e.ticketMessage.value, '导出仍然失败');
  await e.ticketCompose.emit('submit');
  const writes = calls.filter(call => call.url.endsWith('/messages')).map(call => JSON.parse(call.body));
  assert.equal(report.reopen, true);
  assert.notEqual(writes[0].request_id, writes[1].request_id);
  assert.equal(writes[0].content, writes[1].content);
});

test('handoff keeps its conversation open until the customer can see the created ticket', async () => {
  const ticket = {id:'T-50', description:'仍然无法导出', status:'open'};
  let release;
  const pending = new Promise(resolve => { release = resolve; });
  const {elements:e, calls} = page((url, options) => {
    if (url === '/api/conversations' && options.method !== 'POST') {
      return json({conversations:[{id:'exports', title:'导出'}, {id:'print', title:'打印'}]});
    }
    if (url === '/api/chat/handoff') return pending;
    if (url === '/api/tickets/T-50') return json({ticket});
    if (url.startsWith('/api/tickets?conversation_id=')) return json({tickets:[], total:0});
    return null;
  });
  await settle();
  await e.openHandoff.emit('click');
  e.handoffDescription.value = ticket.description;
  await e.confirmHandoff.emit('click');
  e.conversationSelect.value = 'print';
  await e.conversationSelect.emit('change');
  assert.equal(e.conversationSelect.value, 'exports');
  await e.conversationList.children[1].emit('click');
  await e.createConversation.emit('click');
  assert.equal(e.conversationSelect.value, 'exports');
  assert.equal(e.conversationSelect.disabled, true);
  assert.equal(e.conversationList.children[1].disabled, true);
  assert.equal(e.createConversation.disabled, true);
  assert.match(e.handoffStatus.textContent, /正在提交/);
  assert.equal(calls.some(call => call.url === '/api/conversations' && call.method === 'POST'), false);

  release(json({ticket, created:true}));
  await settle();
  assert.equal(e.ticketDrawer.open, true);
  assert.match(e.ticketDetail.textContent, /T-50/);
  assert.equal(e.conversationSelect.disabled, false);
  assert.deepEqual(JSON.parse(calls.find(call => call.url === '/api/chat/handoff').body),
    {conversation_id:'exports', description:ticket.description});
  await e.closeTickets.emit('click');
  await e.conversationList.children[1].emit('click');
  assert.equal(e.conversationSelect.value, 'print');
});
