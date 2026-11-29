import { rmSync } from 'node:fs'
import { resolve } from 'node:path'
import { defineConfig, type Plugin } from 'vite'
import react from '@vitejs/plugin-react'

// The UI for the Go app. `npm run build -w @beacon/frontend` writes dist/, which the beacon binary embeds.
export default defineConfig({
  root: resolve(import.meta.dirname, 'src'),
  base: './',
  plugins: [react(), cleanAssets()],
  resolve: {
    alias: {
      '@beacon/matcher': resolve(import.meta.dirname, 'src/lib/matcher.ts'),
      '@beacon/core': resolve(import.meta.dirname, 'src/lib/core.ts'),
      '@beacon/shared': resolve(import.meta.dirname, 'src/lib/shared.ts'),
    },
  },
  build: {
    outDir: resolve(import.meta.dirname, 'dist'),
    // dist/.gitkeep must survive (the Go embed needs the folder even before the first build).
    emptyOutDir: false,
    rollupOptions: { external: ['/wails/runtime.js'] },
  },
})

function cleanAssets(): Plugin {
  return {
    name: 'clean-assets',
    buildStart() {
      rmSync(resolve(import.meta.dirname, 'dist/assets'), { recursive: true, force: true })
    },
  }
}
