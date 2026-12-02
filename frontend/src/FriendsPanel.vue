<script setup>
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import DirectChat from './DirectChat.vue'

const props = defineProps({ user: Object, revision: Number, request: Function })
const panel = ref(null)
const opened = ref(false)
const contacts = ref({ friends: [], incoming: [], outgoing: [] })
const peer = ref(null)
const selected = computed(
  () =>
    peer.value &&
    contacts.value.friends.find(
      (person) => person.id === peer.value.id && person.generation === peer.value.generation,
    ),
)
const username = ref('')
const feedback = ref('')
const listError = ref('')
const loading = ref(false)
const acting = ref(false)
const removing = ref(null)
const conversationRevision = ref(0)
let active = true
let needsRefresh = false
let refreshing

// A notification arriving during a fetch queues a fresh snapshot.
function refresh() {
  needsRefresh = true
  if (refreshing) return refreshing
  refreshing = sync().finally(() => {
    refreshing = null
  })
  return refreshing
}
async function sync() {
  loading.value = true
  try {
    while (needsRefresh && active) {
      needsRefresh = false
      try {
        const next = await props.request('/api/friends')
        if (!active) return
        contacts.value = next
        listError.value = ''
        if (peer.value && !selected.value) {
          peer.value = null
          feedback.value = '好友关系已变更'
        }
        conversationRevision.value++
      } catch (error) {
        if (active) listError.value = error.message
      }
    }
  } finally {
    if (active) loading.value = false
  }
}
function show() {
  feedback.value = ''
  removing.value = null
  opened.value = true
  panel.value.showModal()
  void refresh()
}
function close() {
  panel.value.close()
}
function clearSelection() {
  peer.value = null
  removing.value = null
  feedback.value = ''
}
function closed() {
  opened.value = false
  username.value = ''
  clearSelection()
}
async function act(path, method, success, person, body) {
  if (acting.value) return
  acting.value = true
  feedback.value = ''
  try {
    const headers = {}
    if (person) headers['If-Match'] = String(person.generation)
    if (body) headers['Content-Type'] = 'application/json'
    await props.request(path, { method, headers, body: body ? JSON.stringify(body) : undefined })
    if (!active) return
    feedback.value = success
    removing.value = null
    if (body) username.value = ''
  } catch (error) {
    if (active) feedback.value = error.message
  } finally {
    if (active) {
      await refresh()
      acting.value = false
    }
  }
}
function requestFriend() {
  const name = username.value.trim()
  if (name) void act('/api/friends/requests', 'POST', '已发送好友申请', null, { username: name })
}
function relationship(person, action) {
  const path = '/api/friends/' + encodeURIComponent(person.id)
  if (action === 'accept') return act(path + '/accept', 'POST', '已接受好友申请', person)
  const feedback = { reject: '已拒绝好友申请', cancel: '已撤回好友申请', remove: '已删除好友' }
  return act(path, 'DELETE', feedback[action], person)
}
function startChat(person) {
  clearSelection()
  peer.value = person
  nextTick(() => panel.value?.querySelector('[data-chat-heading]')?.focus())
}
function focusRefresh() {
  if (document.visibilityState === 'visible') void refresh()
}
watch(() => props.revision, refresh)
onMounted(() => {
  void refresh()
  window.addEventListener('focus', focusRefresh)
  document.addEventListener('visibilitychange', focusRefresh)
})
onBeforeUnmount(() => {
  active = false
  window.removeEventListener('focus', focusRefresh)
  document.removeEventListener('visibilitychange', focusRefresh)
})
</script>

<template>
  <button type="button" class="secondary friends-entry" aria-label="好友" @click="show">
    好友
    <span v-if="contacts.incoming.length" :title="contacts.incoming.length + ' 条待处理申请'">{{
      contacts.incoming.length
    }}</span>
  </button>
  <Teleport to="body">
    <dialog ref="panel" class="friends-dialog" aria-label="好友" @close="closed">
      <div class="social-heading">
        <h2 v-if="!selected">好友</h2>
        <h2 v-else data-chat-heading tabindex="-1">与 {{ selected.username }} 私聊</h2>
        <button type="button" class="text-button" aria-label="关闭好友" @click="close">关闭</button>
      </div>
      <template v-if="opened && selected">
        <button type="button" class="text-button social-back" @click="clearSelection">返回好友</button>
        <DirectChat
          :key="selected.id + ':' + selected.generation"
          :user="user"
          :person="selected"
          :request="request"
          :revision="conversationRevision"
          @recheck="refresh"
        />
      </template>
      <div v-else class="friends-list">
        <form class="add-friend" @submit.prevent="requestFriend">
          <label for="friend-name">好友用户名</label>
          <div>
            <input
              id="friend-name"
              v-model="username"
              placeholder="输入完整用户名"
              autocomplete="off"
              autocapitalize="none"
              spellcheck="false"
              required
            />
            <button type="submit" class="primary" :disabled="acting">发送申请</button>
          </div>
        </form>
        <p v-if="feedback" class="social-feedback" role="status">{{ feedback }}</p>
        <section v-if="contacts.incoming.length" aria-label="收到的申请">
          <h3>收到的申请</h3>
          <ul>
            <li v-for="person in contacts.incoming" :key="person.id">
              <strong>{{ person.username }}</strong>
              <button
                type="button"
                class="secondary"
                :disabled="acting"
                @click="relationship(person, 'accept')"
              >
                接受
              </button>
              <button
                type="button"
                class="text-button"
                :disabled="acting"
                @click="relationship(person, 'reject')"
              >
                拒绝
              </button>
            </li>
          </ul>
        </section>
        <section v-if="contacts.outgoing.length" aria-label="已发送的申请">
          <h3>已发送的申请</h3>
          <ul>
            <li v-for="person in contacts.outgoing" :key="person.id">
              <strong>{{ person.username }}</strong>
              <button
                type="button"
                class="text-button"
                :disabled="acting"
                @click="relationship(person, 'cancel')"
              >
                撤回
              </button>
            </li>
          </ul>
        </section>
        <section aria-label="我的好友">
          <h3>我的好友</h3>
          <ul v-if="contacts.friends.length">
            <li v-for="person in contacts.friends" :key="person.id + ':' + person.generation">
              <strong>{{ person.username }}</strong>
              <template v-if="removing?.id === person.id && removing?.generation === person.generation">
                <small class="delete-note">删除后将停止私聊，重新成为好友可查看原记录。</small>
                <button
                  type="button"
                  class="danger"
                  :disabled="acting"
                  @click="relationship(person, 'remove')"
                >
                  确认删除
                </button>
                <button type="button" class="text-button" :disabled="acting" @click="removing = null">
                  取消
                </button>
              </template>
              <template v-else>
                <button type="button" class="secondary" @click="startChat(person)">私聊</button>
                <button type="button" class="text-button" @click="removing = person">删除好友</button>
              </template>
            </li>
          </ul>
          <p v-else class="social-empty">{{ loading ? '正在加载好友…' : '暂无好友' }}</p>
        </section>
      </div>
      <p v-if="listError" class="error" role="alert">
        {{ listError }} <button type="button" class="text-button" @click="refresh">刷新好友</button>
      </p>
    </dialog>
  </Teleport>
</template>
