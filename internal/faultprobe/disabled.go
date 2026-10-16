//go:build !zvfault

// faultprobe 只在专项构建中提供确定性故障屏障；普通构建不读取故障环境或文件。
package faultprobe

import "os"

const Enabled = false

func RecordError(string, error, map[string]any) {}

func Hit(string, map[string]any)              {}
func Check(string, map[string]any) error      { return nil }
func Write(f *os.File, p []byte) (int, error) { return f.Write(p) }

type StageWriter struct{ File *os.File }

func (w StageWriter) Write(p []byte) (int, error) { return w.File.Write(p) }
