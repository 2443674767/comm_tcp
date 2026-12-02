const $ = (id) => document.getElementById(id)
export function setupNotifications(signal) {
  let soundContext
  let soundEnabled = true
  try {
    soundEnabled = localStorage.getItem('lan-chat-sound') !== 'off'
  } catch {}
  function soundUI() {
    $('sound-toggle').textContent = `提示音：${soundEnabled ? '开' : '关'}`
    $('sound-toggle').setAttribute('aria-label', soundEnabled ? '关闭提示音' : '开启提示音')
    $('sound-toggle').setAttribute('aria-pressed', String(soundEnabled))
    $('sound-help').textContent = !soundEnabled
      ? '已静音'
      : soundContext?.state === 'running'
        ? speechUnavailable
          ? '中文播报不可用 · 提示音仍有效'
          : '当前频道消息与语音进出'
        : '点击页面后启用提示音'
  }
  function unlockSound() {
    if (!soundEnabled || soundContext?.state === 'running') return
    try {
      if (!soundContext) {
        soundContext = new (window.AudioContext || window.webkitAudioContext)()
        soundContext.onstatechange = soundUI
      }
      if (soundContext.state !== 'running')
        soundContext
          .resume()
          .then(soundUI)
          .catch(() => {})
      // A silent buffer unlocks playback on browsers that require a gesture.
      const source = soundContext.createBufferSource()
      source.buffer = soundContext.createBuffer(1, 1, soundContext.sampleRate)
      source.connect(soundContext.destination)
      source.start()
    } catch {}
    soundUI()
  }
  const notificationTones = new Set()
  let announcementGeneration = 0,
    announcementRunning = false,
    announcementQueue = [],
    cancelSpeech = null,
    speechUnavailable = false
  function playNotification(kind = 'message', count = 1) {
    if (!soundEnabled || soundContext?.state !== 'running') return Promise.resolve()
    return new Promise((resolve) => {
      let remaining = count
      for (let i = 0; i < count; i++) {
        const oscillator = soundContext.createOscillator(),
          gain = soundContext.createGain(),
          start = soundContext.currentTime + i * 0.28
        oscillator.type = 'sine'
        oscillator.frequency.setValueAtTime(kind === 'join' ? 880 : kind === 'leave' ? 440 : 660, start)
        gain.gain.setValueAtTime(0, start)
        gain.gain.linearRampToValueAtTime(0.12, start + 0.015)
        gain.gain.exponentialRampToValueAtTime(0.001, start + 0.18)
        oscillator.connect(gain)
        gain.connect(soundContext.destination)
        notificationTones.add(oscillator)
        oscillator.onended = () => {
          notificationTones.delete(oscillator)
          oscillator.disconnect()
          gain.disconnect()
          if (--remaining === 0) resolve()
        }
        oscillator.start(start)
        oscillator.stop(start + 0.2)
      }
    })
  }
  function cancelAnnouncements() {
    announcementGeneration++
    announcementQueue = []
    announcementRunning = false
    cancelSpeech?.()
    for (const oscillator of notificationTones) {
      try {
        oscillator.stop()
      } catch {}
    }
  }
  function speakAnnouncement(text, generation) {
    const synthesis = window.speechSynthesis
    if (!synthesis || typeof window.SpeechSynthesisUtterance !== 'function') {
      speechUnavailable = true
      soundUI()
      return Promise.resolve()
    }
    return new Promise((resolve) => {
      let finished = false,
        started = false,
        utterance = null,
        timer
      const finish = (success, stop = false) => {
        if (finished) return
        finished = true
        clearTimeout(timer)
        synthesis.removeEventListener?.('voiceschanged', trySpeak)
        if (utterance) {
          utterance.onend = null
          utterance.onerror = null
          utterance.onstart = null
        }
        if (cancelSpeech === cancel) cancelSpeech = null
        if (stop) {
          try {
            synthesis.cancel()
          } catch {}
        }
        if (success !== null && generation === announcementGeneration) {
          speechUnavailable = !success
          soundUI()
        }
        resolve()
      }
      const cancel = () => finish(null, true)
      const trySpeak = () => {
        if (finished || started) return
        try {
          // Use a local Chinese voice: nicknames must not be sent to a cloud TTS service.
          const voices = synthesis.getVoices()
          const chinese = voices.filter(
            (voice) => voice.localService && /^(zh|cmn)([-_]|$)/i.test(voice.lang),
          )
          const voice = chinese.find((voice) => /CN|Hans/i.test(voice.lang)) || chinese[0]
          if (!voice) {
            if (voices.length) finish(false)
            return
          }
          started = true
          clearTimeout(timer)
          utterance = new window.SpeechSynthesisUtterance(text)
          utterance.voice = voice
          utterance.lang = voice.lang.replaceAll('_', '-')
          utterance.rate = 1
          utterance.pitch = 1
          utterance.volume = 0.9
          utterance.onend = () => finish(true)
          utterance.onerror = () => finish(false, true)
          // Bound both engine startup and playback so an unavailable engine cannot block the queue.
          utterance.onstart = () => {
            clearTimeout(timer)
            timer = setTimeout(() => finish(false, true), 20000)
          }
          timer = setTimeout(() => finish(false, true), 4000)
          synthesis.speak(utterance)
        } catch {
          finish(false, true)
        }
      }
      cancelSpeech = cancel
      synthesis.addEventListener?.('voiceschanged', trySpeak)
      timer = setTimeout(() => finish(false), 1500)
      trySpeak()
    })
  }
  async function drainAnnouncements() {
    if (announcementRunning) return
    announcementRunning = true
    const generation = announcementGeneration
    try {
      while (announcementQueue.length && soundEnabled && generation === announcementGeneration) {
        const { action, nickname } = announcementQueue.shift()
        await speakAnnouncement(`${nickname}${action === 'join' ? '加入' : '退出'}语音`, generation)
        if (generation !== announcementGeneration || !soundEnabled) break
        await playNotification(action, action === 'join' ? 2 : 1)
      }
    } finally {
      if (generation === announcementGeneration) announcementRunning = false
    }
  }
  function announceVoiceEvent(action, nickname) {
    if (!['join', 'leave'].includes(action) || !soundEnabled || soundContext?.state !== 'running') return
    announcementQueue.push({ action, nickname })
    void drainAnnouncements()
  }
  // An incoming voice invitation rings until it is answered, cancelled or expires.
  // The ring follows the sound toggle and waits for the first gesture like other tones.
  const ringTones = new Set()
  let ringTimer = null
  const pageTitle = document.title
  function ringOnce() {
    if (!soundEnabled || soundContext?.state !== 'running') return
    for (const [offset, frequency] of [
      [0, 784],
      [0.2, 988],
      [0.5, 784],
      [0.7, 988],
    ]) {
      const oscillator = soundContext.createOscillator(),
        gain = soundContext.createGain(),
        start = soundContext.currentTime + offset
      oscillator.type = 'triangle'
      oscillator.frequency.setValueAtTime(frequency, start)
      gain.gain.setValueAtTime(0, start)
      gain.gain.linearRampToValueAtTime(0.22, start + 0.02)
      gain.gain.exponentialRampToValueAtTime(0.001, start + 0.18)
      oscillator.connect(gain)
      gain.connect(soundContext.destination)
      ringTones.add(oscillator)
      oscillator.onended = () => {
        ringTones.delete(oscillator)
        oscillator.disconnect()
        gain.disconnect()
      }
      oscillator.start(start)
      oscillator.stop(start + 0.2)
    }
  }
  function silenceRing() {
    for (const oscillator of ringTones) {
      try {
        oscillator.stop()
      } catch {}
    }
  }
  function startRing() {
    if (ringTimer) return
    document.title = `📞 语音邀请 · ${pageTitle}`
    ringOnce()
    ringTimer = setInterval(ringOnce, 2000)
  }
  function stopRing() {
    clearInterval(ringTimer)
    ringTimer = null
    document.title = pageTitle
    silenceRing()
  }
  for (const type of ['pointerdown', 'pointerup', 'click', 'keydown'])
    document.addEventListener(type, unlockSound, { capture: true, signal })
  $('sound-toggle').onclick = () => {
    soundEnabled = !soundEnabled
    try {
      localStorage.setItem('lan-chat-sound', soundEnabled ? 'on' : 'off')
    } catch {}
    if (soundEnabled) unlockSound()
    else {
      cancelAnnouncements()
      silenceRing()
    }
    soundUI()
  }
  soundUI()
  return {
    get audioState() {
      return soundContext?.state || 'none'
    },
    cancelAnnouncements,
    announceVoiceEvent,
    playNotification,
    startRing,
    stopRing,
  }
}
