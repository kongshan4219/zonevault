// webui 包把构建好的 React 应用(web-ui/dist)嵌入 zonevaultd 这个二进制,
// 对应 AGENTS.md §1:单一 Go 可执行文件承载整个产品。
//
// dist/ 像一份生成出来但纳入版本控制的产物一样被提交进仓库:go:embed 要求
// 编译时这个目录必须存在,而 AGENTS.md §7 里"Go 代码"这一档门禁(单纯的
// `go test ./...`,不需要跑 npm)必须对完全没碰过 web-ui 的改动照样有效。
// web-ui/src 一旦改动,就用 `npm --prefix web-ui run build` 重新构建并把
// 结果一起提交。
package webui

import (
	"embed"
	"io/fs"
	"net/http"
)

//go:embed all:dist
var distFS embed.FS

// Handler 提供构建好的单页应用。因为没有前端路由(见
// docs/slices/01-login.md §3 决策 8),一个普通的静态文件服务器就够了:
// 这个应用不会请求任何构建产物里没有的路径。
func Handler() (http.Handler, error) {
	sub, err := fs.Sub(distFS, "dist")
	if err != nil {
		return nil, err
	}
	return http.FileServer(http.FS(sub)), nil
}
