package storage

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestCheckMkzonefsUsesCurrentPATHWithoutExecutingIt(t *testing.T) {
	emptyPath := t.TempDir()
	t.Setenv("PATH", emptyPath)
	if err := (&Scanner{}).CheckMkzonefs(); err == nil {
		t.Fatal("CheckMkzonefs returned nil with an empty PATH")
	}

	fakePath := t.TempDir()
	if err := os.WriteFile(filepath.Join(fakePath, "mkzonefs"), nil, 0o755); err != nil {
		t.Fatalf("write fake mkzonefs: %v", err)
	}
	t.Setenv("PATH", fakePath)
	if err := (&Scanner{}).CheckMkzonefs(); err != nil {
		t.Fatalf("CheckMkzonefs: %v", err)
	}
}

func TestServiceIdentityMatchesCurrentProcess(t *testing.T) {
	uid, gid := ServiceIdentity()
	if uid != os.Getuid() || gid != os.Getgid() {
		t.Fatalf("ServiceIdentity() = (%d, %d), want (%d, %d)", uid, gid, os.Getuid(), os.Getgid())
	}
}

func TestFormatDeviceUsesInjectedRunnerAndConfirmedArguments(t *testing.T) {
	called := false
	s := &Scanner{RunCommand: func(ctx context.Context, name string, args ...string) ([]byte, error) {
		called = true
		if name != "mkzonefs" {
			t.Errorf("name = %q, want mkzonefs", name)
		}
		want := []string{
			"-L", "archive",
			"-o", "uid=" + strconv.Itoa(os.Getuid()) + ",gid=" + strconv.Itoa(os.Getgid()) + ",perm=640",
			"/dev/synthetic-test-device",
		}
		if strings.Join(args, "\x00") != strings.Join(want, "\x00") {
			t.Errorf("args = %#v, want %#v", args, want)
		}
		for _, arg := range args {
			if arg == "-f" {
				t.Error("args unexpectedly contain -f")
			}
		}
		return nil, nil
	}}

	stderr, err := s.FormatDevice(context.Background(), "/dev/synthetic-test-device", "archive")
	if err != nil || stderr != "" {
		t.Fatalf("FormatDevice = (%q, %v), want success", stderr, err)
	}
	if !called {
		t.Fatal("injected runner was not called")
	}
}

func TestFormatDeviceReturnsStderrTruncatedToTwoThousandBytes(t *testing.T) {
	wantErr := errors.New("synthetic exit status")
	s := &Scanner{RunCommand: func(context.Context, string, ...string) ([]byte, error) {
		return []byte(strings.Repeat("x", maxFormatErrorBytes+25)), wantErr
	}}

	stderr, err := s.FormatDevice(context.Background(), "/dev/synthetic-test-device", "archive")
	if !errors.Is(err, wantErr) {
		t.Fatalf("err = %v, want %v", err, wantErr)
	}
	if len(stderr) != maxFormatErrorBytes {
		t.Fatalf("stderr length = %d, want %d", len(stderr), maxFormatErrorBytes)
	}
}
