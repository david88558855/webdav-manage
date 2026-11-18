package main

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
)

type getResult struct {
	Size        int64
	ContentType string
}

// putStream 上传内容。size < 0 表示长度未知（走 chunked）。
// reopen 用于重试和 307/308 重定向时重新取一份请求体；文件上传时传入，
// 否则一旦断线就无法重放，重试机制形同虚设。
func (c *Client) putStream(remote string, body io.Reader, size int64, reopen func() (io.ReadCloser, error)) error {
	u := c.urlFor(remote)
	req, err := http.NewRequest("PUT", u, body)
	if err != nil {
		return newErr(CodeInternal, err.Error(), "")
	}
	if size >= 0 {
		req.ContentLength = size
	}
	if reopen != nil {
		req.GetBody = reopen
	}
	req.Header.Set("Content-Type", "application/octet-stream")

	resp, err := c.do(req, true)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case 200, 201, 204:
		drain(resp)
		return nil
	}
	drain(resp)
	return c.statusErr("PUT", u, resp)
}

// get 把远端内容写进 w。调用方决定 w 是文件还是 stdout。
func (c *Client) get(remote string, w io.Writer) (*getResult, error) {
	u := c.urlFor(remote)
	req, err := http.NewRequest("GET", u, nil)
	if err != nil {
		return nil, newErr(CodeInternal, err.Error(), "")
	}
	resp, err := c.do(req, true)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode == 404 {
		drain(resp)
		return nil, &AppError{Code: CodeNotFound, Message: "远端文件不存在",
			Hint: "先执行 dav ls 确认文件名（注意大小写）", Path: displayPath(c.root, remote)}
	}
	if resp.StatusCode >= 400 {
		drain(resp)
		return nil, c.statusErr("GET", u, resp)
	}

	// 目标是目录时，多数服务端不会报错，而是回 200 + 一段 HTML 目录列表。
	// 这种内容一旦落盘，用户会得到一个名为 a.md 的 HTML 页面，而且命令还报
	// 「下载完成」——必须在写任何字节之前就拦住。
	if ct := strings.ToLower(resp.Header.Get("Content-Type")); isDirContentType(ct) {
		drain(resp)
		return nil, &AppError{Code: CodeNotSupported, Message: "远端路径是目录，不能下载",
			Hint: "列目录请用 dav ls；下载请给出具体文件名", Path: displayPath(c.root, remote)}
	}

	// 前端下载和长传输：禁用连接复用超时影响
	tw := &writeTracker{w: w}
	n, err := io.Copy(tw, resp.Body)
	if err != nil {
		// 把「网络读失败」和「本地写失败」分开：磁盘满/无权限报成网络错误，
		// 只会让调用方白白重试一次。
		if tw.err != nil {
			return nil, &AppError{Code: CodeInternal,
				Message: fmt.Sprintf("写入本地失败（已收到 %d 字节）: %v", n, tw.err),
				Hint:    "检查目标磁盘剩余空间与写权限；已有文件不会被破坏"}
		}
		if errors.Is(err, io.ErrUnexpectedEOF) || strings.Contains(err.Error(), "unexpected EOF") {
			return nil, newErr(CodeNetwork, fmt.Sprintf("下载中断（已收到 %d 字节）", n),
				"网络不稳定或服务端提前关闭连接，请重试；大文件建议在网络稳定时下载")
		}
		return nil, newErr(CodeNetwork, "下载失败: "+err.Error(),
			"网络中断，请重试")
	}
	res := &getResult{Size: n, ContentType: resp.Header.Get("Content-Type")}
	if cl := resp.Header.Get("Content-Length"); cl != "" {
		if exp, err := strconv.ParseInt(cl, 10, 64); err == nil && exp != n {
			return nil, newErr(CodeNetwork, fmt.Sprintf("下载长度不符：期望 %d，实际 %d", exp, n),
				"服务端响应不完整，请重试")
		}
	}
	return res, nil
}

// writeTracker 记录写入端自身的错误，用来区分「读远端失败」与「写本地失败」。
type writeTracker struct {
	w   io.Writer
	err error
}

func (t *writeTracker) Write(p []byte) (int, error) {
	n, err := t.w.Write(p)
	if err != nil {
		t.err = err
	}
	return n, err
}

// isDirContentType 判断响应类型是否明确表示「这是个集合」。
// 只用权威的目录 MIME，不做 HTML 猜测（正常文件也可能是 text/html）。
func isDirContentType(ct string) bool {
	switch {
	case strings.HasPrefix(ct, "inode/directory"),
		strings.HasPrefix(ct, "httpd/unix-directory"),
		strings.HasPrefix(ct, "application/x-directory"):
		return true
	}
	return false
}
