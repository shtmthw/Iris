import { defineConfig } from 'vite'
import react from '@vitejs/plugin-react'

// The build goes into the Go package that embeds it (iris/internal/web/ui).
// Nothing may be inlined: the page's CSP allows scripts, styles and fonts
// only as files from the server itself.
const iris = process.env.IRIS_DEV_URL ?? 'http://127.0.0.1:8787'

export default defineConfig({
  plugins: [react()],
  build: {
    outDir: '../internal/web/ui/dist',
    emptyOutDir: true,
    assetsDir: 'assets',
    assetsInlineLimit: 0,
    modulePreload: { polyfill: false },
    cssCodeSplit: false,
    sourcemap: false,
    target: 'es2022',
    rollupOptions: {
      output: {
        entryFileNames: 'assets/[name]-[hash].js',
        chunkFileNames: 'assets/[name]-[hash].js',
        assetFileNames: 'assets/[name]-[hash][extname]',
      },
    },
  },
  server: {
    // Iris refuses a POST whose Origin isn't its own, so the dev server
    // sends Iris's origin on the requests it passes on.
    proxy: Object.fromEntries(
      ['/api', '/files', '/keys'].map((p) => [
        p,
        {
          target: iris,
          configure: (proxy) => proxy.on('proxyReq', (req) => req.setHeader('origin', iris)),
        },
      ]),
    ),
  },
})
