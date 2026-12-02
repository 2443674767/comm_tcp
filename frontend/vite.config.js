import { readFileSync } from 'node:fs'
import { defineConfig } from 'vite'
import vue from '@vitejs/plugin-vue'

const target = process.env.BACKEND_URL || 'http://127.0.0.1:18084'

function proxy(https) {
  const headers = { 'X-Forwarded-Proto': https ? 'https' : 'http' }
  return {
    '/api/': {
      target,
      headers,
      configure(proxy) {
        proxy.on('proxyReq', (upstream, request) => {
          upstream.setHeader('X-Real-IP', request.socket.remoteAddress || '')
        })
      },
    },
    '/media/': { target, headers },
    '/healthz': { target, headers },
    '/ws': { target, headers, ws: true },
  }
}

export default defineConfig(({ isPreview }) => {
  const { TLS_CERT, TLS_KEY } = process.env
  if (isPreview && Boolean(TLS_CERT) !== Boolean(TLS_KEY)) {
    throw new Error('HTTPS 预览需要同时设置 TLS_CERT 和 TLS_KEY')
  }
  const https =
    isPreview && TLS_CERT ? { cert: readFileSync(TLS_CERT), key: readFileSync(TLS_KEY) } : undefined
  return {
    plugins: [vue()],
    server: { proxy: proxy(false), strictPort: true },
    preview: { https, proxy: proxy(!!https), strictPort: true },
  }
})
