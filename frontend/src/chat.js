import { nextTick, shallowReactive } from 'vue'
import { setupNotifications } from './notifications'
import { setupMedia } from './media'
import { setupInvites } from './invites'
import { setupFiles } from './files'
const $ = (id) => document.getElementById(id)
export function createChatState() {
  return shallowReactive({
    channel: 'public',
    channels: [],
    voiceChannel: null,
    draft: '',
    notice: '',
    socialRevision: 0,
    presence: [],
    connection: 'connecting',
    connectionLabel: '连接中',
    fileStatuses: shallowReactive(new Map()),
    user: null,
    ws: null,
    retry: null,
    epoch: 0,
    liveMessages: new Set(),
    messages: shallowReactive(new Map()),
    firstPage: true,
    historyCursor: 0,
    older: true,
    syncing: false,
    resyncRequested: false,
    historyRetry: null,
    pc: null,
    mic: null,
    joining: false,
    voiceEpoch: 0,
    voiceCallID: null,
    recorder: null,
    recordStream: null,
    recordTimer: null,
    recordStarted: 0,
    recordBlob: null,
    recordURL: null,
    recordID: null,
    recordCancelled: false,
    recordingBusy: false,
    sending: false,
    retryText: null,
    online: [],
    voiceMembers: [],
    inviteSelected: new Set(),
    inviting: false,
    incoming: new Map(),
  })
}

export function startChat(state, photos) {
  const lifecycle = new AbortController()
  let noticeTimer
  function notice(text) {
    state.notice = text
    clearTimeout(noticeTimer)
    noticeTimer = setTimeout(() => {
      state.notice = ''
    }, 6500)
  }
  function setConnection(status, label) {
    state.connection = status
    state.connectionLabel = label
  }
  async function api(path, options = {}) {
    const requestUser = state.user
    const controller = new AbortController()
    const timer = setTimeout(() => controller.abort(), 30000)
    try {
      const response = await fetch(path, {
        credentials: 'same-origin',
        ...options,
        signal: controller.signal,
      })
      const result = await response.json()
      if (!response.ok) {
        const error = new Error(result.error || '请求失败，请重试')
        error.status = response.status
        if (response.status === 401 && requestUser && requestUser === state.user) resetSession()
        throw error
      }
      return result
    } catch (error) {
      if (error.name === 'AbortError') throw new Error('请求超时，请检查连接后重试')
      throw error
    } finally {
      clearTimeout(timer)
    }
  }
  const jsonOptions = (method, body) => ({
    method,
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(body),
  })
  const id = () => crypto.randomUUID()
  // Each tab selects its own channel; all API calls carry an immutable channel.
  function channelURL(path, channel = state.channel) {
    if (channel === 'public') return path
    return `${path}${path.includes('?') ? '&' : '?'}channel_id=${encodeURIComponent(channel)}`
  }
  const notifications = setupNotifications(lifecycle.signal)
  const { cancelAnnouncements, announceVoiceEvent, playNotification } = notifications
  async function refreshChannels() {
    const user = state.user
    if (!user) return
    try {
      const channels = await api('/api/channels')
      if (state.user !== user) return
      state.channels = [...new Map([...state.channels, ...channels].map((c) => [c.id, c])).values()]
    } catch (e) {
      if (state.user === user) notice(e.message)
    }
  }
  function clearChannel() {
    photos.clear()
    cancelAnnouncements()
    closeInvitePicker()
    state.epoch++
    clearTimeout(state.retry)
    clearTimeout(state.historyRetry)
    state.retry = null
    if (state.ws) {
      state.ws.onclose = null
      state.ws.close()
      state.ws = null
    }
    discardRecording()
    state.recorder = null
    state.recordingBusy = false
    state.messages.clear()
    state.liveMessages.clear()
    state.firstPage = true
    state.historyCursor = 0
    state.syncing = false
    state.resyncRequested = false
    state.older = true
    state.retryText = null
    state.sending = false
    state.draft = ''
    $('load-older').hidden = true
    $('load-older').disabled = false
    $('new-messages').hidden = true
    showUsers([])
    showVoiceMembers([])
  }
  function switchChannel(channel) {
    if (channel === state.channel) return
    leaveVoice()
    clearChannel()
    state.channel = channel
    try {
      sessionStorage.setItem('lan-chat-channel', channel)
    } catch {}
    connect()
  }
  $('new-channel').onclick = () => {
    $('channel-form').hidden = !$('channel-form').hidden
    if (!$('channel-form').hidden) $('channel-name').focus()
  }
  $('cancel-channel').onclick = () => {
    $('channel-form').hidden = true
  }
  $('channel-form').onsubmit = async (event) => {
    event.preventDefault()
    const user = state.user
    $('create-channel').disabled = true
    $('channel-error').textContent = ''
    try {
      const channel = await api(
        '/api/channels',
        jsonOptions('POST', { name: $('channel-name').value.trim() }),
      )
      if (state.user !== user) return
      await refreshChannels()
      if (state.user !== user) return
      if (!state.channels.some((c) => c.id === channel.id)) state.channels = [...state.channels, channel]
      switchChannel(channel.id)
      $('channel-form').hidden = true
      $('channel-name').value = ''
    } catch (e) {
      if (state.user === user) $('channel-error').textContent = e.message
    } finally {
      $('create-channel').disabled = false
    }
  }
  function resetSession() {
    files.clear()
    leaveVoice(false)
    clearIncoming()
    state.online = []
    state.user = null
    clearChannel()
    state.channel = 'public'
    state.channels = []
    $('channel-form').hidden = true
  }
  async function enter(user) {
    state.user = user
    state.epoch++
    const epoch = state.epoch
    void files.refresh()
    await refreshChannels()
    if (epoch !== state.epoch) return
    let remembered
    try {
      remembered = sessionStorage.getItem('lan-chat-channel')
    } catch {}
    state.channel = state.channels.some((c) => c.id === remembered) ? remembered : 'public'
    connect()
    if (new URLSearchParams(location.search).get('diagnose') === '1') runVoiceDiagnostic()
  }
  async function login(nickname) {
    await enter(await api('/api/login', jsonOptions('POST', { nickname })))
  }
  async function accountLogin(mode, username, password) {
    const path = mode === 'register' ? '/api/accounts/register' : '/api/accounts/login'
    await enter(await api(path, jsonOptions('POST', { username, password })))
  }
  async function logout() {
    files.clear()
    try {
      await api('/api/logout', jsonOptions('POST', {}))
      resetSession()
    } catch (e) {
      notice(e.message)
      void files.refresh()
    }
  }
  function connect() {
    if (!state.user) return
    clearTimeout(state.retry)
    const epoch = state.epoch
    setConnection('connecting', '连接中')
    const ws = new WebSocket(
      `${location.protocol === 'https:' ? 'wss:' : 'ws:'}//${location.host}${channelURL('/ws')}`,
    )
    state.ws = ws
    ws.onmessage = (event) => {
      if (epoch !== state.epoch || state.ws !== ws) return
      try {
        const data = JSON.parse(event.data)
        if (data.type === 'ready') {
          setConnection('online', '已连接')
          state.socialRevision++
          syncHistory(epoch)
          refreshChannels()
        } else if (data.type === 'social_changed') {
          state.socialRevision++
        } else if (data.type === 'message') {
          const m = data.message
          if (!m.channel_id || m.channel_id === state.channel) {
            if (!state.liveMessages.has(m.id) && m.session_id !== state.user?.id) playNotification()
            state.liveMessages.add(m.id)
            addMessage(m)
          }
        } else if (data.type === 'presence') showUsers(data.users)
        else if (data.type === 'online') {
          state.online = data.users
          renderInvitePicker()
        } else if (data.type === 'voice') showVoiceMembers(data.members)
        else if (data.type === 'voice_event') {
          announceVoiceEvent(data.action, data.member.nickname)
          notice(`${data.member.nickname}${data.action === 'join' ? '加入' : '退出'}了群语音`)
        } else if (data.type === 'voice_invite') receiveInvite(data)
        else if (data.type === 'voice_invite_end') endInvite(data)
        else if (data.type === 'voice_invite_reply')
          notice(`${data.user.nickname} ${inviteReplies[data.action] || '没有加入语音'}`)
        else if (data.type === 'channels_changed') refreshChannels()
        else if (data.type === 'file_changed') files.changed(data)
      } catch (e) {
        notice('消息解析失败，请刷新页面重试')
      }
    }
    ws.onclose = () => {
      if (epoch !== state.epoch) return
      cancelAnnouncements()
      setConnection('offline', '已断开 · 重连中')
      if (state.pc || state.joining) {
        leaveVoice(false)
        notice('网络中断，已退出群语音；恢复连接后可重新加入')
      }
      state.retry = setTimeout(() => {
        api('/api/me')
          .then((user) => {
            if (epoch !== state.epoch) return
            if (user.id !== state.user?.id) {
              resetSession()
              enter(user)
            } else connect()
          })
          .catch(() => {
            if (epoch === state.epoch && state.user) state.retry = setTimeout(connect, 3000)
          })
      }, 1500)
    }
    ws.onerror = () => ws.close()
  }
  function showUsers(users) {
    state.presence = users || []
  }
  function showVoiceMembers(members) {
    state.voiceMembers = members || []
    renderInvitePicker()
    renderVideoTiles()
  }
  const nearBottom = () => {
    const el = $('messages-scroll')
    return el.scrollHeight - el.scrollTop - el.clientHeight < 90
  }
  function bottom() {
    const el = $('messages-scroll')
    el.scrollTop = el.scrollHeight
    $('new-messages').hidden = true
  }
  $('new-messages').onclick = bottom
  $('messages-scroll').onscroll = () => {
    if (nearBottom()) $('new-messages').hidden = true
  }
  function addMessage(message, quiet = false) {
    if (
      !state.user ||
      (message.channel_id && message.channel_id !== state.channel) ||
      state.messages.has(message.id)
    )
      return
    const follow = nearBottom() || message.session_id === state.user.id
    state.messages.set(message.id, message)
    if (quiet) return
    if (follow) nextTick(bottom)
    else $('new-messages').hidden = false
  }
  async function syncHistory(epoch) {
    if (state.syncing) {
      state.resyncRequested = true
      return
    }
    clearTimeout(state.historyRetry)
    state.syncing = true
    state.resyncRequested = false
    try {
      if (state.firstPage) {
        const page = await api(channelURL('/api/messages'))
        if (epoch !== state.epoch) return
        for (const m of page) addMessage(m, true)
        state.older = page.length === 50
        state.historyCursor = page.at(-1)?.id || 0
        state.firstPage = false
        await nextTick()
        if (epoch === state.epoch) bottom()
      } else {
        let cursor = state.historyCursor
        let page
        do {
          page = await api(channelURL(`/api/messages?after=${cursor}`))
          if (epoch !== state.epoch) return
          for (const m of page) addMessage(m)
          if (page.length) {
            cursor = page.at(-1).id
            state.historyCursor = cursor
          }
        } while (page.length === 50)
      }
      $('load-older').hidden = !state.older
    } catch (e) {
      if (epoch !== state.epoch) return
      notice(`历史消息加载失败：${e.message}`)
      if (epoch === state.epoch) state.historyRetry = setTimeout(() => syncHistory(epoch), 3000)
    } finally {
      if (epoch === state.epoch) {
        state.syncing = false
        if (state.resyncRequested) queueMicrotask(() => syncHistory(epoch))
      }
    }
  }
  $('load-older').onclick = async () => {
    const epoch = state.epoch
    const scroll = $('messages-scroll')
    const height = scroll.scrollHeight
    $('load-older').disabled = true
    try {
      const oldest = Math.min(...state.messages.keys())
      const page = await api(channelURL(`/api/messages?before=${oldest}`))
      if (epoch !== state.epoch) return
      for (const m of page) addMessage(m, true)
      state.older = page.length === 50
      $('load-older').hidden = !state.older
      await nextTick()
      if (epoch === state.epoch) scroll.scrollTop += scroll.scrollHeight - height
    } catch (e) {
      if (epoch === state.epoch) notice(e.message)
    } finally {
      if (epoch === state.epoch) $('load-older').disabled = false
    }
  }
  async function sendText() {
    const text = state.draft.trim()
    if (!text || state.sending) return
    const epoch = state.epoch
    state.sending = true
    const clientID = state.retryText?.text === text ? state.retryText.clientID : id()
    state.retryText = { text, clientID }
    try {
      const message = await api(
        channelURL('/api/messages'),
        jsonOptions('POST', { text, client_id: clientID }),
      )
      if (epoch !== state.epoch) return
      addMessage(message)
      if (state.draft.trim() === text) state.draft = ''
      state.retryText = null
      nextTick(bottom)
    } catch (error) {
      if (epoch === state.epoch) notice('发送失败，内容已保留：' + error.message)
    } finally {
      if (epoch === state.epoch) state.sending = false
    }
  }

  const media = setupMedia({
    state,
    api,
    channelURL,
    jsonOptions,
    notice,
    addMessage,
    bottom,
    id,
    notifications,
  })
  const { leaveVoice, joinVoice, discardRecording, renderVideoTiles, runVoiceDiagnostic } = media
  const {
    inviteReplies,
    renderInvitePicker,
    closeInvitePicker,
    receiveInvite,
    endInvite,
    clearIncoming,
  } = setupInvites({
    state,
    api,
    channelURL,
    jsonOptions,
    notice,
    id,
    joinVoice,
    refreshChannels,
    switchChannel,
    notifications,
    signal: lifecycle.signal,
  })

  function disconnect() {
    photos.clear()
    files.clear()
    cancelAnnouncements()
    clearIncoming()
    discardRecording()
    if (state.pc || state.joining) {
      const callID = state.voiceCallID,
        channel = state.voiceChannel
      leaveVoice(false)
      if (callID)
        fetch(channelURL(`/api/voice?call_id=${encodeURIComponent(callID)}`, channel), {
          method: 'DELETE',
          keepalive: true,
        }).catch(() => {})
    }
    if (state.ws) {
      state.ws.onclose = null
      state.ws.close()
    }
    clearTimeout(state.retry)
    clearTimeout(state.historyRetry)
  }
  window.addEventListener('pagehide', disconnect, { signal: lifecycle.signal })
  window.addEventListener(
    'pageshow',
    (event) => {
      if (event.persisted && state.user) {
        void files.refresh()
        if (state.ws?.readyState === WebSocket.CLOSED) connect()
      }
    },
    { signal: lifecycle.signal },
  )
  async function uploadPhoto({ blob, clientID, channel, epoch }) {
    const form = new FormData()
    form.append('photo', blob, 'photo.jpg')
    form.append('client_id', clientID)
    const message = await api(channelURL('/api/photos', channel), { method: 'POST', body: form })
    if (state.epoch === epoch) addMessage(message)
  }
  const files = setupFiles({ state, api, channelURL, notice, addMessage, id })
  api('/api/me')
    .then(enter)
    .catch((e) => {
      if (e.status !== 401) notice('暂时无法连接服务器，请检查网络后登录')
    })
  return {
    login,
    accountLogin,
    api,
    logout,
    switchChannel,
    sendText,
    notice,
    uploadPhoto,
    download: files.download,
    close() {
      lifecycle.abort()
      disconnect()
      media.close()
      clearTimeout(noticeTimer)
    },
  }
}
