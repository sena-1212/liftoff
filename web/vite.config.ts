import react from '@vitejs/plugin-react';
import { defineConfig } from 'vitest/config';

export default defineConfig({
  plugins: [react()],
  // React와 astryx만으로 1MB쯤이다(gzip 330KB).
  build: { chunkSizeWarningLimit: 1200 },
  server: {
    // 로그인 쿠키와 GitHub App의 완료 주소가 localhost:5173이라, 다른 주소나 포트로 뜨면 로그인이 되지 않는다.
    host: 'localhost',
    port: 5173,
    strictPort: true,
    proxy: { '/api': 'http://127.0.0.1:8080' },
  },
  test: {
    environment: 'jsdom',
    include: ['src/**/*.test.{ts,tsx}'],
    setupFiles: ['src/test/setup.ts'],
    css: false,
  },
});
