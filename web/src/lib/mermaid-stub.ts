/**
 * Stub that stands in for the real `mermaid` package at build time.
 *
 * mermaid is an *optional* peer dependency of @agent-chat/ui: the renderer does
 * `import('mermaid').catch(() => null)` and falls back to a plain code block when
 * it is missing. Shipping it would add roughly 3MB to the bundle — mermaid core,
 * cytoscape, katex and one chunk per diagram type — for a feature a server
 * control panel does not need. Since the whole frontend is embedded into the Go
 * binary, that is 3MB on every deploy of the panel itself.
 *
 * The package stays in devDependencies so TypeScript still resolves its types;
 * only the runtime import is redirected here (see the alias in vite.config.ts).
 *
 * To turn mermaid back on: drop the alias and move mermaid to dependencies.
 */
throw new Error('mermaid is intentionally not bundled in the panel')
