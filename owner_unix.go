//go:build !windows

package main

import (
	"os"
	"syscall"
)

// ownedByCurrentUser 判断文件是否属于当前进程的用户。
// 用来避免在共享目录里执行别人放的二进制。
func ownedByCurrentUser(st os.FileInfo) bool {
	sys, ok := st.Sys().(*syscall.Stat_t)
	if !ok {
		return false
	}
	return int(sys.Uid) == os.Getuid()
}
