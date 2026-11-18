//go:build windows

package main

import "os"

// ownedByCurrentUser 在 Windows 上不做属主校验（ACL 判断需要额外 API，
// 而用户级目录本来就只有本人可写），直接放行。
func ownedByCurrentUser(st os.FileInfo) bool { return true }
