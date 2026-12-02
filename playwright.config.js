import {defineConfig} from '@playwright/test'

const frontend = 'http://127.0.0.1:18096'
const backend = 'http://127.0.0.1:18094'

export default defineConfig({
  testDir: './tests',
  workers: 1,
  timeout: 45000,
  use: {
    baseURL: frontend,
    trace: 'retain-on-failure',
    channel: process.env.PW_CHANNEL,
    launchOptions: {
      args: ['--use-fake-ui-for-media-stream', '--use-fake-device-for-media-stream', '--autoplay-policy=no-user-gesture-required'],
    },
  },
  webServer: [
    {
      command: 'go run ./cmd/lanchat',
      url: backend + '/healthz',
      timeout: 120000,
      env: {DEV_HTTP:'1', LISTEN_ADDR:'127.0.0.1:18094', VOICE_UDP_ADDR:'127.0.0.1:18097', VOICE_TCP_ADDR:'127.0.0.1:18095'},
    },
    {
      command: 'npm --prefix frontend run test:serve',
      url: frontend,
      timeout: 60000,
      env: {BACKEND_URL:backend, TLS_CERT:'', TLS_KEY:''},
    },
  ],
})
