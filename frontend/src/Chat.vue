<script setup>
import { computed, ref, onMounted, onBeforeUnmount } from 'vue'
import { createChatState, startChat } from './chat'
import LoginScreen from './LoginScreen.vue'
import ChatMessage from './ChatMessage.vue'
import Avatar from './Avatar.vue'
import PhotoTools from './PhotoTools.vue'
import FriendsPanel from './FriendsPanel.vue'
import './social.css'

const photos = ref(null)
const state = createChatState()
const messages = computed(() => [...state.messages.values()].sort((a, b) => a.id - b.id))
let chat
onMounted(() => {
  chat = startChat(state, photos.value)
})
onBeforeUnmount(() => chat?.close())

function submitOnEnter(event) {
  if (
    event.key === 'Enter' &&
    !event.shiftKey &&
    !event.isComposing &&
    matchMedia('(min-width:641px)').matches
  ) {
    event.preventDefault()
    chat.sendText()
  }
}
</script>

<template>
  <div id="notice" role="status" aria-live="polite" :hidden="!state.notice">{{ state.notice }}</div>
  <LoginScreen
    v-if="!state.user"
    :login="(name) => chat.login(name)"
    :account-login="(mode, name, password) => chat.accountLogin(mode, name, password)"
  />
  <main id="app" class="app-shell" :hidden="!state.user">
    <aside class="sidebar">
      <div class="brand">
        <div class="brand-icon small" aria-hidden="true">邻</div>
        <div><strong>邻语</strong><span>LAN CHAT</span></div>
        <span class="local-badge">局域网</span>
      </div>
      <section class="channel-nav" aria-label="频道">
        <label for="channel-select">当前频道</label>
        <div class="channel-picker">
          <select
            id="channel-select"
            aria-label="当前频道"
            :value="state.channel"
            @change="chat.switchChannel($event.target.value)"
          >
            <option v-for="channel in state.channels" :key="channel.id" :value="channel.id">
              {{ channel.name }}
            </option></select
          ><button id="new-channel" class="secondary" aria-label="创建频道" title="创建频道">＋</button>
        </div>
        <form id="channel-form" hidden>
          <label for="channel-name">频道名称</label
          ><input id="channel-name" maxlength="24" placeholder="给频道起个名字" required />
          <div>
            <button class="primary" type="submit" id="create-channel">确认创建</button
            ><button type="button" id="cancel-channel" class="text-button">取消</button>
          </div>
          <p id="channel-error" class="error" role="alert"></p>
        </form>
        <button id="sound-toggle" class="text-button" aria-label="关闭提示音" aria-pressed="true">
          提示音：开</button
        ><small id="sound-help">点击页面后启用提示音</small>
      </section>
      <section class="voice-card" aria-labelledby="voice-title">
        <div class="section-heading">
          <h2 id="voice-title">♫ 群语音</h2>
          <span id="voice-count">{{ state.voiceMembers.length }} / 5</span>
        </div>
        <small id="voice-diagnostic" hidden></small>
        <p id="voice-status">随时加入，一起聊聊</p>
        <div id="voice-members" class="voice-members">
          <span v-for="member in state.voiceMembers" :key="member.id" class="voice-chip"
            >{{ member.nickname }}{{ member.id === state.user?.id ? ' · 你' : '' }}</span
          >
        </div>
        <button id="join-voice" class="primary">加入群语音</button>
        <div id="voice-controls" class="voice-controls" hidden>
          <button id="mute-voice" class="secondary" aria-label="静音麦克风">静音</button
          ><button id="leave-voice" class="danger" aria-label="退出群语音">退出语音</button>
        </div>
        <div id="camera-controls" class="camera-controls" hidden>
          <button id="camera-toggle" class="secondary" aria-pressed="false">开启摄像头</button
          ><button id="camera-switch" class="secondary" disabled>切换镜头</button>
        </div>
        <button id="invite-open" class="secondary invite-open">拉人进语音</button>
        <button id="enable-audio" class="text-button" hidden>点击开启通话声音</button>
        <small class="voice-hint">自由加入 · 最多 5 人 · 通话不录制</small>
      </section>
      <section class="online-section">
        <div class="section-heading">
          <h2>在线伙伴</h2>
          <span id="online-count">{{ state.presence.length }}</span>
        </div>
        <ul id="online-users">
          <li v-for="person in state.presence" :key="person.id">
            <Avatar :person="person" /><span class="online-name">{{ person.nickname }}</span
            ><small v-if="person.id === state.user?.id">你</small><i class="online-dot"></i>
          </li>
        </ul>
      </section>
      <div class="profile">
        <Avatar v-if="state.user" id="my-avatar" :person="state.user" />
        <div class="profile-copy">
          <strong id="my-name">{{ state.user?.nickname }}</strong><small>在这里，畅所欲言</small>
        </div>
        <button
          id="logout"
          @click="chat.logout()"
          class="icon-button"
          aria-label="退出登录"
          title="退出登录"
        >
          ↪
        </button>
      </div>
    </aside>
    <section class="chat-panel" aria-label="频道聊天">
      <header class="chat-header">
        <div>
          <h1>
            <span>#</span>
            <strong id="channel-title">{{
              state.channels.find((c) => c.id === state.channel)?.name || '公共频道'
            }}</strong>
          </h1>
          <p>聊天记录会保留，共享文件可在到期前下载。</p>
        </div>
        <div class="chat-header-tools">
          <FriendsPanel
            v-if="state.user?.account_id"
            :key="state.user.id"
            :user="state.user"
            :revision="state.socialRevision"
            :request="(path, options) => chat.api(path, options)"
          />
          <div id="connection" class="connection" :data-state="state.connection">
            <i></i><span id="connection-label">{{ state.connectionLabel }}</span>
          </div>
        </div>
      </header>
      <section id="video-grid" class="video-grid" aria-label="视频通话" hidden></section>
      <div id="messages-scroll" class="messages-scroll">
        <button id="load-older" class="load-older" hidden>查看更早的消息 ↑</button>
        <div id="empty-state" class="empty-state" :hidden="state.messages.size > 0">
          <span>✦</span>
          <h2>好聊的事，从一句你好开始</h2>
          <p>文字、语音，或直接加入群语音。<br />每个频道，拥有独立的聊天和语音。</p>
        </div>
        <div id="messages" aria-live="polite" aria-relevant="additions">
          <ChatMessage
            v-for="message in messages"
            :key="message.id"
            :message="message"
            :own="message.session_id === state.user?.id"
            :status="state.fileStatuses.get(message.file?.id)"
            @notice="chat.notice($event)"
            @photo="photos.view($event)"
            @download="chat.download($event)"
          />
        </div>
      </div>
      <button id="new-messages" class="new-messages" hidden>有新消息 ↓</button>
      <div class="composer-wrap">
        <PhotoTools
          ref="photos"
          :state="state"
          :upload="(item) => chat.uploadPhoto(item)"
          @notice="chat.notice($event)"
        />
        <div class="file-tools">
          <button id="open-file-upload" type="button" class="text-button">发送文件</button>
          <button id="open-file-manager" type="button" class="text-button">管理文件</button>
        </div>
        <section id="file-upload-transfer" class="file-transfer" aria-label="文件上传进度" hidden>
          <strong id="file-upload-name" class="file-name"></strong>
          <p id="file-upload-status" class="file-meta" role="status"></p>
          <progress id="file-upload-progress" aria-label="上传进度"></progress>
          <div class="file-actions">
            <button id="cancel-file-transfer" type="button" class="text-button">取消上传</button>
            <button id="retry-file-transfer" type="button" class="secondary" hidden>重试上传</button>
            <button id="close-file-transfer" type="button" class="text-button" hidden>
              关闭上传提示
            </button>
          </div>
        </section>
        <section id="file-download" class="file-transfer" aria-label="文件下载进度" hidden>
          <strong data-file-name class="file-name"></strong>
          <p data-file-status class="file-meta" role="status"></p>
          <progress aria-label="下载进度"></progress>
          <div class="file-actions">
            <button data-file-cancel type="button" class="text-button">取消下载</button>
            <button data-file-close type="button" class="text-button" hidden>关闭下载提示</button>
          </div>
        </section>
        <section id="record-panel" class="record-panel" aria-label="录音预览" hidden>
          <div class="record-top">
            <span id="record-label">● 正在录音</span><strong id="record-time">00:00</strong>
          </div>
          <audio id="record-preview" controls hidden></audio>
          <div class="record-actions">
            <button id="discard-record" class="text-button">取消录音</button
            ><button id="stop-record" class="secondary" aria-label="结束录音">结束录音</button
            ><button id="send-record" class="primary" aria-label="发送录音" hidden>发送录音 ↑</button>
          </div>
        </section>
        <form id="message-form" @submit.prevent="chat.sendText()">
          <div class="composer">
            <textarea
              id="message-input"
              v-model="state.draft"
              @keydown="submitOnEnter"
              aria-label="消息内容"
              placeholder="说点什么，让大家听见…"
              rows="2"
              maxlength="4000"
            ></textarea>
            <div class="composer-toolbar">
              <button id="record-button" type="button" class="record-button" aria-label="录制语音">
                <svg
                  viewBox="0 0 24 24"
                  fill="none"
                  stroke="currentColor"
                  stroke-width="1.7"
                  aria-hidden="true"
                >
                  <rect x="9" y="2" width="6" height="13" rx="3" />
                  <path d="M5 10v2a7 7 0 0 0 14 0v-2M12 19v3M8 22h8" /></svg
                ><span>语音消息</span></button
              ><span id="char-count" class="char-count">{{ Array.from(state.draft).length }} / 4000</span
              ><button
                id="send-button"
                :disabled="state.sending"
                type="submit"
                class="primary send-button"
                aria-label="发送消息"
              >
                发送 <span aria-hidden="true">↑</span>
              </button>
            </div>
          </div>
        </form>
        <div class="composer-foot">
          <span>当前频道的伙伴都能看到消息</span><span>Enter 发送 · Shift + Enter 换行</span>
        </div>
      </div>
    </section>
  </main>
  <div id="incoming-invites" class="incoming-invites"></div>
  <div id="invite-overlay" class="overlay" hidden>
    <section class="invite-picker" role="dialog" aria-modal="true" aria-labelledby="invite-title">
      <div class="section-heading">
        <h2 id="invite-title">拉人进语音</h2>
        <button id="invite-all" type="button" class="text-button">全选</button>
      </div>
      <p class="invite-intro">
        勾选在线的伙伴，不限频道。对方会听到铃声，接受后自动切换到本频道并加入语音。
      </p>
      <ul id="invite-list"></ul>
      <p id="invite-empty" class="invite-empty" hidden>暂时没有其他在线伙伴</p>
      <p id="invite-error" class="error" role="alert"></p>
      <div class="invite-actions">
        <button id="invite-cancel" type="button" class="text-button">取消</button
        ><button id="invite-send" type="button" class="primary" disabled>拉进语音</button>
      </div>
    </section>
  </div>
  <dialog id="file-upload-dialog" class="file-dialog" aria-labelledby="file-upload-title">
    <form id="file-upload-form">
      <h2 id="file-upload-title">发送文件</h2>
      <div class="file-field">
        <label for="file-upload-input">选择文件</label>
        <input id="file-upload-input" type="file" required />
        <small id="file-limit" class="file-meta">单个文件最大 4 GiB</small>
        <p id="file-input-summary" class="file-meta file-name"></p>
      </div>
      <fieldset class="file-mode">
        <legend>分享方式</legend>
        <label
          ><input type="radio" name="mode" value="channel" checked />
          <span
            ><strong>频道公开</strong
            ><small class="file-meta"
              >在「<span id="file-upload-target"></span>」分享，登录后可下载</small
            ></span
          >
        </label>
        <label
          ><input type="radio" name="mode" value="private" />
          <span
            ><strong>私有链接</strong
            ><small class="file-meta">拿到链接的人可直接下载，不发到频道</small></span
          >
        </label>
      </fieldset>
      <div class="file-field file-retention">
        <label for="file-retention">保留天数</label>
        <input
          id="file-retention"
          type="number"
          min="1"
          max="365"
          step="1"
          value="30"
          required
          aria-describedby="file-retention-range"
        />
        <small id="file-retention-range" class="file-meta">可选 1–365 天</small>
      </div>
      <p id="file-upload-error" class="file-error" role="alert"></p>
      <div class="file-actions">
        <button id="close-file-upload" type="button" class="text-button">取消</button>
        <button type="submit" class="primary">开始上传</button>
      </div>
    </form>
  </dialog>
  <dialog id="file-manager" class="file-dialog file-manager" aria-labelledby="file-manager-title">
    <div class="file-manager-header">
      <h2 id="file-manager-title">管理文件</h2>
      <button id="refresh-file-manager" type="button" class="text-button">刷新</button>
      <button id="close-file-manager" type="button" class="secondary">关闭管理</button>
    </div>
    <p class="file-meta">仅显示此浏览器上传的文件。重新登录后仍可管理。</p>
    <p id="file-manager-status" class="file-meta" role="status"></p>
    <ul id="file-manager-list"></ul>
    <p id="file-manager-feedback" class="file-meta" role="status"></p>
  </dialog>
  <div id="remote-audio" hidden></div>
</template>
