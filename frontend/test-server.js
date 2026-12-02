import {mkdtemp, rm} from 'node:fs/promises'
import {tmpdir} from 'node:os'
import {join} from 'node:path'
import {build, preview} from 'vite'

// Each run serves a stable snapshot, including while another developer rebuilds dist/.
const outDir = await mkdtemp(join(tmpdir(), 'comm-tcp-playwright-'))
let server
async function close() {
  if (server) await server.close()
  await rm(outDir, {recursive:true, force:true})
}

try {
  await build({build:{outDir, emptyOutDir:true}})
  server = await preview({build:{outDir}, preview:{host:'127.0.0.1',port:18096,https:false,strictPort:true}})
  for (const signal of ['SIGINT', 'SIGTERM']) {
    process.once(signal, () => close().finally(() => process.exit(0)))
  }
} catch (error) {
  await close()
  throw error
}
