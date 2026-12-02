<script setup>
import { onBeforeUnmount, ref, shallowRef } from 'vue'

const props = defineProps({ state: Object, upload: Function })
const emit = defineEmits(['notice'])
const library = ref(null),
  camera = ref(null),
  dialog = ref(null),
  viewer = ref(null)
const preview = ref(''),
  fullPhoto = ref(''),
  status = ref(''),
  sending = ref(false)
const pending = shallowRef(null)
let selection,
  generation = 0

function clear() {
  generation++
  pending.value = null
  selection = null
  sending.value = false
  dialog.value?.close()
  viewer.value?.close()
  fullPhoto.value = ''
  if (preview.value) URL.revokeObjectURL(preview.value)
  preview.value = ''
}
function view(url) {
  fullPhoto.value = url
  viewer.value.showModal()
}
function pick(input) {
  if (!props.state.user) return
  selection = { epoch: props.state.epoch, channel: props.state.channel }
  input.value = ''
  input.click()
}
async function prepare(event) {
  const file = event.target.files?.[0],
    context = selection
  if (!file || !context || context.epoch !== props.state.epoch) return
  const token = ++generation
  const source = URL.createObjectURL(file)
  try {
    if (file.size > 25 * 1024 * 1024) throw new Error('原照片最大 25 MiB，请先缩小照片')
    const image = new Image()
    image.src = source
    await image.decode()
    if (token !== generation) return
    if (image.naturalWidth * image.naturalHeight > 80e6)
      throw new Error('照片像素过大，请选择普通拍照模式')
    const scale = Math.min(1, 1920 / Math.max(image.naturalWidth, image.naturalHeight))
    const canvas = document.createElement('canvas')
    canvas.width = Math.max(1, Math.round(image.naturalWidth * scale))
    canvas.height = Math.max(1, Math.round(image.naturalHeight * scale))
    const ctx = canvas.getContext('2d')
    ctx.fillStyle = '#fff'
    ctx.fillRect(0, 0, canvas.width, canvas.height)
    ctx.drawImage(image, 0, 0, canvas.width, canvas.height)
    const blob = await new Promise((resolve) => canvas.toBlob(resolve, 'image/jpeg', 0.85))
    canvas.width = canvas.height = 1
    if (token !== generation) return
    if (!blob || blob.size > 10 * 1024 * 1024) throw new Error('照片压缩失败，请选择较小的照片')
    if (preview.value) URL.revokeObjectURL(preview.value)
    preview.value = URL.createObjectURL(blob)
    pending.value = { blob, clientID: crypto.randomUUID(), ...context }
    status.value = Math.ceil(blob.size / 1024) + ' KB · 发送到当前频道'
    dialog.value.showModal()
  } catch (error) {
    if (token === generation)
      emit(
        'notice',
        error.message.includes('照片')
          ? error.message
          : '无法读取照片，请选择 JPEG、PNG 或浏览器支持的图片',
      )
  } finally {
    URL.revokeObjectURL(source)
  }
}
async function send() {
  if (!pending.value || sending.value) return
  const token = generation
  sending.value = true
  status.value = '正在发送…'
  try {
    await props.upload(pending.value)
    if (token === generation) clear()
  } catch (error) {
    if (token === generation) status.value = error.message + '，可重试'
  } finally {
    if (token === generation) sending.value = false
  }
}
defineExpose({ clear, view })
onBeforeUnmount(clear)
</script>

<template>
  <div class="photo-tools">
    <button id="choose-photo" type="button" class="text-button" @click="pick(library)">▧ 照片</button>
    <button id="take-photo" type="button" class="text-button" @click="pick(camera)">◉ 拍照</button>
    <input id="photo-file" ref="library" type="file" accept="image/*" hidden @change="prepare" />
    <input
      id="photo-camera"
      ref="camera"
      type="file"
      accept="image/*"
      capture="environment"
      hidden
      @change="prepare"
    />
  </div>
  <Teleport to="body">
    <dialog
      ref="dialog"
      class="photo-dialog"
      aria-label="照片预览"
      @cancel.prevent="!sending && clear()"
    >
      <h2>发送照片</h2>
      <img id="photo-preview" :src="preview || undefined" alt="待发送照片" />
      <p id="photo-info" role="status">{{ status }}</p>
      <div class="photo-actions">
        <button id="cancel-photo" type="button" class="secondary" :disabled="sending" @click="clear">
          取消
        </button>
        <button id="send-photo" type="button" class="primary" :disabled="sending" @click="send">
          发送照片
        </button>
      </div>
    </dialog>
    <dialog ref="viewer" class="photo-viewer" aria-label="查看照片" @close="fullPhoto = ''">
      <button type="button" class="secondary" aria-label="关闭照片" @click="viewer.close()">
        关闭 ×
      </button>
      <img alt="聊天照片大图" :src="fullPhoto || undefined" />
    </dialog>
  </Teleport>
</template>
