package main

import (
	"os"

	"github.com/viktorxia/immkv_anno/internal/cmd"
)

// main 是程序的起点，把用户输入交给命令处理，再用处理结果作为退出码。
func main() {
	// 跳过程序名，只把用户输入的命令和选项交给 Run。
	os.Exit(cmd.Run(os.Args[1:], os.Stdout, os.Stderr))
}
