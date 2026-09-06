BIN := build/zonevaultd
# /tmp 在这台机器上是 tmpfs(内存盘),之前把 GOCACHE/测试临时文件放在这里是
# 曾经"全量 go test 触发主机 OOM"的真正原因;/srv/cache 是独立的真实磁盘
# (sdb1,59.6G),缓存和测试临时文件都改落这里,不再占用内存。
GOCACHE := /srv/cache/zonevault-go-build-cache
GOTMPDIR := /srv/cache/zonevault-go-tmp

.PHONY: dev build build-ui test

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

# 对应 AGENTS.md §7 的 go test 门禁,连的是 config.json 配置的真实 MySQL
# (zvtest_ 前缀隔离,见 AGENTS.md §6)。-p 1 强制一次只跑一个包的测试
# 二进制——多个包的测试二进制同时连这个真实 MySQL 跑并发 DDL 会互相拖慢,
# 严重时能把某条语句拖到测试超时(chore/uuid-primary-keys 分支验收时踩过的
# 坑,不是死锁,是资源争用),受影响的包也都没有用 t.Parallel(),包内本来
# 就是顺序执行,-p 1 只需要管住包间并发。httpapi 包实测要跑 30 分钟左右,
# 单包超时留够余量。
test:
	env GOCACHE=$(GOCACHE) GOTMPDIR=$(GOTMPDIR) go test -p 1 ./... -timeout 3600s
