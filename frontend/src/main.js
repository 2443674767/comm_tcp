import { createApp } from 'vue'
import './style.css'
import './files.css'
import './photos.css'

if (/^\/files\/[^/]+\/?$/.test(location.pathname)) {
  document.title = '文件分享 · 邻语'
  document.body.classList.add('file-share')
  import('./PrivateShare.vue').then(({ default: page }) => createApp(page).mount('#root'))
} else {
  import('./Chat.vue').then(({ default: page }) => createApp(page).mount('#root'))
}
