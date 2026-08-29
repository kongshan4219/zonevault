package storage

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"strconv"
)

const maxFormatErrorBytes = 2000

// CommandRunner 是格式化命令的可注入执行器。返回值只承载 stderr;测试用假
// 实现验证 mkzonefs 参数,默认实现才会真正启动外部进程。
type CommandRunner func(ctx context.Context, name string, args ...string) ([]byte, error)

func defaultCommandRunner(ctx context.Context, name string, args ...string) ([]byte, error) {
	var stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stderr = &stderr
	err := cmd.Run()
	return stderr.Bytes(), err
}

func (s *Scanner) commandRunner() CommandRunner {
	if s.RunCommand != nil {
		return s.RunCommand
	}
	return defaultCommandRunner
}

// ServiceIdentity 返回运行 zonevaultd 的系统账号 uid/gid。格式化时用它固定 zone
// 文件属主,设备详情接口也用它向管理员如实展示这个身份,两处共用同一个数据源。
func ServiceIdentity() (uid, gid int) {
	return os.Getuid(), os.Getgid()
}

// CheckMkzonefs 按当前进程的 PATH 查找 mkzonefs。这里只确认运行时依赖存在,
// 不执行命令。
func (s *Scanner) CheckMkzonefs() error {
	_, err := exec.LookPath("mkzonefs")
	return err
}

// FormatDevice 调用 mkzonefs 格式化已经完成实时状态校验的设备路径。uid/gid
// 固定取当前 zonevaultd 进程身份,perm 固定为 640,并且刻意不传 -f。
// 命令失败时返回截断到 2000 字节的 stderr 原文。
func (s *Scanner) FormatDevice(ctx context.Context, devicePath, label string) (string, error) {
	uid, gid := ServiceIdentity()
	options := "uid=" + strconv.Itoa(uid) + ",gid=" + strconv.Itoa(gid) + ",perm=640"
	stderr, err := s.commandRunner()(ctx, "mkzonefs", "-L", label, "-o", options, devicePath)
	if err == nil {
		return "", nil
	}
	if len(stderr) > maxFormatErrorBytes {
		stderr = stderr[:maxFormatErrorBytes]
	}
	return string(stderr), err
}
