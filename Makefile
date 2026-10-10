BIN := build/zonevaultd
# /tmp 在这台机器上是 tmpfs(内存盘),之前把 GOCACHE/测试临时文件放在这里是
# 曾经"全量 go test 触发主机 OOM"的真正原因;/srv/cache 是独立的真实磁盘
# (sdb1,59.6G),缓存和测试临时文件都改落这里,不再占用内存。
GOCACHE := /srv/cache/zonevault-go-build-cache
GOTMPDIR := /srv/cache/zonevault-go-tmp
TMPDIR := $(GOTMPDIR)
export GOCACHE GOTMPDIR TMPDIR

.PHONY: dev build build-ui test test-clean

# go:embed 编译时读的是磁盘上的 internal/webui/dist,web-ui/src 改动后不重新
# npm build,dev/build 用的还是上一次的前端产物,所以两者都先依赖这一步。
build-ui:
	npm --prefix web-ui run build

# 本地开发使用当前目录 config.json 中的 SQLite 和上传缓存（AGENTS.md §6）。
dev: build-ui
	go run ./cmd/zonevaultd

# 对应 AGENTS.md §7 "CLI、启动或配置" 门禁:先重建前端产物再编译二进制,
# 产物固定放到项目内的 build/(已加入 .gitignore),不覆盖已安装的二进制。
build: build-ui
	go build -buildvcs=false -o $(BIN) ./cmd/zonevaultd

# 使用 /srv/cache 下独立 SQLite 文件及合成设备，绝不读取运行配置。
# 保持包间串行，控制完整存储测试的磁盘和内存用量。
test:
	go test -p 1 ./... -timeout 3600s

# 只清理本项目 fixture 根目录下未被使用的残留文件，不读取运行配置。
# 仍须在没有测试运行时执行。
test-clean:
	go run scripts/zvtestclean.go
