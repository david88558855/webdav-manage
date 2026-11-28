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

// processAlive 判断 pid 对应的进程是否还在（kill 信号 0 只探测不发送）。
// 用于陈旧锁接管：持有者还活着就不抢锁。
func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	return syscall.Kill(pid, 0) == nil
}
