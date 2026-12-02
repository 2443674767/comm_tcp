<script setup>
import { computed, nextTick, onBeforeUnmount, onMounted, ref, shallowReactive, watch } from 'vue'

const props = defineProps({ user: Object, person: Object, revision: Number, request: Function })
const emit = defineEmits(['recheck'])
const path = '/api/friends/' + encodeURIComponent(props.person.id) + '/messages'
const headers = { 'If-Match': String(props.person.generation) }
const messages = shallowReactive(new Map())
const sorted = computed(() => [...messages.values()].sort((a, b) => a.id - b.id))
const viewport = ref(null)
const older = ref(false),
  paging = ref(false),
  loading = ref(true),
  sending = ref(false)
const historyError = ref(''),
  deliveryError = ref(''),
  draft = ref('')
let active = true,
  syncing = false,
  queued = false,
  retry = null
let historyVersion = 0
let previousHead = 0
const date = new Intl.DateTimeFormat('zh-CN', {
  month: '2-digit',
  day: '2-digit',
  hour: '2-digit',
  minute: '2-digit',
  hour12: false,
})

function bottom() {
  if (viewport.value) viewport.value.scrollTop = viewport.value.scrollHeight
}
function nearBottom() {
  const el = viewport.value
  return !el || el.scrollHeight - el.scrollTop - el.clientHeight < 70
}
function report(error, field) {
  if (!active) return
  field.value = error.message
  if ([403, 404, 409, 412].includes(error.status)) emit('recheck')
}
async function refresh() {
  queued = true
  if (syncing) return
  syncing = true
  try {
    while (queued && active) {
      queued = false
      try {
        const page = await props.request(path, { headers })
        if (!active) return
        const follow = nearBottom()
        // If we missed a whole page, replace the window so earlier messages remain reachable via "before".
        if (!previousHead || (page.length === 50 && page[0].id > previousHead)) {
          historyVersion++
          // Preserve acknowledged sends which are newer than this HTTP snapshot.
          const newest = page.at(-1)?.id || 0
          for (const key of messages.keys()) if (key <= newest) messages.delete(key)
          older.value = page.length === 50
        }
        previousHead = page.at(-1)?.id || previousHead
        for (const message of page) messages.set(message.id, message)
        historyError.value = ''
        if (follow) nextTick(bottom)
      } catch (error) {
        report(error, historyError)
      } finally {
        if (active) loading.value = false
      }
    }
  } finally {
    syncing = false
  }
}
async function loadOlder() {
  if (paging.value || !sorted.value.length) return
  paging.value = true
  const version = historyVersion
  const first = sorted.value[0].id
  try {
    const page = await props.request(path + '?before=' + first, { headers })
    if (!active || version !== historyVersion) return
    const el = viewport.value,
      previousHeight = el.scrollHeight
    for (const message of page) messages.set(message.id, message)
    older.value = page.length === 50
    historyError.value = ''
    await nextTick()
    if (active && version === historyVersion) el.scrollTop += el.scrollHeight - previousHeight
  } catch (error) {
    report(error, historyError)
  } finally {
    if (active) paging.value = false
  }
}
async function send() {
  const text = draft.value.trim()
  if (!text || sending.value) return
  const clientID = retry?.text === text ? retry.clientID : crypto.randomUUID()
  retry = { text, clientID }
  sending.value = true
  deliveryError.value = ''
  try {
    const message = await props.request(path, {
      method: 'POST',
      headers: { ...headers, 'Content-Type': 'application/json' },
      body: JSON.stringify({ client_id: clientID, text }),
    })
    if (!active) return
    messages.set(message.id, message)
    if (draft.value.trim() === text) draft.value = ''
    retry = null
    nextTick(bottom)
  } catch (error) {
    report(error, deliveryError)
  } finally {
    if (active) sending.value = false
  }
}
function shortcut(event) {
  if (
    event.key === 'Enter' &&
    !event.shiftKey &&
    !event.isComposing &&
    matchMedia('(min-width:641px)').matches
  ) {
    event.preventDefault()
    send()
  }
}
watch(() => props.revision, refresh)
onMounted(refresh)
onBeforeUnmount(() => {
  active = false
})
</script>
<template>
  <div class="direct-conversation">
    <div ref="viewport" class="direct-history" role="log" aria-label="私聊记录">
      <button v-if="older" type="button" class="load-older" :disabled="paging" @click="loadOlder">
        查看更早的私聊
      </button>
      <p v-if="!sorted.length" class="social-empty">{{ loading ? '正在加载私聊…' : '暂无私聊消息' }}</p>
      <article
        v-for="message in sorted"
        :key="message.id"
        class="direct-message"
        :class="{ own: message.sender_id === user.account_id }"
      >
        <div class="direct-meta">
          <span>{{ message.sender_id === user.account_id ? '我' : person.username }}</span>
          <time :datetime="message.created_at">{{ date.format(new Date(message.created_at)) }}</time>
        </div>
        <p>{{ message.text }}</p>
      </article>
    </div>
    <p v-if="historyError" class="error" role="alert">
      {{ historyError }} <button class="text-button" type="button" @click="refresh">刷新私聊</button>
    </p>
    <form class="direct-compose" @submit.prevent="send">
      <label for="private-draft">私聊内容</label>
      <textarea
        id="private-draft"
        v-model="draft"
        rows="2"
        maxlength="4000"
        placeholder="写下私聊消息"
        @keydown="shortcut"
      ></textarea>
      <p v-if="deliveryError" class="error" role="alert">{{ deliveryError }}</p>
      <button type="submit" class="primary" :disabled="sending || !draft.trim()">发送私聊</button>
    </form>
  </div>
</template>
