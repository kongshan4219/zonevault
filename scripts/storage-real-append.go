//go:build ignore

// storage-real-append 只供父控制器执行 M17，使用实际 AppendFrom 写满第 3 区并再追加一个对齐块。
package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"zonevault/internal/realfault"
	"zonevault/internal/storage"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
func run() error {
	if len(os.Args) != 2 {
		return errors.New("requires the controller fixture root")
	}
	t, err := realfault.Validate(os.Args[1])
	if err != nil {
		return err
	}
	p := filepath.Join(t.Mount, "seq", "3")
	i, err := os.Stat(p)
	if err != nil {
		return err
	}
	if i.Size() != 0 {
		return errors.New("M17 requires an empty, dedicated zone 3")
	}
	body := bytes.Repeat([]byte{'C'}, realfault.ZoneSize)
	h := sha256.Sum256(body)
	z := storage.NewZoneFS(t.Mount)
	if err := z.AppendFrom(3, bytes.NewReader(body), uint64(len(body))); err != nil {
		return err
	}
	i, err = os.Stat(p)
	if err != nil || i.Size() != realfault.ZoneSize {
		return errors.New("zone not exactly full")
	}
	err = z.AppendFrom(3, bytes.NewReader(make([]byte, 4096)), 4096)
	var errno syscall.Errno
	if !errors.As(err, &errno) {
		return fmt.Errorf("expected actual kernel capacity error, got %v", err)
	}
	after, statErr := os.Stat(p)
	if statErr != nil {
		return statErr
	}
	record := map[string]any{"zone": 3, "capacity": realfault.ZoneSize, "beforeOverflow": i.Size(), "afterOverflow": after.Size(), "attemptedBytes": 4096, "errno": int(errno), "error": err.Error(), "fillSHA256": hex.EncodeToString(h[:]), "source": "actual zonefs AppendFrom; no injected errno"}
	if e := json.NewEncoder(os.Stdout).Encode(record); e != nil {
		return e
	}
	if (errno != syscall.EFBIG && errno != syscall.ENOSPC) || after.Size() != i.Size() {
		return errors.New("unexpected capacity boundary outcome")
	}
	return nil
}
