import tailwindcss from '@tailwindcss/vite'
import react from '@vitejs/plugin-react'
import { defineConfig } from 'vitest/config'

// https://vite.dev/config/
export default defineConfig({
  plugins: [react(), tailwindcss()],
  server: {
    port: 5173,
    proxy: {
      // Core Admin defaults to :9090 (data-plane listen is :8080).
      '/admin': {
        target: process.env.VITE_ADMIN_PROXY ?? 'http://127.0.0.1:9090',
        changeOrigin: true,
      },
      '/healthz': {
        target: process.env.VITE_ADMIN_PROXY ?? 'http://127.0.0.1:9090',
        changeOrigin: true,
      },
      '/readyz': {
        target: process.env.VITE_ADMIN_PROXY ?? 'http://127.0.0.1:9090',
        changeOrigin: true,
      },
    },
  },
  build: {
    outDir: 'dist',
    emptyOutDir: true,
  },
  test: {
    environment: 'jsdom',
    globals: true,
    setupFiles: ['./src/test/setup.ts'],
    include: ['src/**/*.{test,spec}.{ts,tsx}'],
    // Bounded threads avoid fork-worker startup timeouts on constrained hosts
    // while keeping the jsdom test environment isolated per file.
    pool: 'threads',
    maxWorkers: 2,
  },
})
