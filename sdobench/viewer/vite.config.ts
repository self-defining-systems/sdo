import { defineConfig } from 'vite';
import { svelte } from '@sveltejs/vite-plugin-svelte';
import { viteSingleFile } from 'vite-plugin-singlefile';

// Build: one self-contained index.html (scripts and styles inlined) that the
// Go binary embeds. The data is not part of it: the page reads the server's
// /api. Dev (make viewer-dev): Vite serves the page with hot reload and
// proxies /api to the Go server on 8088.
export default defineConfig({
  plugins: [svelte(), viteSingleFile()],
  server: { proxy: { '/api': { target: 'http://127.0.0.1:8088', changeOrigin: false } } },
  build: { outDir: '../internal/catalog/viewer', emptyOutDir: true, reportCompressedSize: true },
});
