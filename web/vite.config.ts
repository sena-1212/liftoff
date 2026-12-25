import react from '@vitejs/plugin-react';
import { defineConfig } from 'vitest/config';

export default defineConfig({
  plugins: [react()],
  // 첫 묶음은 React와 astryx가 대부분이라 1.13MB다(gzip 361KB).
  build: { chunkSizeWarningLimit: 1150 },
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
    // 컴퓨터가 바쁠 때 느린 것을 실패로 보지 않는다.
    testTimeout: 20_000,
  },
});
