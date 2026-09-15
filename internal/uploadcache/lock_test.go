package uploadcache

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// 这组测试只用 t.TempDir(),不连数据库。

func TestAcquireInstanceLockWritesOwnPID(t *testing.T) {
	dir := t.TempDir()
	lock, err := AcquireInstanceLock(dir)
	if err != nil {
		t.Fatalf("AcquireInstanceLock: %v", err)
	}
	defer lock.Release()

	body, err := os.ReadFile(filepath.Join(dir, LockFileName))
	if err != nil {
		t.Fatalf("read lock file: %v", err)
	}
	if got, want := strings.TrimSpace(string(body)), strconv.Itoa(os.Getpid()); got != want {
		t.Errorf("lock file holds pid %q, want %q", got, want)
	}
}

func TestAcquireInstanceLockRejectsSecondHolder(t *testing.T) {
	dir := t.TempDir()
	first, err := AcquireInstanceLock(dir)
	if err != nil {
		t.Fatalf("first AcquireInstanceLock: %v", err)
	}
	defer first.Release()

	// flock 按打开的文件描述区分持有者,同一进程里再打开一次同样会被拒绝。
	second, err := AcquireInstanceLock(dir)
	if err == nil {
		second.Release()
		t.Fatal("second AcquireInstanceLock succeeded while the first is held")
	}
	if !errors.Is(err, ErrInstanceLocked) {
		t.Fatalf("second AcquireInstanceLock error = %v, want ErrInstanceLocked", err)
	}
	if want := "pid " + strconv.Itoa(os.Getpid()); !strings.Contains(err.Error(), want) {
		t.Errorf("error %q does not name the holder (%s)", err, want)
	}
}

func TestAcquireInstanceLockAgainAfterRelease(t *testing.T) {
	dir := t.TempDir()
	first, err := AcquireInstanceLock(dir)
	if err != nil {
		t.Fatalf("first AcquireInstanceLock: %v", err)
	}
	if err := first.Release(); err != nil {
		t.Fatalf("Release: %v", err)
	}
	if err := first.Release(); err != nil {
		t.Fatalf("second Release should be a no-op, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, LockFileName)); err != nil {
		t.Fatalf("lock file should stay after Release: %v", err)
	}

	again, err := AcquireInstanceLock(dir)
	if err != nil {
		t.Fatalf("AcquireInstanceLock after Release: %v", err)
	}
	again.Release()
}

func TestAcquireInstanceLockCreatesMissingDir(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "nested", "cache")
	lock, err := AcquireInstanceLock(dir)
	if err != nil {
		t.Fatalf("AcquireInstanceLock: %v", err)
	}
	defer lock.Release()
	if _, err := os.Stat(filepath.Join(dir, LockFileName)); err != nil {
		t.Fatalf("lock file not created: %v", err)
	}
}

// instanceLockHelperEnv 让测试二进制以子进程身份持锁,供下面的进程退出测试使用。
const instanceLockHelperEnv = "ZV_INSTANCE_LOCK_HELPER_DIR"

func TestInstanceLockHelperProcess(t *testing.T) {
	dir := os.Getenv(instanceLockHelperEnv)
	if dir == "" {
		t.Skip("helper process for TestInstanceLockReleasedWhenHolderIsKilled")
	}
	if _, err := AcquireInstanceLock(dir); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	fmt.Println("locked")
	time.Sleep(time.Minute) // 一直持锁,直到被父进程杀掉
	os.Exit(0)
}

// 持锁进程被 kill -9 后,内核释放锁,新进程能直接拿到——不存在需要人工清理的
// 陈旧锁文件。
func TestInstanceLockReleasedWhenHolderIsKilled(t *testing.T) {
	dir := t.TempDir()
	cmd := exec.Command(os.Args[0], "-test.run=^TestInstanceLockHelperProcess$")
	cmd.Env = append(os.Environ(), instanceLockHelperEnv+"="+dir)
	cmd.Stderr = os.Stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("stdout pipe: %v", err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start helper: %v", err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})

	line, err := bufio.NewReader(stdout).ReadString('\n')
	if strings.TrimSpace(line) != "locked" {
		t.Fatalf("helper did not report holding the lock: line %q, err %v", line, err)
	}

	_, err = AcquireInstanceLock(dir)
	if !errors.Is(err, ErrInstanceLocked) {
		t.Fatalf("AcquireInstanceLock while helper holds it: %v, want ErrInstanceLocked", err)
	}
	if want := "pid " + strconv.Itoa(cmd.Process.Pid); !strings.Contains(err.Error(), want) {
		t.Errorf("error %q does not name the helper (%s)", err, want)
	}

	if err := cmd.Process.Kill(); err != nil {
		t.Fatalf("kill helper: %v", err)
	}
	_ = cmd.Wait()

	lock, err := AcquireInstanceLock(dir)
	if err != nil {
		t.Fatalf("AcquireInstanceLock after the holder was killed: %v", err)
	}
	lock.Release()
}
