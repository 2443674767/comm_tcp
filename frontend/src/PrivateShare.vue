<script setup>
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { fileExpiration, formatFileSize, loadFileShare, setupFileDownload } from './files'

const token = location.pathname.split('/').filter(Boolean).at(-1)
const file = ref(null)
const status = ref('正在加载文件…')
const canRetry = ref(false)
const panel = ref(null)
const details = computed(
  () =>
    file.value &&
    [formatFileSize(file.value.size), fileExpiration(file.value)].filter(Boolean).join(' · '),
)
let request, downloader

async function load() {
  request?.abort()
  const controller = new AbortController()
  request = controller
  file.value = null
  status.value = '正在加载文件…'
  canRetry.value = false
  try {
    const result = await loadFileShare(token, controller.signal)
    if (!controller.signal.aborted) file.value = result
  } catch (error) {
    if (controller.signal.aborted) return
    canRetry.value = error instanceof TypeError || error.name === 'TimeoutError' || error.status >= 500
    status.value = canRetry.value ? '暂时无法加载文件，请检查连接后重试' : error.message
  }
}
function download() {
  downloader.start(file.value, (reason) => {
    file.value = null
    status.value = reason === 'expired' ? '文件已过期' : '文件已删除'
  })
}
function close() {
  request?.abort()
  downloader?.clear()
}
function restore(event) {
  if (event.persisted) load()
}
onMounted(() => {
  downloader = setupFileDownload(panel.value)
  window.addEventListener('pagehide', close)
  window.addEventListener('pageshow', restore)
  load()
})
onBeforeUnmount(() => {
  close()
  window.removeEventListener('pagehide', close)
  window.removeEventListener('pageshow', restore)
})
</script>

<template>
  <main class="file-share-card">
    <header class="file-share-brand">
      <span class="brand-icon" aria-hidden="true">邻</span>
      <p>邻语 · 文件分享</p>
    </header>
    <p v-if="!file" id="share-status" class="file-share-status" role="status">{{ status }}</p>
    <section v-else id="share-details">
      <h1 id="shared-file-name" class="file-name">{{ file.name }}</h1>
      <p id="shared-file-details" class="file-meta">{{ details }}</p>
      <button id="download-shared-file" class="primary" type="button" @click="download">下载文件</button>
    </section>
    <button v-if="canRetry" id="reload-share" class="secondary" type="button" @click="load">重试</button>
    <section
      id="share-download-progress"
      ref="panel"
      class="file-transfer"
      aria-label="文件下载进度"
      hidden
    >
      <strong data-file-name class="file-name"></strong>
      <p data-file-status class="file-meta" role="status"></p>
      <progress aria-label="下载进度"></progress>
      <div class="file-actions">
        <button data-file-cancel type="button" class="text-button">取消下载</button>
        <button data-file-close type="button" class="text-button" hidden>关闭下载提示</button>
      </div>
    </section>
  </main>
</template>
