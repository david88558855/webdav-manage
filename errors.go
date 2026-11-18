package main

import (
	"encoding/json"
	"fmt"
	"os"
)

// 错误码常量。AI 依赖这些稳定的字符串做分支判断，不要随意改名。
const (
	CodeUsage        = "usage_error"
	CodeNoProfile    = "no_profile"
	CodeNoActive     = "no_active_user"
	CodeProfileMiss  = "profile_not_found"
	CodeAuthFailed   = "auth_failed"
	CodeForbidden    = "forbidden"
	CodeNotFound     = "not_found"
	CodeParentMiss   = "parent_missing"
	CodeDirNotEmpty  = "dir_not_empty"
	CodeLocked       = "locked"
	CodeConflict     = "conflict"
	CodeQuota        = "quota_exceeded"
	CodeTooLarge     = "too_large"
	CodePathOutside  = "path_outside_base"
	CodeLocalExists  = "local_file_exists"
	CodeLocalMissing = "local_file_missing"
	CodeServerError  = "server_error"
	CodeNetwork      = "network_error"
	CodeTimeout      = "timeout"
	CodeTLSCert      = "tls_cert_invalid"
	CodeNotSupported = "not_supported"
	CodeRedirect     = "redirect"
	CodeInternal     = "internal_error"
)

// AppError 是带 AI 可执行建议的业务错误。
type AppError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Hint    string `json:"hint,omitempty"`
	// Path 便于 AI 定位是哪个路径出的问题
	Path string `json:"path,omitempty"`
	// Details 承载「部分成功」等结构化信息，例如批量删除时已删掉的条目。
	// 批量操作中途失败时，AI 需要知道哪些已经生效，否则会重复删除或误判。
	Details any `json:"details,omitempty"`
}

func (e *AppError) Error() string { return e.Message }

func newErr(code, msg, hint string) *AppError {
	return &AppError{Code: code, Message: msg, Hint: hint}
}

// usageErr 用于参数错误，hint 一般直接给出正确用法。
func usageErr(msg, hint string) *AppError {
	return &AppError{Code: CodeUsage, Message: msg, Hint: hint}
}

// ---------- 统一输出信封 ----------

type envelope struct {
	OK    bool      `json:"ok"`
	Data  any       `json:"data,omitempty"`
	Error *AppError `json:"error,omitempty"`
}

// emit 把成功结果写到 stdout。stdout 永远只有一份可解析的 JSON。
func emit(data any) {
	enc := json.NewEncoder(os.Stdout)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	_ = enc.Encode(envelope{OK: true, Data: data})
}

// stdoutTainted 表示 stdout 已经写入了非 JSON 内容（典型场景：dav get -o - 下载
// 到一半失败）。此时错误不能再写 stdout，否则会污染整条管道的数据。
var stdoutTainted bool

// fail 把错误写到 stdout（仍然保持 JSON 可解析），返回进程退出码。
func fail(err error) int {
	var ae *AppError
	if e, ok := err.(*AppError); ok {
		ae = e
	} else {
		ae = &AppError{Code: CodeInternal, Message: err.Error()}
	}

	if stdoutTainted {
		// 数据已经流到 stdout 上了，JSON 只能写 stderr——再掺人类文本会让
		// 这行 JSON 也解析不了，所以这里只留 JSON。
		enc := json.NewEncoder(os.Stderr)
		enc.SetEscapeHTML(false)
		enc.SetIndent("", "  ")
		_ = enc.Encode(envelope{OK: false, Error: ae})
		return 1
	}

	enc := json.NewEncoder(os.Stdout)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	_ = enc.Encode(envelope{OK: false, Error: ae})

	if ae.Code == CodeUsage {
		return 2
	}
	return 1
}

// logf 只往 stderr 写，不污染 stdout 的 JSON。
func logf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
}
