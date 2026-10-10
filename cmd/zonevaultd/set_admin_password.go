package main

import (
	"bufio"
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"golang.org/x/crypto/bcrypt"

	"zonevault/internal/config"
	"zonevault/internal/database"
)

// defaultUsersTable 是真实生产环境用的表名;这里做一个简单的标识符校验,防住
// 测试用的那一个覆盖值,和 internal/auth、internal/migrate 的做法一样,因为
// 这个表名是拼进 SQL 文本里的。
const defaultUsersTable = "users"

var identifierPattern = regexp.MustCompile(`^[A-Za-z0-9_]+$`)

// runSetAdminPassword 实现 docs/slices/01-login.md §5 里的
// `zonevaultd set-admin-password` CLI:交互式读取新密码(绝不接受命令行参数,
// 避免留在 shell 历史或进程列表里),然后写到种子管理员账号上。
func runSetAdminPassword(args []string, stdin io.Reader, out io.Writer) error {
	fs := flag.NewFlagSet("zonevaultd set-admin-password", flag.ContinueOnError)
	configPath := fs.String("config", "config.json", "path to config.json")
	if err := fs.Parse(args); err != nil {
		return err
	}

	cfg, err := config.Load(*configPath)
	if err != nil {
		return err
	}

	db, err := database.OpenExisting(cfg.SQLite.Path)
	if err != nil {
		return fmt.Errorf("open sqlite: %w", err)
	}
	defer db.Close()

	ctx, cancel := context.WithTimeout(context.Background(), connectTimeout)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		return fmt.Errorf("connect to sqlite: %w", err)
	}

	fmt.Fprint(out, "新密码: ")
	password, err := readLine(stdin)
	if err != nil {
		return fmt.Errorf("read password: %w", err)
	}

	if err := updateAdminPassword(ctx, db, defaultUsersTable, password); err != nil {
		return err
	}
	fmt.Fprintln(out, `admin 密码已更新`)
	return nil
}

// updateAdminPassword 对 password 做哈希后写入 admin 行,并清空
// must_change_password。usersTable 在生产环境默认是 "users";测试会把它指向
// 带 zvtest_ 前缀的表(AGENTS.md §6)。
func updateAdminPassword(ctx context.Context, db *database.DB, usersTable, password string) error {
	// 仅用裁剪判断纯空白，保存与登录始终使用原始密码字节；保留 CLI 的空白拒绝策略。
	if strings.TrimSpace(password) == "" {
		return errors.New("密码不能为空")
	}
	if !identifierPattern.MatchString(usersTable) {
		return fmt.Errorf("invalid users table name %q", usersTable)
	}

	var id uuid.UUID
	err := db.QueryRowContext(ctx, fmt.Sprintf("SELECT id FROM `%s` WHERE username = 'admin'", usersTable)).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return errors.New(`用户 "admin" 不存在`)
	}
	if err != nil {
		return fmt.Errorf("look up admin: %w", err)
	}

	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return fmt.Errorf("hash password: %w", err)
	}

	_, err = db.ExecContext(ctx, fmt.Sprintf(
		"UPDATE `%s` SET password_hash = ?, must_change_password = FALSE, updated_at = ? WHERE id = ?", usersTable),
		string(hash), time.Now().UTC(), id[:])
	if err != nil {
		return fmt.Errorf("update admin password: %w", err)
	}
	return nil
}

// readLine 读一行输入,不做回显遮蔽:golang.org/x/term 不在本切片获批准的依赖
// 范围内(只批准了 golang.org/x/crypto/bcrypt,见 docs/slices/01-login.md §3
// 决策 4),所以输入的密码在终端上是可见的。如果这个取舍以后要改,再来调整。
func readLine(r io.Reader) (string, error) {
	scanner := bufio.NewScanner(r)
	if !scanner.Scan() {
		if err := scanner.Err(); err != nil {
			return "", err
		}
		return "", errors.New("no input")
	}
	return scanner.Text(), nil
}
