<script setup>
import { ref } from 'vue'
import AccountForm from './AccountForm.vue'

const props = defineProps({ login: Function, accountLogin: Function })
const mode = ref('guest')
const modes = [
  ['guest', '游客进入'],
  ['login', '账号登录'],
  ['register', '注册账号'],
]
const nickname = ref('')
const busy = ref(false)
const error = ref('')
function switchMode(value) {
  mode.value = value
  error.value = ''
}
async function submit() {
  if (busy.value) return
  busy.value = true
  error.value = ''
  try {
    await props.login(nickname.value.trim())
  } catch (cause) {
    error.value = cause.message
  } finally {
    busy.value = false
  }
}
</script>

<template>
  <main id="login-screen" class="login-screen">
    <section class="login-card">
      <div class="brand-icon" aria-hidden="true">邻</div>
      <span class="eyebrow">LAN CHAT / 在同一个网络里</span>
      <h1>邻近一点，<br />聊得自在。</h1>
      <p class="intro">一个属于大家的小聊天室。<br />和在线的伙伴打个招呼。</p>
      <div class="login-modes" role="group" aria-label="登录方式">
        <button
          v-for="[value, label] in modes"
          :key="value"
          type="button"
          :disabled="busy"
          :aria-pressed="mode === value"
          @click="switchMode(value)"
        >
          {{ label }}
        </button>
      </div>
      <form v-if="mode === 'guest'" id="login-form" @submit.prevent="submit">
        <label for="nickname">你的昵称</label
        ><input
          v-model="nickname"
          id="nickname"
          autocomplete="nickname"
          maxlength="24"
          placeholder="大家怎么称呼你？"
          required
        /><button class="primary" id="login-submit" :disabled="busy" type="submit">
          进入聊天室 <span aria-hidden="true">↗</span>
        </button>
        <p id="login-error" class="error" role="alert">{{ error }}</p>
      </form>
      <AccountForm
        v-else
        :key="mode"
        :mode="mode"
        :submit-account="props.accountLogin"
        @busy="busy = $event"
      />
      <div class="login-features">
        <span>✦ 共享聊天记录</span><span>◉ 语音消息</span><span>♫ 群语音</span>
      </div>
      <p class="fineprint">
        {{
          mode === 'guest' ? '昵称仅用于频道内显示 · 可查看频道历史消息' : '使用账号添加好友和收发私聊'
        }}
      </p>
    </section>
    <aside class="login-art" aria-hidden="true">
      <div class="orbit orbit-one"></div>
      <div class="orbit orbit-two"></div>
      <div class="art-bubble bubble-one">在吗？一起聊聊。<i>刚刚</i></div>
      <div class="art-bubble bubble-two">当然，随时在线。<span>✦</span></div>
      <div class="sound-card">
        <div class="sound-bars"><b></b><b></b><b></b><b></b><b></b><b></b><b></b><b></b><b></b></div>
        <small>让声音，拉近距离</small>
      </div>
      <div class="art-caption">SAME NETWORK.<br />MORE CONNECTION.</div>
    </aside>
  </main>
</template>
