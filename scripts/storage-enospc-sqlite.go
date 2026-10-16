//go:build ignore

// storage-enospc-sqlite 在控制器创建并迁移的有界 ext4 文件库上定位 WAL 与 checkpoint 错误。
// 只通过标准输入屏障等待控制器填充镜像；不注入 errno、不限制 SQLite 页数。
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"modernc.org/sqlite"
	"zonevault/internal/database"
)

var input = bufio.NewScanner(os.Stdin)

func emit(v any) {
	if err := json.NewEncoder(os.Stdout).Encode(v); err != nil {
		panic(err)
	}
}

func wait() {
	if !input.Scan() || input.Text() != "continue" {
		panic("controller pipe closed")
	}
}

func sizes(path string) map[string]int64 {
	m := map[string]int64{}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if i, err := os.Stat(path + suffix); err == nil {
			m["metadata.db"+suffix] = i.Size()
		}
	}
	return m
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	if len(os.Args) != 3 {
		return errors.New("requires dedicated fixture root and case")
	}
	root, mode := os.Args[1], os.Args[2]
	if filepath.Dir(root) != "/srv/cache/zonevault-sqlite-tests" || !strings.HasPrefix(filepath.Base(root), "zvtest-fault-") {
		return errors.New("not a dedicated fixture")
	}
	marker, err := os.ReadFile(filepath.Join(root, "fixture.owner"))
	if err != nil || string(marker) != "zonevault-sqlite-fixture-v1\n" {
		return errors.New("missing fixture marker")
	}
	path := filepath.Join(root, "sqlite", "metadata.db")
	canonical, err := filepath.EvalSymlinks(path)
	if err != nil || canonical != path {
		return errors.New("noncanonical fixture database")
	}
	var fs, parent syscall.Statfs_t
	if err := syscall.Statfs(filepath.Dir(path), &fs); err != nil {
		return err
	}
	if err := syscall.Statfs(root, &parent); err != nil {
		return err
	}
	if fs.Type != 0xef53 || fs.Fsid == parent.Fsid || fs.Blocks*uint64(fs.Bsize) > 64*1024*1024 {
		return errors.New("requires separate ext4 filesystem of at most 64 MiB")
	}
	lock, err := database.AcquireInstanceLock(path)
	if err != nil {
		return err
	}
	defer lock.Release()
	db, err := database.OpenExisting(path)
	if err != nil {
		return err
	}
	defer db.Close()
	ctx := context.Background()
	exec := func(q string) error { _, e := db.ExecContext(ctx, q); return e }
	for _, q := range []string{
		"PRAGMA wal_autocheckpoint=0",
		"CREATE TABLE zvtest_enospc_control (id INTEGER PRIMARY KEY, value TEXT NOT NULL)",
		"INSERT INTO zvtest_enospc_control VALUES (1, 'committed-control')",
		"CREATE TABLE zvtest_enospc_tx (id INTEGER PRIMARY KEY, payload BLOB NOT NULL)",
		"PRAGMA wal_checkpoint(TRUNCATE)",
	} {
		if err := exec(q); err != nil {
			return err
		}
	}
	var version, journal string
	if err := db.QueryRowContext(ctx, "SELECT sqlite_version()").Scan(&version); err != nil {
		return err
	}
	if err := db.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&journal); err != nil || journal != "wal" {
		return fmt.Errorf("journal=%s: %v", journal, err)
	}
	before := sizes(path)
	var failure error
	if mode == "checkpoint-main" {
		// 提交留在 WAL；填满镜像后 checkpoint 必须扩展主库，失败不能丢弃已提交帧。
		if err := exec("INSERT INTO zvtest_enospc_tx VALUES (1, zeroblob(2097152))"); err != nil {
			return err
		}
		emit(map[string]any{"phase": "ready", "case": mode, "version": version, "journal": journal, "before": before, "beforePressure": sizes(path)})
		wait()
		failure = exec("PRAGMA wal_checkpoint(TRUNCATE)")
	} else if mode == "wal-write" || mode == "wal-commit" {
		settings := []string{"PRAGMA cache_size=8", "PRAGMA cache_spill=ON"}
		if mode == "wal-commit" {
			settings = []string{"PRAGMA cache_size=-8192", "PRAGMA cache_spill=OFF"}
		}
		for _, q := range settings {
			if err := exec(q); err != nil {
				return err
			}
		}
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		var syncMode int
		if err := tx.QueryRowContext(ctx, "PRAGMA synchronous").Scan(&syncMode); err != nil || syncMode != 2 {
			return fmt.Errorf("synchronous=%d: %v", syncMode, err)
		}
		if _, err := tx.ExecContext(ctx, "UPDATE zvtest_enospc_control SET value='must-rollback' WHERE id=1"); err != nil {
			return err
		}
		if mode == "wal-commit" {
			if _, err := tx.ExecContext(ctx, "INSERT INTO zvtest_enospc_tx VALUES (1, zeroblob(1048576))"); err != nil {
				return err
			}
		}
		emit(map[string]any{"phase": "ready", "case": mode, "version": version, "journal": journal, "synchronous": syncMode, "settings": settings, "before": before, "beforePressure": sizes(path)})
		wait()
		if mode == "wal-commit" {
			failure = tx.Commit()
		} else {
			_, failure = tx.ExecContext(ctx, "INSERT INTO zvtest_enospc_tx VALUES (1, zeroblob(2097152))")
		}
		// 此处不正常关闭或 checkpoint；父控制器先停本进程并保存 DB/WAL/SHM。
	} else {
		return errors.New("unknown case")
	}
	var se *sqlite.Error
	if !errors.As(failure, &se) || (se.Code()&255 != 13 && se.Code()&255 != 10) {
		return fmt.Errorf("expected native SQLITE_FULL/IOERR, got %v", failure)
	}
	emit(map[string]any{"phase": "failed", "case": mode, "error": failure.Error(), "sqliteCode": se.Code(), "after": sizes(path)})
	wait()
	return errors.New("controller must stop the probe before recovering the filesystem")
}
