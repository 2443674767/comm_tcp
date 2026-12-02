const MiB = 1024 * 1024;
const CHUNK_SIZE = 4 * MiB;
const DEFAULT_LIMITS = {max_size: 4096 * MiB, default_retention_days: 30, max_retention_days: 365};
const unavailable = {expired: '文件已过期', deleted: '文件已删除'};
const networkStatuses = new Set([408, 425, 429, 500, 502, 503, 504]);

class FileRequestError extends Error {
  constructor(status, message, fileStatus) {
    super(message);
    this.status = status;
    this.fileStatus = fileStatus;
  }
}

function checkAbort(signal) {
  if (signal.aborted) throw new DOMException('Aborted', 'AbortError');
}

function retryable(error) {
  return error instanceof TypeError || error.name === 'TimeoutError' || networkStatuses.has(error.status);
}

function pause(attempt, signal) {
  checkAbort(signal);
  return new Promise((resolve, reject) => {
    const abort = () => {
      clearTimeout(timer);
      reject(new DOMException('Aborted', 'AbortError'));
    };
    const timer = setTimeout(() => {
      signal.removeEventListener('abort', abort);
      resolve();
    }, Math.min(500 * 2 ** attempt, 8000));
    signal.addEventListener('abort', abort, {once: true});
  });
}

async function retryRequest(request, signal, onRetry) {
  for (let attempt = 0; ; attempt++) {
    checkAbort(signal);
    try {
      return await request();
    } catch (error) {
      checkAbort(signal);
      if (!retryable(error)) throw error;
      onRetry();
      await pause(attempt, signal);
    }
  }
}

// A timeout applies to a request that stops making progress, not the whole transfer.
async function fileRequest(path, options, signal, consume, timeout = 45_000) {
  checkAbort(signal);
  const controller = new AbortController();
  const abort = () => controller.abort();
  let timer;
  let timedOut = false;
  const received = () => {
    if (!timeout) return;
    clearTimeout(timer);
    timer = setTimeout(() => {
      timedOut = true;
      controller.abort();
    }, timeout);
  };
  signal.addEventListener('abort', abort, {once: true});
  received();
  try {
    const response = await fetch(path, {...options, signal: controller.signal, cache: 'no-store'});
    received();
    if (!response.ok) {
      const payload = await response.json().catch(() => ({}));
      const message = payload.error || (response.status === 401 ? '请重新登录' : '文件请求失败');
      throw new FileRequestError(response.status, message, payload.status);
    }
    return await consume(response, received);
  } catch (error) {
    checkAbort(signal);
    if (timedOut) throw new DOMException('Timed out', 'TimeoutError');
    throw error;
  } finally {
    clearTimeout(timer);
    signal.removeEventListener('abort', abort);
    controller.abort();
  }
}

function fileJSON(path, options, signal, timeout) {
  return fileRequest(path, options, signal, response => response.json(), timeout);
}

const json = payload => ({
  method: 'POST',
  headers: {'Content-Type': 'application/json'},
  body: JSON.stringify(payload),
});

export function formatFileSize(bytes) {
  if (bytes >= 1024 * MiB) return `${+(bytes / (1024 * MiB)).toFixed(2)} GiB`;
  if (bytes >= MiB) return `${+(bytes / MiB).toFixed(1)} MiB`;
  if (bytes >= 1024) return `${+(bytes / 1024).toFixed(1)} KiB`;
  return `${bytes} B`;
}

export function fileExpiration(file) {
  return file.expires_at
    ? `${new Date(file.expires_at).toLocaleDateString('zh-CN', {year: 'numeric', month: 'long', day: 'numeric'})} 到期`
    : '';
}

export function fileStatus(file) {
  if (file.status === 'ready' && Date.parse(file.expires_at) <= Date.now()) return 'expired';
  return file.status;
}

function usableFileURL(value) {
  const url = new URL(value, location.origin);
  if (url.origin !== location.origin) throw new Error('下载地址无法使用');
  return url.href;
}

async function downloadChunk(path, size, offset, etag, signal) {
  const length = Math.min(CHUNK_SIZE, size - offset);
  const end = offset + length - 1;
  const headers = {Range: `bytes=${offset}-${end}`};
  if (etag) headers['If-Range'] = etag;
  return fileRequest(path, {headers}, signal, async (response, received) => {
    const currentTag = response.headers.get('ETag');
    if (response.status !== 206 || response.headers.get('Content-Range') !== `bytes ${offset}-${end}/${size}` ||
        !currentTag || (etag && currentTag !== etag) || !response.body) {
      throw new Error('文件下载校验失败，请重新下载');
    }
    const bytes = new Uint8Array(length);
    const reader = response.body.getReader();
    let filled = 0;
    while (true) {
      const {value, done} = await reader.read();
      if (done) break;
      received();
      if (filled + value.length > length) throw new Error('文件下载校验失败，请重新下载');
      bytes.set(value, filled);
      filled += value.length;
    }
    if (filled !== length) throw new TypeError('Download interrupted');
    return {bytes, etag: currentTag};
  });
}

function setProgress(progress, value, size) {
  progress.max = Math.max(size, 1);
  progress.value = size ? value : 1;
}

export function setupFileDownload(panel) {
  const name = panel.querySelector('[data-file-name]');
  const status = panel.querySelector('[data-file-status]');
  const progress = panel.querySelector('progress');
  const cancel = panel.querySelector('[data-file-cancel]');
  const close = panel.querySelector('[data-file-close]');
  let active;
  cancel.onclick = () => active?.abort();
  close.onclick = () => { panel.hidden = true; };

  function display(text, running = false) {
    panel.hidden = false;
    status.textContent = text;
    cancel.hidden = !running;
    close.hidden = running;
    progress.hidden = !running;
  }

  async function start(file, onUnavailable = () => {}) {
    if (active) return;
    const state = fileStatus(file);
    if (unavailable[state]) {
      panel.hidden = true;
      onUnavailable(state);
      return;
    }
    let path;
    name.textContent = file.name;
    try {
      path = usableFileURL(file.download_url);
    } catch {
      display('下载地址无法使用');
      return;
    }

    if (typeof window.showSaveFilePicker !== 'function') {
      display('下载由浏览器下载器管理。连接中断后，可在浏览器下载列表中尝试继续。');
      const link = document.createElement('a');
      link.href = path;
      link.download = file.name;
      link.hidden = true;
      panel.append(link);
      link.click();
      link.remove();
      return;
    }

    const controller = new AbortController();
    const {signal} = controller;
    active = controller;
    let output;
    try {
      // Invoke the picker while the click still grants user activation.
      const handle = await window.showSaveFilePicker({suggestedName: file.name});
      checkAbort(signal);
      display('正在下载…', true);
      setProgress(progress, 0, file.size);
      output = await handle.createWritable();
      const onRetry = () => display('连接中断，正在重试下载…', true);
      let tag;
      if (file.size === 0) {
        await retryRequest(() => fileRequest(path, {}, signal, response => {
          if (response.status !== 200 || response.headers.get('Content-Length') !== '0') {
            throw new Error('文件下载校验失败，请重新下载');
          }
        }), signal, onRetry);
      }
      for (let offset = 0; offset < file.size;) {
        const part = await retryRequest(() => downloadChunk(path, file.size, offset, tag, signal), signal, onRetry);
        checkAbort(signal);
        await output.write(part.bytes);
        offset += part.bytes.length;
        tag = part.etag;
        setProgress(progress, offset, file.size);
        display(`正在下载 · ${formatFileSize(offset)} / ${formatFileSize(file.size)}`, true);
      }
      checkAbort(signal);
      await output.close();
      output = null;
      if (active === controller) display('下载完成');
    } catch (error) {
      if (output) await output.abort().catch(() => {});
      if (active !== controller) return;
      if (signal.aborted || error.name === 'AbortError') {
        if (!panel.hidden) display('已取消下载');
      } else if (unavailable[error.fileStatus]) {
        panel.hidden = true;
        onUnavailable(error.fileStatus);
      } else {
        const message = error instanceof FileRequestError || error.message.includes('校验失败')
          ? error.message : '无法保存文件，请检查磁盘空间后重试';
        display(message);
      }
    } finally {
      if (active === controller) active = null;
    }
  }

  return {
    start,
    clear() {
      active?.abort();
      active = null;
      panel.hidden = true;
    },
  };
}

export function loadFileShare(token, signal) {
  return fileJSON(`/api/shares/${token}`, {}, signal).catch(error => {
    if (unavailable[error.fileStatus]) throw new Error(unavailable[error.fileStatus]);
    if (error.status === 404) throw new Error('链接无法使用');
    if (error.status === 409) throw new Error('文件尚未完成上传');
    throw error;
  });
}

function offsetOf(file, size) {
  if (!Number.isSafeInteger(file.offset) || file.offset < 0 || file.offset > size) {
    throw new Error('无法确认上传进度，请重试');
  }
  return file.offset;
}

async function sendChunk(path, bytes, checksum, signal) {
  checkAbort(signal);
  const xhr = new XMLHttpRequest();
  xhr.open('PUT', path);
  xhr.responseType = 'json';
  xhr.setRequestHeader('Content-Type', 'application/octet-stream');
  xhr.setRequestHeader('X-Chunk-SHA256', checksum);
  const abort = () => xhr.abort();
  let timer;
  let timedOut = false;
  const resetIdleTimer = () => {
    clearTimeout(timer);
    timer = setTimeout(() => {
      timedOut = true;
      xhr.abort();
    }, 120_000);
  };
  let sent = 0;
  xhr.upload.onprogress = event => {
    if (event.loaded > sent) {
      sent = event.loaded;
      resetIdleTimer();
    }
  };
  try {
    return await new Promise((resolve, reject) => {
      xhr.onload = () => {
        if (xhr.status >= 200 && xhr.status < 300) {
          if (xhr.response) resolve(xhr.response);
          else reject(new Error('无法确认上传进度，请重试'));
        } else {
          const message = xhr.response?.error || (xhr.status === 401 ? '请重新登录' : '文件请求失败');
          reject(new FileRequestError(xhr.status, message, xhr.response?.status));
        }
      };
      xhr.onerror = () => reject(new TypeError('Upload interrupted'));
      xhr.onabort = () => reject(timedOut ? new DOMException('Timed out', 'TimeoutError') :
        new DOMException('Aborted', 'AbortError'));
      signal.addEventListener('abort', abort, {once: true});
      resetIdleTimer();
      xhr.send(bytes);
    });
  } finally {
    clearTimeout(timer);
    signal.removeEventListener('abort', abort);
  }
}

async function uploadFile(task, signal, report) {
  const onRetry = () => report('连接中断，正在重试上传…');
  const resume = () => retryRequest(() => fileJSON(`${task.path}/upload`, {}, signal), signal, onRetry);
  const remote = task.path ? await resume() : await retryRequest(
    () => fileJSON('/api/files', json(task.metadata), signal), signal, onRetry,
  );
  task.path = `/api/files/${encodeURIComponent(remote.id)}`;
  const size = task.file.size;
  let offset = offsetOf(remote, size);
  let failedChunks = 0;

  while (offset < size) {
    checkAbort(signal);
    report(`正在上传 · ${formatFileSize(offset)} / ${formatFileSize(size)}`, offset);
    const end = Math.min(offset + task.chunkSize, size);
    const bytes = await task.file.slice(offset, end).arrayBuffer();
    const hash = new Uint8Array(await crypto.subtle.digest('SHA-256', bytes));
    const checksum = Array.from(hash, byte => byte.toString(16).padStart(2, '0')).join('');
    try {
      const result = await sendChunk(`${task.path}/chunks?offset=${offset}`, bytes, checksum, signal);
      const next = offsetOf(result, size);
      if (next < end) throw new Error('无法确认上传进度，请重试');
      offset = next;
      failedChunks = 0;
    } catch (error) {
      checkAbort(signal);
      if (!retryable(error) && error.status !== 409) throw error;
      onRetry();
      await pause(failedChunks++, signal);
      const next = offsetOf(await resume(), size);
      if (next > offset) failedChunks = 0;
      offset = next;
    }
  }

  report('正在完成上传…', size);
  // Assembly of a large object may run without returning bytes. The caller can still abort.
  return retryRequest(() => fileJSON(`${task.path}/complete`, {method: 'POST'}, signal, 0), signal, onRetry);
}

function element(tag, className, text) {
  const node = document.createElement(tag);
  if (className) node.className = className;
  if (text) node.textContent = text;
  return node;
}

function action(text, className, onclick) {
  const button = element('button', className, text);
  button.type = 'button';
  button.onclick = onclick;
  return button;
}

export function setupFiles({state, api, notice, addMessage, id}) {
  const $ = name => document.getElementById(name);
  const uploadDialog = $('file-upload-dialog');
  const manager = $('file-manager');
  const form = $('file-upload-form');
  const fileInput = $('file-upload-input');
  const retention = $('file-retention');
  const progress = $('file-upload-progress');
  const send = $('open-file-upload');
  const cancel = $('cancel-file-transfer');
  const retry = $('retry-file-transfer');
  const close = $('close-file-transfer');
  const download = setupFileDownload($('file-download'));
  const owned = new Map();
  let listRequest;
  let listLoaded = false;
  let listError = '';
  let limits = DEFAULT_LIMITS;
  let upload;
  let pendingDelete = null;
  let deleting = null;
  let chosenChannel;
  const statusChanges = state.fileStatuses;

  function displayUpload(text, {offset, running = false, failed = false} = {}) {
    $('file-upload-transfer').hidden = false;
    $('file-upload-status').textContent = text;
    if (offset !== undefined && upload) setProgress(progress, offset, upload.file.size);
    progress.hidden = !running;
    cancel.hidden = !running && !failed;
    retry.hidden = !failed;
    close.hidden = running || failed;
  }

  function authError(error) {
    if (error.status === 401 && state.user) void api('/api/me').catch(() => {});
  }

  function setLimits(info) {
    limits = info;
    $('file-limit').textContent = `单个文件最大 ${formatFileSize(limits.max_size)}`;
    $('file-retention-range').textContent = `可选 1–${limits.max_retention_days} 天`;
    retention.max = String(limits.max_retention_days);
  }

  function stopListRequest() {
    listRequest?.controller.abort();
    listRequest = null;
  }

  function loadList() {
    if (listRequest) return listRequest.promise;
    const user = state.user;
    const request = {controller: new AbortController()};
    listRequest = request;
    listError = '';
    updateManagerStatus();
    request.promise = fileJSON('/api/files', {}, request.controller.signal)
      .then(info => {
        if (listRequest !== request || state.user !== user) return;
        listLoaded = true;
        setLimits(info);
        owned.clear();
        for (const file of info.files || []) {
          if (!statusChanges.has(file.id)) owned.set(file.id, file);
        }
        renderManager();
      })
      .catch(error => {
        if (listRequest === request && state.user === user) {
          listError = retryable(error) ? '无法连接，点击刷新重试' : error.message;
          authError(error);
        }
        throw error;
      })
      .finally(() => {
        if (listRequest !== request) return;
        listRequest = null;
        updateManagerStatus();
      });
    return request.promise;
  }

  async function refresh() {
    if (!state.user) return;
    try {
      await loadList();
    } catch {
      // The manager displays the load error and can retry it there.
    }
  }

  function updateManagerStatus() {
    $('file-manager-status').textContent = listError || (listRequest ? '正在加载文件…' :
      [...owned.values()].some(file => !unavailable[fileStatus(file)]) ? '' : '此浏览器暂无文件');
  }

  function copyLink(file, row) {
    const input = row.querySelector('input');
    const link = input.value;
    const selectLink = () => {
      input.hidden = false;
      input.focus();
      input.select();
    };
    $('file-manager-feedback').textContent = '';
    if (!navigator.clipboard?.writeText) {
      selectLink();
      return;
    }
    navigator.clipboard.writeText(link).then(
      () => { if (row.isConnected) $('file-manager-feedback').textContent = '链接已复制'; },
      selectLink,
    );
  }

  async function confirmDelete(file) {
    const user = state.user;
    deleting = file.id;
    renderManager();
    try {
      await api(`/api/files/${encodeURIComponent(file.id)}`, {method: 'DELETE'});
      if (state.user !== user) return;
      stopListRequest();
      owned.delete(file.id);
      if (upload?.path === `/api/files/${encodeURIComponent(file.id)}`) cancelUpload();
      changed({file: {id: file.id, status: 'deleted'}, channel_id: file.channel_id});
      $('file-manager-feedback').textContent = '文件已删除';
      pendingDelete = null;
    } catch (error) {
      if (state.user === user) $('file-manager-feedback').textContent = error.message;
    } finally {
      if (state.user === user) {
        deleting = null;
        renderManager();
      }
    }
  }

  function renderManager() {
    const files = [...owned.values()].filter(file => !unavailable[fileStatus(file)])
      .sort((a, b) => b.created_at.localeCompare(a.created_at));
    const rows = files.map(file => {
      const row = element('li', 'file-manager-row');
      const label = file.mode === 'private' ? '私有链接' : '频道公开';
      const details = [formatFileSize(file.size), label,
        file.status === 'uploading' ? '未完成上传' : fileExpiration(file)].filter(Boolean);
      row.append(element('strong', 'file-name', file.name), element('span', 'file-meta', details.join(' · ')));
      const actions = element('div', 'file-actions file-manager-actions');
      if (pendingDelete === file.id) {
        const confirm = action('确认删除', 'danger', () => void confirmDelete(file));
        confirm.disabled = deleting !== null;
        const dismiss = action('取消', 'text-button', () => { pendingDelete = null; renderManager(); });
        dismiss.disabled = deleting === file.id;
        actions.append(element('span', 'file-meta', '删除后，其他人将无法下载。'), confirm, dismiss);
      } else {
        if (file.status === 'ready' && file.share_url) {
          const input = element('input', 'file-link');
          input.type = 'url';
          input.readOnly = true;
          input.value = new URL(file.share_url, location.origin).href;
          input.setAttribute('aria-label', '私有链接地址');
          input.hidden = true;
          row.append(input);
          actions.append(action('复制链接', 'secondary', () => copyLink(file, row)));
        }
        const remove = action('删除文件', 'text-button', () => {
          pendingDelete = file.id;
          $('file-manager-feedback').textContent = '';
          renderManager();
          $('file-manager-list').querySelector('.danger')?.focus();
        });
        remove.disabled = deleting !== null;
        actions.append(remove);
      }
      row.append(actions);
      return row;
    });
    $('file-manager-list').replaceChildren(...rows);
    updateManagerStatus();
  }

  function openManager() {
    if (!manager.open) manager.showModal();
    void refresh();
  }

  send.onclick = () => {
    if (!state.user || upload) return;
    form.reset();
    retention.value = String(limits.default_retention_days);
    $('file-upload-error').textContent = '';
    $('file-input-summary').textContent = '';
    chosenChannel = state.channel;
    $('file-upload-target').textContent = state.channels.find(channel => channel.id === chosenChannel)?.name || '公共频道';
    uploadDialog.showModal();
  };

  fileInput.onchange = () => {
    const file = fileInput.files[0];
    $('file-input-summary').textContent = file ? `${file.name} · ${formatFileSize(file.size)}` : '';
  };
  $('close-file-upload').onclick = () => uploadDialog.close();
  $('open-file-manager').onclick = openManager;
  $('refresh-file-manager').onclick = () => void refresh();
  $('close-file-manager').onclick = () => manager.close();
  close.onclick = () => { $('file-upload-transfer').hidden = true; };
  cancel.onclick = cancelUpload;
  retry.onclick = () => { if (upload && !upload.controller) void runUpload(); };

  function cancelUpload() {
    upload?.controller?.abort();
    if (!listLoaded) {
      stopListRequest();
      updateManagerStatus();
    }
    upload = null;
    send.disabled = false;
    displayUpload('已取消上传');
  }

  async function runUpload() {
    const task = upload;
    const user = state.user;
    const controller = new AbortController();
    task.controller = controller;
    const {signal} = controller;
    displayUpload('正在准备上传…', {offset: 0, running: true});
    try {
      if (!listLoaded) await retryRequest(loadList, signal, () => displayUpload('连接中断，正在重试上传…', {running: true}));
      checkAbort(signal);
      task.chunkSize = Math.min(limits.chunk_size || CHUNK_SIZE, CHUNK_SIZE);
      const result = await uploadFile(task, signal, (text, offset) => {
        if (upload === task) displayUpload(text, {offset, running: true});
      });
      if (upload !== task || state.user !== user) return;
      if (result.message) addMessage(result.message);
      stopListRequest();
      owned.set(result.file.id, result.file);
      upload = null;
      send.disabled = false;
      displayUpload('上传完成');
      renderManager();
      if (result.file.mode === 'private' && !uploadDialog.open) openManager();
    } catch (error) {
      if (upload !== task || state.user !== user || signal.aborted) return;
      authError(error);
      displayUpload(error.message || '上传遇到问题，请重试', {failed: true});
    } finally {
      task.controller = null;
    }
  }

  form.onsubmit = event => {
    event.preventDefault();
    if (upload || !state.user) return;
    const file = fileInput.files[0];
    if (!file) return;
    if (!crypto.subtle) {
      $('file-upload-error').textContent = '发送文件需要 HTTPS，请使用加密地址重新打开聊天室';
      return;
    }
    if (file.size > limits.max_size) {
      $('file-upload-error').textContent = `单个文件最大 ${formatFileSize(limits.max_size)}`;
      return;
    }
    const mode = new FormData(form).get('mode');
    const days = retention.valueAsNumber;
    if (!Number.isInteger(days) || days < 1 || days > limits.max_retention_days) return;
    upload = {
      file,
      metadata: {
        client_id: id(), name: file.name, size: file.size, mode,
        channel_id: mode === 'channel' ? chosenChannel : '', retention_days: days,
      },
    };
    $('file-upload-name').textContent = file.name;
    send.disabled = true;
    uploadDialog.close();
    form.reset();
    void runUpload();
  };

  function changed(event) {
    const file = event.file;
    if (!file?.id || !unavailable[file.status]) return;
    statusChanges.set(file.id, file.status);
    if (owned.delete(file.id)) renderManager();
  }

  function downloadFile(file) {
    void download.start(file, status => {
      changed({file: {id: file.id, status}});
      notice(unavailable[status]);
    });
  }

  function clear() {
    upload?.controller?.abort();
    upload = null;
    stopListRequest();
    listLoaded = false;
    listError = '';
    limits = DEFAULT_LIMITS;
    owned.clear();
    statusChanges.clear();
    pendingDelete = null;
    deleting = null;
    uploadDialog.close();
    manager.close();
    form.reset();
    renderManager();
    $('file-manager-feedback').textContent = '';
    $('file-upload-transfer').hidden = true;
    send.disabled = false;
    download.clear();
  }

  return {download:downloadFile, refresh, clear, changed};
}
