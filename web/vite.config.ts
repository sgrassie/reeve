import { defineConfig } from 'vite'
import vue from '@vitejs/plugin-vue'

export default defineConfig({
  plugins: [vue()],
  server: {
    port: 5173,
    proxy: {
      '/api': 'http://127.0.0.1:7420',
      '/mcp': 'http://127.0.0.1:7420',
    },
  },
  build: {
    outDir: 'dist',
    emptyOutDir: true,
  },
})
