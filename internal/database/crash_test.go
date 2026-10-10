package database

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// TestCrashRecovery 只结束本例创建的子进程，验证已提交和未提交 WAL 的恢复边界。
func TestCrashRecovery(t *testing.T) {
	path := filepath.Join(t.TempDir(), "metadata.db")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestCrashWriterHelper$")
	cmd.Env = append(os.Environ(), "ZONEVAULT_CRASH_TEST_DB="+path)
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	scanner := bufio.NewScanner(pipe)
	if !scanner.Scan() || scanner.Text() != "ready" {
		t.Fatalf("child did not reach transaction boundary: %s", scanner.Text())
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var count, id int
	if err := db.QueryRowContext(ctx, "SELECT count(*), max(id) FROM sample").Scan(&count, &id); err != nil || count != 1 || id != 1 {
		t.Fatalf("recovered rows: %d %d %v", count, id, err)
	}
}

func TestCrashWriterHelper(t *testing.T) {
	path := os.Getenv("ZONEVAULT_CRASH_TEST_DB")
	if path == "" {
		return
	}
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := db.ExecContext(ctx, "CREATE TABLE sample (id INTEGER PRIMARY KEY); INSERT INTO sample VALUES (1)"); err != nil {
		t.Fatal(err)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO sample VALUES (2)"); err != nil {
		t.Fatal(err)
	}
	fmt.Println("ready")
	// 父进程在确定 SQL 已执行后发送 SIGKILL，不让 defer 或正常关闭掩盖恢复问题。
	select {}
}
