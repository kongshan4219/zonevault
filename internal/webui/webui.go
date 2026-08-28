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
	"net/url"
	"path"
	"strings"
)

//go:embed all:dist
var distFS embed.FS

// Handler 提供构建好的单页应用。切片 04(docs/slices/04-admin-console.md §1
// 决策 3)引入了前端路由(react-router-dom),docs/slices/01-login.md §3
// 决策 8 那条"没有前端路由,普通静态文件服务器就够了"的前提不再成立:浏览器
// 直接访问或刷新 /admin/users 这类深链会请求这个路径本身,构建产物里没有
// 这个文件,所以要加一层 SPA fallback。
func Handler() (http.Handler, error) {
	sub, err := fs.Sub(distFS, "dist")
	if err != nil {
		return nil, err
	}
	return spaFallback(sub, http.FileServer(http.FS(sub))), nil
}

// spaFallback 在请求路径不对应任何构建产物文件时把请求改写成 "/" 再交给
// next,让前端路由决定渲染哪个页面。真实存在的文件(index.html、assets 下的
// JS/CSS)照常由 next 直接提供,不受影响。
func spaFallback(fsys fs.FS, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upath := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
		if upath == "" {
			upath = "."
		}
		if info, err := fs.Stat(fsys, upath); err == nil && !info.IsDir() {
			next.ServeHTTP(w, r)
			return
		}
		r2 := new(http.Request)
		*r2 = *r
		r2.URL = new(url.URL)
		*r2.URL = *r.URL
		r2.URL.Path = "/"
		next.ServeHTTP(w, r2)
	})
}
