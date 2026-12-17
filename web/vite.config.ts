import { defineConfig } from 'vite'
import vue from '@vitejs/plugin-vue'

export default defineConfig({
  plugins: [vue()],
  server: {
    port: 5173,
    // The daemon requires its API token. For local development, export
    // REEVE_TOKEN=$(cat ~/.local/share/reeve/daemon.token) and the
    // proxy adds it to every API request.
    proxy: {
      '/api': {
        target: 'http://127.0.0.1:7420',
        headers: process.env.REEVE_TOKEN
          ? { Authorization: `Bearer ${process.env.REEVE_TOKEN}` }
          : undefined,
      },
      '/mcp': 'http://127.0.0.1:7420',
    },
  },
  build: {
    outDir: 'dist',
    emptyOutDir: true,
  },
})
