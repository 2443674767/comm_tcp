<script setup>
import { ref } from 'vue'

const props = defineProps({ mode: String, submitAccount: Function })
const emit = defineEmits(['busy'])
const username = ref('')
const password = ref('')
const busy = ref(false)
const error = ref('')

async function submit() {
  if (busy.value) return
  const name = username.value.trim().normalize('NFC')
  error.value = ''
  if (props.mode === 'register' && !/^[\p{L}\p{Nd}_-]{2,24}$/u.test(name)) {
    error.value = '用户名需为 2–24 个字母、汉字、数字、下划线或连字符'
    return
  }
  busy.value = true
  emit('busy', true)
  try {
    await props.submitAccount(props.mode, name, password.value)
    password.value = ''
  } catch (cause) {
    error.value = cause.message
  } finally {
    busy.value = false
    emit('busy', false)
  }
}
</script>
<template>
  <form class="account-form" @submit.prevent="submit">
    <label for="account-name">用户名</label>
    <input
      id="account-name"
      v-model="username"
      type="text"
      autocomplete="username"
      autocapitalize="none"
      spellcheck="false"
      required
      :aria-describedby="mode === 'register' ? 'username-help' : undefined"
    />
    <small v-if="mode === 'register'" id="username-help">2–24 个字母、汉字、数字、下划线或连字符</small>
    <label for="account-password">密码</label>
    <input
      id="account-password"
      v-model="password"
      type="password"
      :autocomplete="mode === 'register' ? 'new-password' : 'current-password'"
      aria-describedby="password-help"
    />
    <small id="password-help">{{ mode === 'register' ? '密码可留空。留空后，知道用户名的人即可登录。' : '如果注册时留空，此处也请留空。' }}</small>
    <button class="primary" type="submit" :disabled="busy">
      {{ mode === 'register' ? '注册并进入' : '登录并进入' }} <span aria-hidden="true">↗</span>
    </button>
    <p v-if="error" role="alert" class="error">{{ error }}</p>
  </form>
</template>
