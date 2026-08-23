import { fileURLToPath, URL } from 'node:url'

import tailwindcss from '@tailwindcss/vite'
import react from '@vitejs/plugin-react'
import { defineConfig } from 'vite'

const vendor = (p: string) => fileURLToPath(new URL(`./vendor/chat-components/${p}`, import.meta.url))

export default defineConfig({
  plugins: [react(), tailwindcss()],

  resolve: {
    alias: {
      '@': fileURLToPath(new URL('./src', import.meta.url)),

      // The chat component library is a git submodule, not an npm package: its
      // packages reference each other with `workspace:*`, which npm cannot
      // resolve from a git URL. Aliasing straight at the TypeScript sources
      // skips the tsup build entirely — this is a Vite SPA, so the `"use client"`
      // banners that build exists to preserve are irrelevant here.
      //
      // The `/a2ui-registry` subpath must come first; Vite matches aliases in
      // order and the bare '@agent-chat/ui' prefix would otherwise swallow it.
      // mermaid is an optional peer of @agent-chat/ui and costs ~3MB of bundle.
      // The renderer already handles a failed import by falling back to a plain
      // code block, so a throwing stub is all it takes to opt out.
      // See src/lib/mermaid-stub.ts.
      mermaid: fileURLToPath(new URL('./src/lib/mermaid-stub.ts', import.meta.url)),

      '@agent-chat/ui/a2ui-registry': vendor('packages/ui/src/a2ui-registry/index.ts'),
      '@agent-chat/ui': vendor('packages/ui/src/index.ts'),
      '@agent-chat/a2ui': vendor('packages/a2ui/src/index.ts'),
      '@agent-chat/core': vendor('packages/core/src/index.ts'),
    },
  },

  server: {
    port: 5173,
    proxy: {
      '/api': {
        target: process.env.PANEL_ORIGIN ?? 'http://127.0.0.1:8088',
        changeOrigin: false,
        // The terminal is a WebSocket upgrade; without this the dev server
        // answers the handshake itself and the terminal never connects.
        ws: true,
      },
    },
  },

  build: {
    outDir: 'dist',
    emptyOutDir: true,
    // The Go binary embeds this directory, so keeping the chunk count low keeps
    // the binary tidy. 900KB covers shiki's grammars, which dominate the bundle.
    chunkSizeWarningLimit: 900,
    rollupOptions: {
      output: {
        manualChunks: {
          // Split the three heavyweight, rarely-changing dependency groups so a
          // panel update does not invalidate all of them at once.
          xterm: ['@xterm/xterm', '@xterm/addon-fit', '@xterm/addon-web-links'],
          // @codemirror/legacy-modes has no root export, only per-mode
          // subpaths — naming the package here fails to resolve.
          editor: [
            '@uiw/react-codemirror',
            '@codemirror/language',
            '@codemirror/legacy-modes/mode/nginx',
            '@codemirror/legacy-modes/mode/shell',
          ],
          markdown: ['react-markdown', 'remark-gfm', 'shiki'],
        },
      },
    },
  },
})
