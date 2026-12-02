import { colorFor } from './identity'
const $ = (id) => document.getElementById(id)
function avatar(name, userID) {
  const el = document.createElement('div')
  el.className = 'avatar'
  el.textContent = Array.from(name).slice(0, 1).join('')
  el.dataset.color = colorFor(userID)
  return el
}
export function setupInvites({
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
  signal,
}) {
  const { startRing, stopRing } = notifications
  // Pulling people into voice: tick anyone online, in any channel, then ring them.
  const channelName = (channel) => state.channels.find((c) => c.id === channel)?.name || '其他频道'
  function renderInvitePicker() {
    if ($('invite-overlay').hidden) return
    const inVoice = new Set(state.voiceMembers.map((member) => member.id))
    const others = state.online.filter((user) => user.id !== state.user?.id)
    const available = new Set(others.filter((user) => !inVoice.has(user.id)).map((user) => user.id))
    for (const id of [...state.inviteSelected]) if (!available.has(id)) state.inviteSelected.delete(id)
    $('invite-list').replaceChildren(
      ...others.map((user) => {
        const li = document.createElement('li'),
          label = document.createElement('label'),
          box = document.createElement('input'),
          name = document.createElement('span')
        box.type = 'checkbox'
        box.value = user.id
        box.checked = state.inviteSelected.has(user.id)
        box.disabled = !available.has(user.id) || state.inviting
        name.className = 'online-name'
        name.textContent = user.nickname
        label.append(box, avatar(user.nickname, user.id), name)
        const note = document.createElement('small')
        note.textContent = !available.has(user.id)
          ? '已在语音中'
          : user.channel_id === state.channel
            ? '本频道'
            : `在「${channelName(user.channel_id)}」`
        label.append(note)
        if (!available.has(user.id)) label.className = 'unavailable'
        li.append(label)
        return li
      }),
    )
    $('invite-empty').hidden = others.length > 0
    $('invite-all').hidden = available.size === 0
    $('invite-all').textContent =
      available.size && state.inviteSelected.size === available.size ? '取消全选' : '全选'
    $('invite-all').disabled = state.inviting
    const count = state.inviteSelected.size
    $('invite-send').disabled = state.inviting || count === 0
    if (!state.inviting) $('invite-send').textContent = count ? `拉进语音（${count}）` : '拉进语音'
  }
  function closeInvitePicker() {
    $('invite-overlay').hidden = true
    state.inviteSelected.clear()
  }
  $('invite-open').onclick = () => {
    if (state.ws?.readyState !== WebSocket.OPEN) {
      notice('聊天连接尚未恢复，请稍后再试')
      return
    }
    state.inviteSelected.clear()
    $('invite-error').textContent = ''
    $('invite-overlay').hidden = false
    renderInvitePicker()
  }
  $('invite-cancel').onclick = closeInvitePicker
  $('invite-overlay').onclick = (event) => {
    if (event.target === $('invite-overlay')) closeInvitePicker()
  }
  document.addEventListener(
    'keydown',
    (event) => {
      if (event.key === 'Escape' && !$('invite-overlay').hidden) closeInvitePicker()
    },
    { signal },
  )
  $('invite-list').onchange = (event) => {
    if (event.target.checked) state.inviteSelected.add(event.target.value)
    else state.inviteSelected.delete(event.target.value)
    renderInvitePicker()
  }
  $('invite-all').onclick = () => {
    const boxes = [...$('invite-list').querySelectorAll('input:not(:disabled)')]
    const all = boxes.every((box) => box.checked)
    for (const box of boxes) {
      if (all) state.inviteSelected.delete(box.value)
      else state.inviteSelected.add(box.value)
    }
    renderInvitePicker()
  }
  $('invite-send').onclick = async () => {
    const targets = [...state.inviteSelected]
    if (!targets.length || state.inviting) return
    const epoch = state.epoch,
      channel = state.channel
    state.inviting = true
    $('invite-error').textContent = ''
    $('invite-send').textContent = state.pc ? '正在邀请…' : '正在加入语音…'
    renderInvitePicker()
    try {
      // The inviter must be in the call first; this click is the gesture that unlocks the microphone.
      if (!state.pc) {
        if (state.joining) throw new Error('正在加入群语音，请稍后再邀请')
        if (!(await joinVoice())) {
          if (epoch === state.epoch)
            $('invite-error').textContent = '需要先加入群语音才能邀请，请按提示处理后重试'
          return
        }
      }
      if (epoch !== state.epoch) return
      $('invite-send').textContent = '正在邀请…'
      const result = await api(
        channelURL('/api/voice-invite', channel),
        jsonOptions('POST', { invite_id: id(), targets }),
      )
      if (epoch !== state.epoch) return
      closeInvitePicker()
      notice(
        result.invited.length
          ? `已邀请 ${result.invited.map((user) => user.nickname).join('、')}，等待对方应答…`
          : '所选伙伴已在语音中、正在响铃或已离线',
      )
    } catch (e) {
      if (epoch === state.epoch) $('invite-error').textContent = e.message
    } finally {
      state.inviting = false
      renderInvitePicker()
    }
  }

  // Being pulled into voice: a card with accept / decline that rings until settled.
  const inviteReplies = {
    accept: '接受了语音邀请',
    decline: '拒绝了语音邀请',
    timeout: '未接听语音邀请',
    offline: '已离线，邀请未送达',
    failed: '未能加入语音',
  }
  function dismissIncoming(inviteID) {
    const invite = state.incoming.get(inviteID)
    if (!invite) return null
    clearInterval(invite.timer)
    invite.card.remove()
    state.incoming.delete(inviteID)
    if (!state.incoming.size) stopRing()
    return invite
  }
  function clearIncoming() {
    for (const inviteID of [...state.incoming.keys()]) dismissIncoming(inviteID)
  }
  function replyInvite(inviteID, action, channel) {
    api(
      channelURL('/api/voice-invite/reply', channel),
      jsonOptions('POST', { invite_id: inviteID, action }),
    ).catch(() => {})
  }
  function receiveInvite(data) {
    if (!state.user || data.from.id === state.user.id || state.incoming.has(data.invite_id)) return
    const inviteID = data.invite_id,
      nickname = data.from.nickname,
      channel = data.channel_id || 'public',
      card = document.createElement('section')
    if (!state.channels.some((c) => c.id === channel))
      refreshChannels().then(() => {
        text.textContent = text.textContent.replace('其他频道', channelName(channel))
      })
    card.className = 'incoming-invite'
    card.setAttribute('role', 'alertdialog')
    card.setAttribute('aria-label', `${nickname} 邀请你加入群语音`)
    const head = document.createElement('div'),
      copy = document.createElement('div'),
      name = document.createElement('strong'),
      text = document.createElement('span')
    head.className = 'incoming-head'
    name.textContent = nickname
    text.textContent = `邀请你加入「${channelName(channel)}」群语音${channel === state.channel ? '' : '，接受后自动切换到该频道'}`
    copy.append(name, text)
    head.append(avatar(nickname, data.from.id), copy)
    const countdown = document.createElement('small')
    countdown.className = 'incoming-timer'
    const actions = document.createElement('div'),
      decline = document.createElement('button'),
      accept = document.createElement('button')
    actions.className = 'incoming-actions'
    decline.className = 'danger'
    decline.textContent = '拒绝'
    accept.className = 'primary'
    accept.textContent = '接受并加入'
    decline.onclick = () => {
      if (dismissIncoming(inviteID)) replyInvite(inviteID, 'decline', channel)
    }
    accept.onclick = () => acceptInvite(inviteID)
    actions.append(decline, accept)
    card.append(head, countdown, actions)
    const deadline = performance.now() + (data.expires_in || 30) * 1000
    const tick = () => {
      const left = Math.ceil((deadline - performance.now()) / 1000)
      // The server ends the invitation; this only covers a lost end event.
      if (left < -2) {
        if (dismissIncoming(inviteID)) notice(`未接听 ${nickname} 的语音邀请`)
        return
      }
      countdown.textContent = `${Math.max(0, left)} 秒内未应答将自动结束`
    }
    tick()
    state.incoming.set(inviteID, { card, nickname, channel, timer: setInterval(tick, 500) })
    $('incoming-invites').append(card)
    startRing()
  }
  function endInvite(data) {
    const invite = dismissIncoming(data.invite_id)
    if (!invite) return
    if (data.reason === 'cancelled') notice(`${invite.nickname} 已取消语音邀请`)
    else if (data.reason === 'timeout') notice(`未接听 ${invite.nickname} 的语音邀请`)
  }
  function waitConnected(epoch, timeout = 8000) {
    return new Promise((resolve) => {
      const started = performance.now()
      const check = () => {
        if (epoch !== state.epoch) return resolve(false)
        if (state.ws?.readyState === WebSocket.OPEN && state.connection === 'online')
          return resolve(true)
        if (performance.now() - started > timeout) return resolve(false)
        setTimeout(check, 100)
      }
      check()
    })
  }
  async function acceptInvite(inviteID) {
    const invite = state.incoming.get(inviteID)
    if (!invite) return
    if (state.recorder?.state === 'recording' || state.recordingBusy) {
      notice('请先结束或取消录音，再接受语音邀请')
      return
    }
    const channel = invite.channel
    dismissIncoming(inviteID)
    // The call lives in the inviter's channel: move there first, then join.
    if (channel !== state.channel) {
      if (!state.channels.some((c) => c.id === channel)) await refreshChannels()
      if (!state.user) return
      if (!state.channels.some((c) => c.id === channel)) {
        notice('邀请所在的频道已不存在')
        replyInvite(inviteID, 'failed', channel)
        return
      }
      switchChannel(channel)
      if (!(await waitConnected(state.epoch))) {
        if (state.channel === channel) {
          notice('已切换频道，但连接尚未就绪，请稍后手动加入群语音')
          replyInvite(inviteID, 'failed', channel)
        }
        return
      }
    }
    // Joining the room is the acceptance: the server tells the inviter once we are in.
    if (state.pc || state.joining) return
    if (!(await joinVoice())) replyInvite(inviteID, 'failed', channel)
  }

  return {
    inviteReplies,
    renderInvitePicker,
    closeInvitePicker,
    receiveInvite,
    endInvite,
    clearIncoming,
  }
}
