//go:build windows

package main

import "os"

// ownedByCurrentUser 在 Windows 上不做属主校验（ACL 判断需要额外 API，
// 而用户级目录本来就只有本人可写），直接放行。
func ownedByCurrentUser(st os.FileInfo) bool { return true }

// processAlive 判断 pid 对应的进程是否还在。
// Windows 上 os.FindProcess 会实际向系统查询进程是否存在（与 Unix 不同），
// 因此可据此判断；探测不到时按「已死」处理，允许接管陈旧锁。
func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	p, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	// Windows 上 FindProcess 成功即代表进程存在；不做 Signal(0)，
	// 因为 Windows 的信号实现与 Unix 语义不同，避免误判。
	return p != nil && p.Pid == pid
}
