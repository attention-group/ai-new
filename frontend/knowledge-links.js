'use strict';

function showOfficialSourceLink(link, content) {
  const urls = String(content ?? '').match(/^https:\/\/[^\s]+$/gm) || [];
  const source = urls.find(value => {
    try {
      const url = new URL(value);
      return !url.username && !url.password &&
        ((url.hostname === 'www.postgresql.org' && url.pathname.startsWith('/files/documentation/')) ||
         (url.hostname === 'www.postgresql.org' && url.pathname.startsWith('/docs/')) ||
         (url.hostname === 'redis.io' && url.pathname.startsWith('/docs/')));
    } catch {
      return false;
    }
  });
  link.hidden = !source;
  if (source) link.href = source;
}

function renderKnowledgeContent(target, content, query = '') {
  const doc = target.ownerDocument;
  const parts = String(content ?? '').split(/(^https:\/\/[^\s]+$)/m);
  const pattern = query ? new RegExp(query.replace(/[.*+?^$(){}|[\]\\]/g, '\\$&'), 'giu') : null;
  const marks = [];
  let limited = false;

  function renderText(text) {
    if (!pattern || limited) return [doc.createTextNode(text)];
    const nodes = [];
    let end = 0;
    for (const match of text.matchAll(pattern)) {
      if (marks.length === 200) { limited = true; break; }
      nodes.push(doc.createTextNode(text.slice(end, match.index)));
      const mark = doc.createElement('mark');
      mark.className = 'source-match';
      mark.textContent = match[0];
      nodes.push(mark);
      marks.push(mark);
      end = match.index + match[0].length;
    }
    nodes.push(doc.createTextNode(text.slice(end)));
    return nodes;
  }

  target.replaceChildren(...parts.flatMap((part, index) => {
    const nodes = renderText(part);
    if (index % 2 === 0) return nodes;
    try {
      const url = new URL(part);
      if (url.protocol !== 'https:' || url.username || url.password) return nodes;
      const link = doc.createElement('a');
      link.href = url.href;
      link.target = '_blank';
      link.rel = 'noopener noreferrer';
      link.replaceChildren(...nodes);
      return [link];
    } catch {
      return nodes;
    }
  }));
  return {marks, limited};
}
