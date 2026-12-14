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

function locatePassage(content, {line, column, excerpt}) {
  if (!Number.isSafeInteger(line) || line < 1 || typeof excerpt !== 'string' || !excerpt) return -1;
  let start = 0;
  for (let row = 1; row < line; row++) {
    const newline = content.indexOf('\n', start);
    if (newline < 0) return -1;
    start = newline + 1;
  }
  const end = content.indexOf('\n', start);
  const lineEnd = end < 0 ? content.length : end;
  if (Number.isSafeInteger(column) && column > 0) {
    const codePoints = Array.from(content.slice(start, lineEnd));
    if (column > codePoints.length) return -1;
    const offset = start + codePoints.slice(0, column - 1).join('').length;
    return content.startsWith(excerpt, offset) ? offset : -1;
  }
  const offset = content.indexOf(excerpt, start);
  if (offset < 0 || offset >= lineEnd) return -1;
  const duplicate = content.indexOf(excerpt, offset + 1);
  return duplicate >= 0 && duplicate < lineEnd ? -1 : offset;
}

function renderKnowledgeContent(target, content, query = '', citation) {
  const doc = target.ownerDocument;
  const text = String(content ?? '');
  const parts = text.split(/(^https:\/\/[^\s]+$)/m);
  const citationStart = citation && !query ? locatePassage(text, citation) : -1;
  const citationEnd = citationStart >= 0 ? citationStart + citation.excerpt.length : -1;
  const citationMarks = [];
  const pattern = query ? new RegExp(query.replace(/[.*+?^$(){}|[\]\\]/g, '\\$&'), 'giu') : null;
  const marks = [];
  let limited = false;

  function renderText(text, offset) {
    if (citationStart >= 0 && citationEnd > offset && citationStart < offset + text.length) {
      const from = Math.max(citationStart - offset, 0);
      const to = citationEnd - offset;
      const mark = doc.createElement('mark');
      mark.className = 'source-citation-mark';
      mark.textContent = text.slice(from, to);
      citationMarks.push(mark);
      return [doc.createTextNode(text.slice(0, from)), mark, doc.createTextNode(text.slice(to))];
    }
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

  let offset = 0;
  target.replaceChildren(...parts.flatMap((part, index) => {
    const nodes = renderText(part, offset);
    offset += part.length;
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
  return {marks, limited, citationMarks};
}
