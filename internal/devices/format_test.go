package devices

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func installFakeMkzonefs(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "mkzonefs"), nil, 0o755); err != nil {
		t.Fatalf("write fake mkzonefs: %v", err)
	}
	t.Setenv("PATH", dir)
}

func TestFormatDeviceOrchestratesValidationAndTranslatesErrors(t *testing.T) {
	db, prefix := newFixture(t)
	sc, deviceID := newRegisterableSDA(t)
	mountedPath := sc.ProcMountsPath
	unmountedPath := writeMounts(t, "")
	sc.ProcMountsPath = unmountedPath
	s := newTestService(db, prefix, sc)
	d, devErr := s.RegisterDevice(testCtx(t), RegisterParams{DevicePath: "/dev/sda", DeviceID: deviceID})
	if devErr != nil {
		t.Fatalf("RegisterDevice: %v", devErr)
	}

	called := 0
	sc.RunCommand = func(context.Context, string, ...string) ([]byte, error) {
		called++
		return nil, nil
	}

	// 查设备必须早于卷标校验:不存在的 id 即使卷标为空也返回 DEVICE_NOT_FOUND。
	if got := s.FormatDevice(testCtx(t), FormatDeviceParams{ID: uuid.New(), Label: ""}); got == nil || got.Code != CodeDeviceNotFound {
		t.Fatalf("unknown id error = %v, want %s", got, CodeDeviceNotFound)
	}
	for _, label := range []string{"", "   ", strings.Repeat("界", 33)} {
		if got := s.FormatDevice(testCtx(t), FormatDeviceParams{ID: d.ID, Label: label}); got == nil || got.Code != CodeInvalidRequest {
			t.Errorf("label %q error = %v, want %s", label, got, CodeInvalidRequest)
		}
	}
	if called != 0 {
		t.Fatalf("runner called %d times during id/label validation", called)
	}

	originalRoot := sc.SysBlockRoot
	sc.SysBlockRoot = t.TempDir()
	if got := s.FormatDevice(testCtx(t), FormatDeviceParams{ID: d.ID, Label: "archive"}); got == nil || got.Code != CodeDeviceNotEligibleForFormat || got.Message != "设备当前无法定位，可能已被拔出" {
		t.Fatalf("missing error = %+v", got)
	}
	sc.SysBlockRoot = originalRoot
	sc.ProcMountsPath = mountedPath
	if got := s.FormatDevice(testCtx(t), FormatDeviceParams{ID: d.ID, Label: "archive"}); got == nil || got.Code != CodeDeviceNotEligibleForFormat || got.Message != "设备当前已挂载，无法格式化" {
		t.Fatalf("mounted error = %+v", got)
	}
	if called != 0 {
		t.Fatalf("runner called %d times before eligibility passed", called)
	}

	sc.ProcMountsPath = unmountedPath
	t.Setenv("PATH", t.TempDir())
	if got := s.FormatDevice(testCtx(t), FormatDeviceParams{ID: d.ID, Label: "archive"}); got == nil || got.Code != CodeMkzonefsNotFound {
		t.Fatalf("missing mkzonefs error = %v, want %s", got, CodeMkzonefsNotFound)
	}
	if called != 0 {
		t.Fatalf("runner called %d times when mkzonefs was absent", called)
	}

	installFakeMkzonefs(t)
	wantRunErr := errors.New("synthetic mkzonefs failure")
	sc.RunCommand = func(context.Context, string, ...string) ([]byte, error) {
		called++
		return []byte("mkzonefs: synthetic failure"), wantRunErr
	}
	if got := s.FormatDevice(testCtx(t), FormatDeviceParams{ID: d.ID, Label: " archive "}); got == nil || got.Code != CodeFormatFailed || got.Message != "mkzonefs: synthetic failure" || !errors.Is(got.Err, wantRunErr) {
		t.Fatalf("format failure = %+v", got)
	}

	sc.RunCommand = func(context.Context, string, ...string) ([]byte, error) {
		called++
		return nil, nil
	}
	if got := s.FormatDevice(testCtx(t), FormatDeviceParams{ID: d.ID, Label: " archive "}); got != nil {
		t.Fatalf("FormatDevice success returned %v", got)
	}
	if called != 2 {
		t.Fatalf("runner calls = %d, want exactly failure + success", called)
	}
}
