'use strict';
class KnowledgeIngest {
  constructor(options) { Object.assign(this, options); this.busy = false; }

  upload(file, {title, kind, keywords, editionIDs}, preview) {
    const params = new URLSearchParams({filename: file.name, title, kind});
    for (const keyword of keywords) params.append('keywords', keyword);
    if (editionIDs?.length === 0) params.set('scope_selected', 'true');
    for (const id of editionIDs || []) params.append('edition_ids', id);
    if (preview) {
      params.set('edition_id', preview.editionID);
      params.set('q', preview.query);
    }
    return this.request('/api/knowledge/ingest/file' + (preview ? '/preview' : '') + '?' + params, {
      method: 'POST', body: file, headers: {'Content-Type': 'application/octet-stream'},
    });
  }

  fileError(file) {
    if (/\.(pdf|md|markdown)$/i.test(file.name) && file.size > 0 && file.size <= 8 * 1024 * 1024) return '';
    return '请使用非空 PDF 或 Markdown 文件，且每份不超过 8 MiB。';
  }

  publishBatch() {
    this.onBatch?.(this.batch.entries);
  }

  async runBatch(entries) {
    if (this.busy || !entries.length) return;
    const batch = this.batch;
    this.busy = true;
    this.onBusy(true);
    this.publishBatch();
    let lastSaved;
    try {
      for (const entry of entries) {
        entry.status = 'working';
        this.onStatus(`正在处理 ${entry.file.name}…`);
        this.publishBatch();
        try {
          entry.result = await this.upload(entry.file, batch.settings);
          entry.status = entry.result.created ? 'created' : 'existing';
          entry.error = '';
          lastSaved = entry.result;
        } catch (error) {
          entry.error = error.message;
          entry.status = 'failed';
          if (error.status === 401 || error.status === 403) break;
        }
        this.publishBatch();
      }
      const completed = batch.entries.filter(entry => entry.result).length;
      const failed = batch.entries.filter(entry => entry.status === 'failed' || entry.status === 'invalid').length;
      this.onStatus(`已完成 ${completed}/${batch.entries.length} 份${failed ? `，${failed} 份未成功` : ''}。`);
      if (lastSaved) this.onSaved(lastSaved);
    } finally {
      this.busy = false;
      this.onBusy(false);
      this.publishBatch();
    }
  }

  retryBatch(entry = null) {
    if (!this.batch || this.busy) return;
    return this.runBatch(this.batch.entries.filter(item => item.status === 'failed' && (!entry || item === entry)));
  }

  async submit(input, preview = null) {
    if (this.busy) return;
    const reportError = message => preview ? this.onPreview({error: message}) : this.onStatus(message);
    const files = input.files || (input.file ? [input.file] : []);
    const hasFiles = files.length > 0;
    const batch = files.length > 1;
    const title = input.title.trim(), content = input.content.trim();
    const keywords = [...new Set(input.keywords.split(/[,，\n]/).map(x => x.trim()).filter(Boolean))];
    if (preview && batch) {
      reportError('检索预览每次使用一份文件，请先选择一个章节。');
      return;
    }
    if (hasFiles && !batch && this.fileError(files[0])) {
      reportError(`${files[0].name} 未提交。${this.fileError(files[0])}`);
      return;
    }
    if ((!title && !hasFiles) || input.title.length > 200 || (!hasFiles && (!content || input.content.length > 100000)) ||
        !['manual', 'faq', 'rule'].includes(input.kind) || keywords.length > 20) {
      reportError('请填写标题（1–200 字符）和正文（1–100000 字符），选择类型，关键词最多 20 个。');
      return;
    }
    const editionIDs = input.editionIDs === undefined ? undefined : [...input.editionIDs];
    const settings = {title: batch ? '' : title, kind: input.kind, keywords, editionIDs};
    if (batch) {
      const sameBatch = this.batch && JSON.stringify(settings) === JSON.stringify(this.batch.settings) &&
        files.length === this.batch.entries.length && files.every((file, index) => file === this.batch.entries[index].file);
      if (!sameBatch) {
        this.batch = {settings, entries: files.map(file => {
          const error = this.fileError(file);
          return {file, error, status: error ? 'invalid' : 'pending'};
        })};
      }
      this.publishBatch();
      const queued = this.batch.entries.filter(entry => entry.status === 'pending' || entry.status === 'failed');
      if (!queued.length) {
        this.onStatus('没有待提交的文件。请查看逐份结果。');
        return;
      }
      return this.runBatch(queued);
    }
    if (!preview && this.batch) {
      this.batch = null;
      this.onBatch?.([]);
    }
    this.busy = true; this.onBusy(true);
    if (!preview) this.onStatus(hasFiles ? '正在提取文件正文并入库，扫描页识别可能需要一些时间…' : '正在提交资料，请勿重复操作…');
    try {
      const previewParams = preview ? new URLSearchParams({edition_id: preview.editionID, q: preview.query}) : null;
      const payload = {title, content, kind: input.kind, keywords};
      if (editionIDs) payload.edition_ids = editionIDs;
      const data = hasFiles ? await this.upload(files[0], settings, preview) :
        await this.request('/api/knowledge/ingest' + (preview ? '/preview?' + previewParams : ''), {
          method: 'POST', body: JSON.stringify(payload),
        });
      if (preview) { this.onPreview(data); return; }
      this.onStatus(data.created ? `已新增资料，生成 ${data.chunks} 个分块。编号：${data.knowledge_id}` :
          `资料已存在，本次未新增。编号：${data.knowledge_id}`);
      this.onSaved(data);
    } catch (error) {
      if (preview) { this.onPreview({error: error.message}); return; }
      this.onStatus(`${error.message} 输入已保留。连接中断或超时后请先核对列表，再决定是否重试。`);
    } finally {
      this.busy = false; this.onBusy(false);
    }
  }
}
if (typeof module !== 'undefined') module.exports = {KnowledgeIngest};
