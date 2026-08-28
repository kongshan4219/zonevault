import react from '@vitejs/plugin-react'
import { defineConfig } from 'vite'

// 构建产物直接输出到 internal/webui/dist:Go 的 go:embed 没法用 ".." 跳出
// 自己的包目录,所以把 outDir 指向那个内嵌包所在的位置,而不是常规的
// web-ui/dist。
export default defineConfig({
  plugins: [react()],
  build: {
    outDir: '../internal/webui/dist',
    emptyOutDir: true,
  },
})
