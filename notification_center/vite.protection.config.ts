import { defineConfig } from 'vite'
import path from 'path'

// Builds the sign-up protection script that blog pages load from
// /notification-center/subscribe-protection.js. It runs after the notification center's own
// build, into the same dist/: emptyOutDir and publicDir are off so that it adds one file
// and erases nothing.
export default defineConfig({
  publicDir: false,
  build: {
    emptyOutDir: false,
    lib: {
      entry: path.resolve(__dirname, 'src/subscribe-protection/index.ts'),
      name: 'NotifuseSubscribeProtectionModule',
      formats: ['iife'],
      fileName: () => 'subscribe-protection.js'
    }
  }
})
