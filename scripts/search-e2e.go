//go:build ignore

// search-e2e 启动独立 SQLite 和真实构建，验证搜索的浏览器到 Go 链路。
// 只创建测试元数据，不登记设备、上传内容或读取仓库运行配置。
package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/google/uuid"
	"zonevault/internal/auth"
	"zonevault/internal/config"
	"zonevault/internal/database"
	"zonevault/internal/files"
	"zonevault/internal/migrate"
	"zonevault/internal/testdb"
)

type node struct {
	ID       string  `json:"id"`
	Name     string  `json:"name"`
	Type     string  `json:"type"`
	ParentID *string `json:"parentId"`
	Path     string  `json:"path"`
}

type account struct {
	ID       string `json:"id"`
	Username string `json:"username"`
	Password string `json:"password"`
	Nodes    []node `json:"nodes"`
	Expected []node `json:"expected"`
	Trashed  node   `json:"trashed"`
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "search-e2e:", err)
		os.Exit(1)
	}
}

func run() error {
	serve := flag.Bool("serve", false, "保留独立验收环境直到 SIGTERM/Ctrl-C；不自动运行浏览器")
	flag.Parse()
	if flag.NArg() != 0 {
		return errors.New("不接受配置或数据库路径；仅使用本次新建的 fixture")
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	binary, err := filepath.Abs("build/zonevaultd")
	if err != nil {
		return err
	}
	content, err := os.ReadFile(binary)
	if err != nil {
		return fmt.Errorf("请先执行 make build: %w", err)
	}
	fingerprint := fmt.Sprintf("%x", sha256.Sum256(content))
	out := "build/global-search-e2e"
	if *serve {
		out = "build/global-search-acceptance"
	}
	if err := os.MkdirAll(out, 0o700); err != nil {
		return err
	}
	db, cleanup, err := testdb.Open()
	if err != nil {
		return err
	}
	defer cleanup()
	var seq int
	var name, dbPath string
	if err := db.QueryRowContext(ctx, "PRAGMA database_list").Scan(&seq, &name, &dbPath); err != nil {
		return err
	}
	source, err := migrate.EmbeddedSource()
	if err != nil {
		return err
	}
	runner := migrate.Runner{DB: db, Source: source}
	status, err := runner.Run(ctx)
	if err != nil {
		return err
	}
	accounts, err := seed(ctx, db)
	if err != nil {
		return err
	}
	for _, table := range []string{"devices", "upload_tasks", "zone_contents", "zone_content_segments"} {
		var count int
		if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+table).Scan(&count); err != nil {
			return err
		}
		if count != 0 {
			return fmt.Errorf("模拟搜索环境要求 %s 为空", table)
		}
	}
	// 播种完成后关闭连接，再让真实进程独占业务写入；fixture 清理锁一直保留。
	if err := db.Close(); err != nil {
		return err
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	addr := listener.Addr().String()
	if err := listener.Close(); err != nil {
		return err
	}
	origin := "http://" + addr
	dir := filepath.Dir(dbPath)
	cfg := config.Config{ListenAddr: addr, SQLite: config.SQLiteConfig{Path: dbPath}, UploadCache: config.UploadCacheConfig{Dir: filepath.Join(dir, "upload-cache"), MaxBytes: 64 << 20}}
	configPath := filepath.Join(dir, "test-config.json")
	if err := writeJSON(configPath, cfg); err != nil {
		return err
	}
	manifestPath := filepath.Join(dir, "manifest.json")
	if err := writeJSON(manifestPath, map[string]any{"origin": origin, "accounts": accounts, "binarySHA256": fingerprint}); err != nil {
		return err
	}
	log, err := os.OpenFile(filepath.Join(out, "zonevaultd.log"), os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer log.Close()
	server := exec.Command(binary, "-config", configPath)
	server.Stdout, server.Stderr = log, log
	if err := server.Start(); err != nil {
		return err
	}
	done := make(chan struct{})
	var serverErr error
	go func() { serverErr = server.Wait(); close(done) }()
	defer func() {
		select {
		case <-done:
		default:
			_ = server.Process.Signal(syscall.SIGTERM)
			<-done
		}
	}()
	client := http.Client{Timeout: time.Second}
	deadline := time.Now().Add(15 * time.Second)
	for {
		select {
		case <-done:
			return fmt.Errorf("zonevaultd 提前退出（见 %s/zonevaultd.log）: %w", out, serverErr)
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		response, err := client.Get(origin + "/api/v1/auth/session")
		if err == nil {
			response.Body.Close()
			if response.StatusCode == http.StatusUnauthorized {
				break
			}
		}
		if time.Now().After(deadline) {
			return errors.New("真实 Go 服务启动超时")
		}
		time.Sleep(50 * time.Millisecond)
	}
	info := map[string]any{"origin": origin, "fixture": dir, "manifest": manifestPath, "binarySHA256": fingerprint, "migrations": len(status.Applied), "runnerPID": os.Getpid(), "serverPID": server.Process.Pid, "status": "running", "scope": "真实 zonevaultd + 内嵌前端 + 独立 SQLite；仅合成文件元数据，设备/上传任务/内容账本为空"}
	if err := writeJSON(filepath.Join(out, "environment.json"), info); err != nil {
		return err
	}
	defer func() {
		info["status"] = "stopped"
		_ = writeJSON(filepath.Join(out, "environment.json"), info)
	}()
	fmt.Printf("真实 Go 验证入口：%s\n环境与凭据位置：%s/environment.json\n", origin, out)
	if *serve {
		select {
		case <-ctx.Done():
			return nil
		case <-done:
			return fmt.Errorf("zonevaultd 意外退出: %w", serverErr)
		}
	}
	browser := exec.CommandContext(ctx, "node", "web-ui/tests/global-search-e2e.mjs")
	browser.Env = append(os.Environ(), "ZV_E2E_MANIFEST="+manifestPath, "ZV_E2E_OUT="+out)
	browser.Stdout, browser.Stderr = os.Stdout, os.Stderr
	return browser.Run()
}

func writeJSON(path string, value any) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0o600)
}

func seed(ctx context.Context, db *database.DB) ([]account, error) {
	var adminID uuid.UUID
	if err := db.QueryRowContext(ctx, "SELECT id FROM users WHERE username = 'admin'").Scan(&adminID); err != nil {
		return nil, err
	}
	authService := auth.Service{DB: db}
	fileService := files.Service{DB: db}
	var accounts []account
	for i, batches := range []int{25, 3} {
		a, err := seedAccount(ctx, &authService, &fileService, adminID, fmt.Sprintf("search-%c", 'a'+i), batches)
		if err != nil {
			return nil, err
		}
		accounts = append(accounts, a)
	}
	// 测试只使用随机口令的普通账号，关闭基线中的默认管理员。
	_, err := db.ExecContext(ctx, "UPDATE users SET state = 'DISABLED' WHERE id = ?", adminID[:])
	return accounts, err
}

func seedAccount(ctx context.Context, authService *auth.Service, service *files.Service, adminID uuid.UUID, username string, batches int) (account, error) {
	a := account{Username: username, Password: rand.Text()}
	u, err := authService.CreateUser(ctx, adminID, auth.CreateUserParams{Username: username, Password: a.Password})
	if err != nil {
		return a, err
	}
	a.ID = u.ID.String()
	create := func(parent *uuid.UUID, name string, folder bool) (files.Node, *files.Error) {
		var n files.Node
		var e *files.Error
		if folder {
			n, e = service.CreateFolder(ctx, u.ID, parent, name)
		} else {
			// 只播种搜索需要的元数据；随机 contentID 没有对应内容，不验证预览/下载。
			n, e = service.CreateFile(ctx, u.ID, parent, name, 1024, uuid.New())
		}
		if e == nil {
			a.Nodes = append(a.Nodes, toNode(n))
		}
		return n, e
	}
	var parent *uuid.UUID
	for _, name := range []string{"项目文档", "2026-Q3", "同名", "同名"} {
		n, e := create(parent, name, true)
		if e != nil {
			return a, e
		}
		parent = &n.ID
	}
	for _, name := range []string{"架构方案", "架构资料"} {
		if _, e := create(parent, name, true); e != nil {
			return a, e
		}
	}
	for i := 0; i < batches; i++ {
		folder, e := create(parent, fmt.Sprintf("批次-%02d", i), true)
		if e != nil {
			return a, e
		}
		for j := 0; j < 5; j++ {
			if _, e := create(&folder.ID, fmt.Sprintf("架构图-%02d.md", j), false); e != nil {
				return a, e
			}
		}
	}
	for _, name := range []string{"位置变化说明.txt", "删除变化说明.txt", username + "专属说明.txt"} {
		if _, e := create(parent, name, false); e != nil {
			return a, e
		}
	}
	if _, e := create(nil, "根部说明.txt", false); e != nil {
		return a, e
	}
	if _, e := create(nil, "归档", true); e != nil {
		return a, e
	}
	deleted, e := service.CreateFile(ctx, u.ID, parent, "架构已删除.txt", 1024, uuid.New())
	if e != nil {
		return a, e
	}
	if e := service.Delete(ctx, u.ID, deleted.ID); e != nil {
		return a, e
	}
	a.Trashed = toNode(deleted)
	// 从播种清单独立构造预期值，不调用被测搜索或路径解析服务。
	byID := map[string]node{}
	for _, n := range a.Nodes {
		byID[n.ID] = n
	}
	for i := range a.Nodes {
		n := &a.Nodes[i]
		parts := []string{}
		for id := n.ParentID; id != nil; {
			ancestor := byID[*id]
			parts = append([]string{ancestor.Name}, parts...)
			id = ancestor.ParentID
		}
		n.Path = "/" + strings.Join(parts, "/")
		if strings.Contains(n.Name, "架构") {
			a.Expected = append(a.Expected, *n)
		}
	}
	sort.Slice(a.Expected, func(i, j int) bool {
		x, y := a.Expected[i], a.Expected[j]
		if x.Type != y.Type {
			return x.Type == "folder"
		}
		if x.Name != y.Name {
			return x.Name < y.Name
		}
		return x.ID < y.ID
	})
	return a, nil
}

func toNode(n files.Node) node {
	result := node{ID: n.ID.String(), Name: n.Name, Type: string(n.Type)}
	if n.ParentID != nil {
		id := n.ParentID.String()
		result.ParentID = &id
	}
	return result
}
