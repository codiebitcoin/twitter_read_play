import { defineConfig } from 'vite';
import react from '@vitejs/plugin-react';

export default defineConfig({
  plugins: [react()],
  base: '/',
  build: { outDir: 'dist' },
  server: {
    port: 5173,
    proxy: {
      // 轻量版 Go 服务（默认 7982 起，被占用会顺延；端口变了改这里）
      // changeOrigin 让 Host 变成 127.0.0.1:7982，后端 Host 白名单才放行。
      '/api': { target: 'http://127.0.0.1:7982', changeOrigin: true },
    },
  },
});
