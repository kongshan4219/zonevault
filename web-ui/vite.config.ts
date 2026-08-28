import react from '@vitejs/plugin-react'
import { defineConfig } from 'vite'

// Output goes straight into internal/webui/dist: Go's go:embed cannot reach
// outside its own package directory with "..", so the build's outDir is
// where the embedded package lives rather than the conventional web-ui/dist.
export default defineConfig({
  plugins: [react()],
  build: {
    outDir: '../internal/webui/dist',
    emptyOutDir: true,
  },
})
