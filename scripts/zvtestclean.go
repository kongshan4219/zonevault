//go:build ignore

// zvtestclean 只清理本项目临时 SQLite fixture，不接受运行配置或任意目标路径。
// 必须在没有测试运行时执行；持锁的目录与没有本项目标记的目录均跳过。
package main

import (
	"fmt"
	"os"

	"zonevault/internal/testdb"
)

func main() {
	if len(os.Args) != 1 {
		fmt.Fprintln(os.Stderr, "用法: make test-clean（不接受 config.json 或目录参数）")
		os.Exit(1)
	}
	count, err := testdb.CleanStale(testdb.Root)
	if err != nil {
		fmt.Fprintln(os.Stderr, "zvtestclean:", err)
		os.Exit(1)
	}
	fmt.Printf("清理 %d 个未被使用的 SQLite fixture\n", count)
}
