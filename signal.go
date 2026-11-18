package main

import (
	"os"
	"os/signal"
	"sync"
	"syscall"
)

// 进程被 Ctrl-C / SIGTERM 打断时，把还在写的临时文件清掉。
// 只登记「下载临时文件」这类明确属于本进程的中间产物，
// 不碰用户数据、不碰配置、不碰已完成的最终文件。

var (
	tempMu    sync.Mutex
	tempPaths = map[string]bool{}
	tempOnce  sync.Once
)

// trackTemp 登记一个待清理的临时文件路径。
func trackTemp(p string) {
	if p == "" {
		return
	}
	tempMu.Lock()
	tempPaths[p] = true
	tempMu.Unlock()
	installSignalCleanup()
}

// untrackTemp 注销登记（正常收尾后调用，避免误删已改名的文件）。
func untrackTemp(p string) {
	if p == "" {
		return
	}
	tempMu.Lock()
	delete(tempPaths, p)
	tempMu.Unlock()
}

func installSignalCleanup() {
	tempOnce.Do(func() {
		ch := make(chan os.Signal, 1)
		signal.Notify(ch, os.Interrupt, syscall.SIGTERM)
		go func() {
			sig := <-ch
			tempMu.Lock()
			for p := range tempPaths {
				os.Remove(p)
			}
			tempMu.Unlock()
			// 按惯例返回 128+信号值：SIGINT→130，SIGTERM→143。
			// 调用方据此能区分「被人为中断」和「业务失败」。
			code := 130
			if sig == syscall.SIGTERM {
				code = 143
			}
			os.Exit(code)
		}()
	})
}
