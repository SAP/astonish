import { defineConfig } from 'vite'
import react from '@vitejs/plugin-react'
import tailwindcss from '@tailwindcss/vite'
import { readFileSync } from 'fs'
import { resolve } from 'path'

// Astonish Desktop (Tauri) frontend. Separate from the embedded Studio build
// (vite.config.js → dist/<version>/): outputs web/dist-desktop, which Tauri
// bundles. It talks only to the local engine, so there is no /api proxy.
const pkg = JSON.parse(readFileSync(resolve(__dirname, 'package.json'), 'utf-8'))
const version = pkg.version || '0.0.0'

export default defineConfig({
  plugins: [react(), tailwindcss()],
  base: './',
  resolve: {
    alias: {
      '@': resolve(__dirname, './src'),
    },
  },
  define: {
    __UI_VERSION__: JSON.stringify(version),
  },
  server: {
    port: 1420,
    strictPort: true,
  },
  build: {
    outDir: 'dist-desktop',
    emptyOutDir: true,
    chunkSizeWarningLimit: 1500,
    rollupOptions: {
      input: resolve(__dirname, 'desktop.html'),
    },
  },
})
