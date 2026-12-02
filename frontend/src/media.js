const $ = (id) => document.getElementById(id)
export function setupMedia({
  state,
  api,
  channelURL,
  jsonOptions,
  notice,
  addMessage,
  bottom,
  id,
  notifications,
}) {
  function microphoneError(error) {
    if (!window.isSecureContext) return '麦克风需要 HTTPS；请使用加密地址，并安装、信任局域网证书。'
    if (error.name === 'NotAllowedError' || error.name === 'SecurityError')
      return '麦克风权限未开启，请在浏览器设置中允许本站使用麦克风后重试。'
    if (error.name === 'NotFoundError') return '没有找到麦克风，请先连接麦克风。'
    if (error.name === 'NotReadableError') return '麦克风可能正被其他应用占用，请关闭占用后重试。'
    return error.message || '无法使用麦克风，请检查设备和浏览器权限。'
  }
  async function getMicrophone() {
    if (!navigator.mediaDevices?.getUserMedia)
      throw new Error('麦克风不可用：请使用 HTTPS 并信任证书，或更新浏览器。')
    return navigator.mediaDevices.getUserMedia({
      audio: { echoCancellation: true, noiseSuppression: true, autoGainControl: true },
      video: false,
    })
  }
  function releaseStream(stream) {
    stream?.getTracks().forEach((track) => track.stop())
  }
  function clock(seconds) {
    return `${String(Math.floor(seconds / 60)).padStart(2, '0')}:${String(Math.floor(seconds % 60)).padStart(2, '0')}`
  }
  function discardRecording() {
    state.recordCancelled = true
    clearInterval(state.recordTimer)
    if (state.recorder?.state === 'recording') state.recorder.stop()
    releaseStream(state.recordStream)
    state.recordStream = null
    state.recordBlob = null
    state.recordID = null
    if (state.recordURL) URL.revokeObjectURL(state.recordURL)
    state.recordURL = null
    $('record-preview').pause()
    $('record-preview').removeAttribute('src')
    $('record-panel').hidden = true
    $('record-button').disabled = false
    $('send-record').disabled = false
    $('discard-record').disabled = false
  }
  $('discard-record').onclick = discardRecording
  $('record-button').onclick = async () => {
    if (state.pc || state.joining) {
      notice('请先退出群语音，再录制语音消息')
      return
    }
    if (state.recordingBusy) return
    if (state.recordBlob) {
      notice('请先发送或取消当前录音')
      return
    }
    const epoch = state.epoch
    state.recordingBusy = true
    $('record-button').disabled = true
    try {
      if (typeof MediaRecorder === 'undefined') throw new Error('此浏览器不支持网页录音，请更新浏览器')
      const stream = await getMicrophone()
      if (epoch !== state.epoch) {
        releaseStream(stream)
        return
      }
      state.recordStream = stream
      const mime = ['audio/webm;codecs=opus', 'audio/ogg;codecs=opus', 'audio/mp4'].find((t) =>
        MediaRecorder.isTypeSupported(t),
      )
      if (!mime) throw new Error('浏览器没有支持的录音格式，请使用新版 Chrome、Safari 或 Firefox')
      const recorder = new MediaRecorder(stream, { mimeType: mime, audioBitsPerSecond: 64000 })
      state.recorder = recorder
      state.recordCancelled = false
      const chunks = []
      state.recordStarted = performance.now()
      let duration = 0
      recorder.ondataavailable = (event) => {
        if (event.data.size) chunks.push(event.data)
      }
      recorder.onerror = () => {
        if (epoch === state.epoch) {
          discardRecording()
          notice('录音中断，请重试')
        }
      }
      recorder.onstop = () => {
        releaseStream(stream)
        if (epoch !== state.epoch) return
        clearInterval(state.recordTimer)
        state.recordStream = null
        if (state.recordCancelled) return
        duration = Math.min(120, (performance.now() - state.recordStarted) / 1000)
        state.recordBlob = new Blob(chunks, { type: recorder.mimeType })
        state.recordBlob.duration = duration
        state.recordID = id()
        if (!state.recordBlob.size || state.recordBlob.size > 10 * 1024 * 1024) {
          discardRecording()
          notice('录音为空或超过 10 MiB，请重新录制')
          return
        }
        state.recordURL = URL.createObjectURL(state.recordBlob)
        $('record-preview').src = state.recordURL
        $('record-preview').hidden = false
        $('record-label').textContent = '录音完成 · 可以试听'
        $('record-time').textContent = clock(duration)
        $('stop-record').hidden = true
        $('send-record').hidden = false
        $('send-record').disabled = false
      }
      $('record-panel').hidden = false
      $('record-preview').hidden = true
      $('stop-record').hidden = false
      $('send-record').hidden = true
      $('record-label').textContent = '● 正在录音'
      $('record-time').textContent = '00:00'
      recorder.start(250)
      state.recordTimer = setInterval(() => {
        const seconds = (performance.now() - state.recordStarted) / 1000
        $('record-time').textContent = clock(seconds)
        if (seconds >= 119.5 && recorder.state === 'recording') recorder.stop()
      }, 200)
    } catch (e) {
      if (epoch !== state.epoch) return
      releaseStream(state.recordStream)
      state.recordStream = null
      $('record-button').disabled = false
      notice(microphoneError(e))
    } finally {
      if (epoch === state.epoch) state.recordingBusy = false
    }
  }
  $('stop-record').onclick = () => {
    if (state.recorder?.state === 'recording') state.recorder.stop()
  }
  $('send-record').onclick = async () => {
    const blob = state.recordBlob
    if (!blob) return
    const epoch = state.epoch
    $('send-record').disabled = true
    $('discard-record').disabled = true
    const data = new FormData()
    const ext = blob.type.includes('mp4') ? 'm4a' : blob.type.includes('ogg') ? 'ogg' : 'webm'
    data.append('audio', blob, `recording.${ext}`)
    data.append('duration', String(blob.duration))
    data.append('client_id', state.recordID)
    try {
      const m = await api(channelURL('/api/audio'), { method: 'POST', body: data })
      if (epoch !== state.epoch) return
      addMessage(m)
      discardRecording()
      bottom()
    } catch (e) {
      if (epoch === state.epoch) notice(`录音发送失败，可以重试：${e.message}`)
    } finally {
      if (epoch === state.epoch) {
        $('send-record').disabled = false
        $('discard-record').disabled = false
      }
    }
  }

  // Video publication is opt-in. The negotiated send slot stays alive while the
  // camera is released, so receivers and camera toggles need no renegotiation.
  let cameraStream = null,
    videoSender = null,
    cameraBusy = false,
    cameraGeneration = 0,
    cameraFacing = 'user'
  const remoteVideos = new Map()
  function cameraUI() {
    $('camera-toggle').textContent = cameraStream ? '关闭摄像头' : '开启摄像头'
    $('camera-toggle').setAttribute('aria-pressed', String(!!cameraStream))
    $('camera-toggle').disabled = cameraBusy
    $('camera-switch').disabled = cameraBusy || !cameraStream
  }
  function stopCamera() {
    cameraGeneration++
    releaseStream(cameraStream)
    cameraStream = null
    cameraBusy = false
    cameraFacing = 'user'
    cameraUI()
  }
  function renderVideoTiles() {
    const grid = $('video-grid')
    if (!grid) return
    grid.hidden = !state.pc
    const members = state.pc ? state.voiceMembers : []
    const ids = new Set(members.map((m) => m.id))
    for (const tile of [...grid.children]) if (!ids.has(tile.dataset.user)) tile.remove()
    for (const member of members) {
      let tile = [...grid.children].find((t) => t.dataset.user === member.id)
      if (!tile) {
        tile = document.createElement('div')
        tile.className = 'video-tile'
        tile.dataset.user = member.id
        const video = document.createElement('video')
        video.autoplay = true
        video.playsInline = true
        video.muted = true
        const name = document.createElement('span')
        name.className = 'video-name'
        const placeholder = document.createElement('span')
        placeholder.className = 'video-placeholder'
        placeholder.textContent = '摄像头未开启'
        tile.append(video, placeholder, name)
        grid.append(tile)
        // A stable receiver track remains live when its publisher releases a camera.
        // Only display newly presented frames, never a departed member's frozen frame.
        let presented = 0
        const onFrame = () => {
          if (!tile.isConnected) return
          if (++presented > 1) {
            tile.lastVideoFrame = performance.now()
            tile.classList.add('has-video')
          }
          video.requestVideoFrameCallback?.(onFrame)
        }
        if (video.requestVideoFrameCallback) video.requestVideoFrameCallback(onFrame)
        else
          video.ontimeupdate = () => {
            if (video.readyState >= 2) {
              tile.lastVideoFrame = performance.now()
              tile.classList.add('has-video')
            }
          }
      }
      const own = member.id === state.user?.id,
        stream = own ? cameraStream : remoteVideos.get(member.slot)
      const video = tile.querySelector('video')
      if (video.srcObject !== (stream || null)) {
        video.srcObject = stream || null
        if (stream) video.play().catch(() => {})
      }
      tile.querySelector('.video-name').textContent = member.nickname + (own ? ' · 你' : '')
      tile.classList.toggle('local-video', own && cameraFacing === 'user')
      tile.classList.toggle(
        'has-video',
        !!stream && (own || performance.now() - (tile.lastVideoFrame || -Infinity) < 1800),
      )
    }
  }
  const cameraTimer = setInterval(() => {
    if (state.pc)
      for (const tile of $('video-grid').children) {
        if (
          tile.dataset.user !== state.user?.id &&
          performance.now() - (tile.lastVideoFrame || -Infinity) > 1800
        )
          tile.classList.remove('has-video')
      }
  }, 500)
  async function setCamera(switching = false) {
    if (!state.pc || !videoSender || cameraBusy) return
    if (cameraStream && !switching) {
      const epoch = state.voiceEpoch,
        sender = videoSender
      cameraBusy = true
      cameraUI()
      try {
        await sender.replaceTrack(null)
        if (epoch !== state.voiceEpoch) return
        stopCamera()
        renderVideoTiles()
      } catch {
        if (epoch !== state.voiceEpoch) return
        cameraBusy = false
        cameraUI()
        notice('摄像头关闭失败，请重试')
      }
      return
    }
    const epoch = state.voiceEpoch,
      generation = ++cameraGeneration,
      sender = videoSender
    const facing = switching ? (cameraFacing === 'user' ? 'environment' : 'user') : cameraFacing
    cameraBusy = true
    cameraUI()
    let stream
    try {
      // Mobile devices often require releasing the active camera before switching.
      if (switching) {
        await sender.replaceTrack(null)
        if (epoch !== state.voiceEpoch || generation !== cameraGeneration) return
        releaseStream(cameraStream)
        cameraStream = null
        renderVideoTiles()
      }
      stream = await navigator.mediaDevices.getUserMedia({
        audio: false,
        video: {
          facingMode: switching ? { exact: facing } : { ideal: facing },
          width: { ideal: 640, max: 1280 },
          height: { ideal: 480, max: 720 },
          frameRate: { ideal: 20, max: 24 },
        },
      })
      if (epoch !== state.voiceEpoch || generation !== cameraGeneration) {
        releaseStream(stream)
        return
      }
      const track = stream.getVideoTracks()[0]
      await sender.replaceTrack(track)
      if (epoch !== state.voiceEpoch || generation !== cameraGeneration) {
        releaseStream(stream)
        return
      }
      cameraStream = stream
      cameraFacing = facing
      track.onended = () => {
        if (cameraStream === stream) {
          stopCamera()
          renderVideoTiles()
          notice('摄像头已断开，语音通话继续')
        }
      }
      const parameters = sender.getParameters()
      if (parameters.encodings?.length) {
        parameters.encodings[0].maxBitrate = 700000
        await sender.setParameters(parameters).catch(() => {})
      }
    } catch (e) {
      releaseStream(stream)
      if (epoch === state.voiceEpoch && generation === cameraGeneration)
        notice(
          switching
            ? '摄像头切换失败，可重新开启；语音通话继续'
            : '无法开启摄像头，请检查权限或设备；语音通话继续',
        )
    } finally {
      if (epoch === state.voiceEpoch && generation === cameraGeneration) {
        cameraBusy = false
        cameraUI()
        renderVideoTiles()
      }
    }
  }
  $('camera-toggle').onclick = () => setCamera()
  $('camera-switch').onclick = () => setCamera(true)
  function voiceUI(joined) {
    $('camera-controls').hidden = !joined
    renderVideoTiles()
    $('join-voice').hidden = joined
    $('voice-controls').hidden = !joined
    $('join-voice').disabled = false
    $('join-voice').textContent = '加入群语音'
    if (!joined) {
      $('voice-status').textContent = '随时加入，一起聊聊'
      $('enable-audio').hidden = true
    }
  }
  function leaveVoice(notifyServer = true) {
    state.voiceEpoch++
    stopCamera()
    videoSender = null
    remoteVideos.clear()
    state.joining = false
    const callID = state.voiceCallID,
      channel = state.voiceChannel
    state.voiceCallID = null
    state.voiceChannel = null
    const pc = state.pc
    state.pc = null
    if (pc) {
      pc.onconnectionstatechange = null
      pc.close()
    }
    releaseStream(state.mic)
    state.mic = null
    $('remote-audio').replaceChildren()
    voiceUI(false)
    if (notifyServer && state.user && callID)
      api(channelURL(`/api/voice?call_id=${encodeURIComponent(callID)}`, channel), {
        method: 'DELETE',
      }).catch((e) => notice(e.message))
  }
  $('leave-voice').onclick = () => leaveVoice()
  $('mute-voice').onclick = () => {
    const track = state.mic?.getAudioTracks()[0]
    if (!track) return
    track.enabled = !track.enabled
    $('mute-voice').textContent = track.enabled ? '静音' : '取消静音'
    $('mute-voice').setAttribute('aria-label', track.enabled ? '静音麦克风' : '开启麦克风')
  }
  $('enable-audio').onclick = async () => {
    try {
      await Promise.all([...$('remote-audio').children].map((el) => el.play()))
      $('enable-audio').hidden = true
    } catch {
      notice('请确认设备音量和浏览器播放权限')
    }
  }
  async function gather(pc) {
    if (pc.iceGatheringState === 'complete') return
    return new Promise((resolve, reject) => {
      const cleanup = () => {
        clearTimeout(timer)
        pc.removeEventListener('icegatheringstatechange', check)
      }
      const check = () => {
        if (pc.iceGatheringState === 'complete') {
          cleanup()
          resolve()
        }
      }
      const timer = setTimeout(() => {
        cleanup()
        reject(new Error('语音网络地址收集超时，请重试'))
      }, 8000)
      pc.addEventListener('icegatheringstatechange', check)
      check()
    })
  }
  function reportVoiceSupport(stage) {
    const typeOf = (value) =>
      ['undefined', 'function', 'object'].includes(typeof value) ? typeof value : 'object'
    // Only browser capabilities are reported; no nickname, message, or credential.
    const report = {
      stage,
      build: 'voice-diagnostic-2',
      secure: window.isSecureContext,
      rtc_global: typeof RTCPeerConnection,
      rtc_window: typeOf(window.RTCPeerConnection),
      rtc_webkit: typeOf(window.webkitRTCPeerConnection),
      rtc_moz: typeOf(window.mozRTCPeerConnection),
      transceiver: typeof window.RTCPeerConnection?.prototype?.addTransceiver === 'function',
      microphone: typeof navigator.mediaDevices?.getUserMedia === 'function',
      audio_state: notifications.audioState,
    }
    return fetch('/api/voice-support', { ...jsonOptions('POST', report), credentials: 'same-origin' })
      .then((response) => response.ok)
      .catch(() => false)
  }
  function runVoiceDiagnostic() {
    const epoch = state.epoch
    $('voice-diagnostic').hidden = false
    $('voice-diagnostic').textContent = '检测版本 D2 · 正在发送记录'
    $('voice-status').textContent = voiceSupportError() || '当前浏览器提供群语音接口，可以尝试加入。'
    reportVoiceSupport('before-join').then((ok) => {
      if (epoch === state.epoch)
        $('voice-diagnostic').textContent = ok
          ? '检测版本 D2 · 记录已送达'
          : '检测版本 D2 · 记录发送失败，请检查连接'
    })
  }
  function voiceSupportError() {
    if (!window.isSecureContext)
      return '请先使用 HTTPS 并信任本机证书，再加入群语音；仅跳过证书警告可能无法使用麦克风。'
    if (typeof window.RTCPeerConnection !== 'function')
      return '当前浏览器未提供群语音功能（WebRTC）。请复制地址到系统浏览器打开：iPhone 使用 Safari，安卓使用新版 Chrome；不要使用应用内置浏览器。'
    if (typeof window.RTCPeerConnection.prototype?.addTransceiver !== 'function')
      return '当前浏览器的群语音功能不完整，请更新浏览器或改用新版 Safari / Chrome。'
    if (!navigator.mediaDevices?.getUserMedia)
      return '当前页面无法访问麦克风。请确认 HTTPS 证书已受信任，并在支持麦克风的系统浏览器中打开。'
    return ''
  }
  // Resolves true once this tab is in the channel's voice room.
  async function joinVoice() {
    if (state.pc || state.joining) return false
    reportVoiceSupport('before-join')
    const supportError = voiceSupportError()
    if (supportError) {
      $('voice-status').textContent = supportError
      notice(supportError)
      return
    }
    if (state.recorder?.state === 'recording' || state.recordingBusy) {
      notice('请先结束录音，再加入群语音')
      return
    }
    if (state.ws?.readyState !== WebSocket.OPEN) {
      notice('聊天连接尚未恢复，请稍后加入')
      return
    }
    const epoch = ++state.voiceEpoch
    const callID = id(),
      channel = state.channel
    state.voiceChannel = channel
    state.voiceCallID = callID
    state.joining = true
    $('join-voice').disabled = true
    $('join-voice').textContent = '正在连接…'
    let pc
    try {
      const mic = await getMicrophone()
      if (epoch !== state.voiceEpoch) {
        releaseStream(mic)
        return
      }
      state.mic = mic
      reportVoiceSupport('after-microphone')
      // Create playback elements inside the user gesture's media session, then
      // expose an explicit playback button if the browser still blocks autoplay.
      pc = new window.RTCPeerConnection({ iceServers: [] })
      state.pc = pc
      pc.addTransceiver(mic.getAudioTracks()[0], { direction: 'sendonly', streams: [mic] })
      for (let i = 0; i < 4; i++) pc.addTransceiver('audio', { direction: 'recvonly' })
      const videoTransceiver = pc.addTransceiver('video', { direction: 'sendonly' })
      videoSender = videoTransceiver.sender
      const videoTransceivers = [videoTransceiver]
      for (let i = 0; i < 4; i++)
        videoTransceivers.push(pc.addTransceiver('video', { direction: 'recvonly' }))
      const codecs = window.RTCRtpReceiver?.getCapabilities?.('video')?.codecs.filter(
        (c) => c.mimeType.toLowerCase() === 'video/vp8',
      )
      if (codecs?.length) for (const t of videoTransceivers) t.setCodecPreferences?.(codecs)
      pc.ontrack = (event) => {
        if (epoch !== state.voiceEpoch) return
        if (event.track.kind === 'video') {
          const slot = Number(event.streams[0]?.id.match(/^slot-(\d+)$/)?.[1])
          if (Number.isInteger(slot)) {
            remoteVideos.set(slot, new MediaStream([event.track]))
            renderVideoTiles()
          }
          return
        }
        const audio = document.createElement('audio')
        audio.autoplay = true
        audio.playsInline = true
        audio.srcObject = new MediaStream([event.track])
        $('remote-audio').append(audio)
        audio.play().catch(() => {
          if (epoch === state.voiceEpoch) $('enable-audio').hidden = false
        })
      }
      pc.onconnectionstatechange = () => {
        if (epoch !== state.voiceEpoch) return
        if (pc.connectionState === 'connected') {
          $('voice-status').textContent = '通话中'
        } else if (['failed', 'disconnected', 'closed'].includes(pc.connectionState)) {
          leaveVoice()
          notice('语音连接中断，请检查网络和语音端口后重新加入')
        }
      }
      await pc.setLocalDescription(await pc.createOffer())
      await gather(pc)
      if (epoch !== state.voiceEpoch) return
      const answer = await api(
        channelURL('/api/voice', channel),
        jsonOptions('POST', { call_id: callID, offer: pc.localDescription }),
      )
      if (epoch !== state.voiceEpoch) {
        api(channelURL(`/api/voice?call_id=${encodeURIComponent(callID)}`, channel), {
          method: 'DELETE',
        }).catch(() => {})
        return
      }
      await pc.setRemoteDescription(answer)
      if (epoch !== state.voiceEpoch) return
      state.joining = false
      voiceUI(true)
      $('mute-voice').textContent = '静音'
      $('mute-voice').setAttribute('aria-label', '静音麦克风')
      $('voice-status').textContent = pc.connectionState === 'connected' ? '通话中' : '正在建立语音连接…'
      setTimeout(() => {
        if (epoch === state.voiceEpoch && pc.connectionState !== 'connected') {
          leaveVoice()
          notice('语音未能连通，请检查 18087/UDP 或 18085/TCP 是否可达')
        }
      }, 15000)
      return true
    } catch (e) {
      if (epoch === state.voiceEpoch) {
        reportVoiceSupport('join-error')
        leaveVoice(true)
        notice(microphoneError(e))
      }
    }
    return false
  }
  $('join-voice').onclick = () => {
    joinVoice()
  }

  return {
    leaveVoice,
    joinVoice,
    discardRecording,
    renderVideoTiles,
    runVoiceDiagnostic,
    close() {
      clearInterval(cameraTimer)
    },
  }
}
