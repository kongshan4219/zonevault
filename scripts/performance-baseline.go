//go:build ignore

// performance-baseline 使用独立配置、真实 HTTP 和本地证据目录执行性能实验。
package main

import (
	"fmt"
	"os"
	"zonevault/internal/perfbaseline"
)

func main() {
	if err := perfbaseline.Run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
