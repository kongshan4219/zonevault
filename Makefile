BIN := /tmp/zonevault-dev-build

.PHONY: dev build

# 本地开发:直接 go run 启动,复用当前目录的 config.json,连的是真实 MySQL
# (见 AGENTS.md §6)。
dev:
	go run ./cmd/zonevaultd

# 对应 AGENTS.md §7 "CLI、启动或配置" 门禁:先重建前端产物再编译二进制,
# 产物固定放到 /tmp,不覆盖已安装的二进制。
build:
	npm --prefix web-ui run build
	go build -buildvcs=false -o $(BIN) ./cmd/zonevaultd
