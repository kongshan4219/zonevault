//go:build ignore

// zvtestclean 删掉 config.json 所指数据库里所有 zvtest_ 前缀的测试表。
//
// 测试被 Ctrl-C 打断时,建好的 zvtest_ 表来不及走 TestMain 的收尾清理,会
// 留在库里。这个脚本把它们一次性清掉。
//
// 只删 zvtest_ 前缀的表,不带前缀的正式业务表(users/sessions/
// schema_migrations 等)一行不碰,见 AGENTS.md §6。
//
// 用法:go run scripts/zvtestclean.go [config.json 路径]
//
// 注意:不要在测试正在跑的时候执行——它会把测试正在用的表一起删掉。
package main

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"strings"
	"time"

	_ "github.com/go-sql-driver/mysql"

	"zonevault/internal/config"
)

const testTablePrefix = "zvtest_"

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "zvtestclean:", err)
		os.Exit(1)
	}
}

func run() error {
	path := "config.json"
	if len(os.Args) > 1 {
		path = os.Args[1]
	}
	cfg, err := config.Load(path)
	if err != nil {
		return err
	}
	db, err := sql.Open("mysql", cfg.MySQL.DSN(true))
	if err != nil {
		return fmt.Errorf("open mysql: %w", err)
	}
	defer db.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		return fmt.Errorf("connect to %s:%d/%s: %w", cfg.MySQL.Host, cfg.MySQL.Port, cfg.MySQL.Database, err)
	}

	// 用 Go 代码过滤而不是 SQL 的 LIKE:'_' 是 LIKE 的通配符,而前缀里全是
	// 下划线(和各包 fixture 里的同名逻辑是同一个原因)。
	rows, err := db.QueryContext(ctx,
		"SELECT table_name FROM information_schema.tables WHERE table_schema = DATABASE()")
	if err != nil {
		return fmt.Errorf("list tables: %w", err)
	}
	var doomed []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			rows.Close()
			return fmt.Errorf("list tables: %w", err)
		}
		if strings.HasPrefix(name, testTablePrefix) {
			doomed = append(doomed, name)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("list tables: %w", err)
	}
	if len(doomed) == 0 {
		fmt.Printf("%s: 没有 %s 前缀的残留表\n", cfg.MySQL.Database, testTablePrefix)
		return nil
	}
	for _, name := range doomed {
		if _, err := db.ExecContext(ctx, "DROP TABLE IF EXISTS `"+name+"`"); err != nil {
			return fmt.Errorf("drop %s: %w", name, err)
		}
		fmt.Println("dropped", name)
	}
	fmt.Printf("%s: 删掉 %d 张 %s 前缀的残留表\n", cfg.MySQL.Database, len(doomed), testTablePrefix)
	return nil
}
