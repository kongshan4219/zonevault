BIN := build/zonevaultd

.PHONY: dev build build-ui

# go:embed 编译时读的是磁盘上的 internal/webui/dist,web-ui/src 改动后不重新
# npm build,dev/build 用的还是上一次的前端产物,所以两者都先依赖这一步。
build-ui:
	npm --prefix web-ui run build

# 本地开发:重建前端后直接 go run 启动,复用当前目录的 config.json,连的是
# 真实 MySQL(见 AGENTS.md §6)。
dev: build-ui
	go run ./cmd/zonevaultd

# 对应 AGENTS.md §7 "CLI、启动或配置" 门禁:先重建前端产物再编译二进制,
# 产物固定放到项目内的 build/(已加入 .gitignore),不覆盖已安装的二进制。
build: build-ui
	go build -buildvcs=false -o $(BIN) ./cmd/zonevaultd
