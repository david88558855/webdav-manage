package main

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

type Client struct {
	base     *url.URL // 服务器根，Path 已确保以 / 结尾
	root     string   // 工作根（规范化后的远端绝对路径）
	user     string
	pass     string
	token    string
	authMode string // basic | bearer | none
	hc       *http.Client
	verbose  bool
	retries  int
}

// newClient 依据 profile 构造客户端。服务器地址末尾补斜杠，避免 resolve 时把最后一段吃掉。
func newClient(p *Profile, verbose bool) (*Client, error) {
	u, err := url.Parse(strings.TrimSpace(p.URL))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return nil, newErr(CodeUsage, "服务器地址不合法: "+p.URL,
			"应形如 https://nas.example.com/dav/ 或 http://127.0.0.1:8080/dav/")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, newErr(CodeUsage, "仅支持 http/https 协议的 WebDAV 地址", "当前: "+u.Scheme)
	}
	if !strings.HasSuffix(u.Path, "/") {
		u.Path += "/"
	}

	timeout := 60 * time.Second
	if p.Timeout > 0 {
		timeout = time.Duration(p.Timeout) * time.Second
	}

	tr := &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   15 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: timeout,
		ExpectContinueTimeout: 2 * time.Second,
		MaxIdleConnsPerHost:   4,
		ForceAttemptHTTP2:     true,
	}
	if p.Insecure {
		tr.TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
	}

	root, _ := normalizeRemote(p.Root)

	mode := p.Auth
	if mode == "" {
		mode = "basic"
	}

	c := &Client{
		base:     u,
		root:     root,
		user:     p.User,
		authMode: mode,
		hc: &http.Client{
			Transport: tr,
			Timeout:   0, // 整体超时由 transport/ctx 控制，大文件不能被整体超时打断
			// Go 默认会把 301/302 上的非 GET 请求改写成 GET，对 PUT/DELETE/PROPFIND
			// 来说等于「悄悄变成读请求且返回成功」，必须拦下来由调用方处理。
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				if len(via) >= 5 {
					return errors.New("重定向次数过多")
				}
				if len(via) > 0 && req.Response != nil {
					prev := via[len(via)-1]
					switch req.Response.StatusCode {
					case 301, 302, 303:
						if prev.Method != "GET" && prev.Method != "HEAD" {
							return http.ErrUseLastResponse
						}
					}
				}
				return nil
			},
		},
		verbose: verbose,
		retries: 2,
	}
	switch mode {
	case "bearer":
		c.token = p.Token
	case "basic":
		c.pass = p.Token // basic 模式下 Token 字段存的是密码
	}
	return c, nil
}

// urlFor 把规范化远端路径拼成完整请求 URL。
//
// 关键点：url.URL 的 Path 字段是「已解码」形式，若把 %E4%B8%AD 塞进 Path，
// String() 会把 % 再转义成 %25，导致双重编码——服务器上会真的存成
// "%E4%B8%AD.md" 这种文件名，其他客户端看到的就是一堆乱码。
// 正确做法：Path 放解码值，RawPath 放编码值，String() 会优先用 RawPath。
func (c *Client) urlFor(remote string) string {
	return c.buildURL(remote, false)
}

// dirURL 用于集合类请求（PROPFIND/MKCOL），路径必须以 / 结尾。
func (c *Client) dirURL(remote string) string {
	return c.buildURL(remote, true)
}

func (c *Client) buildURL(remote string, isDir bool) string {
	u := *c.base
	baseEsc := strings.TrimSuffix(u.EscapedPath(), "/")

	seg := escapeRemote(remote) // 总是以 / 开头
	if seg == "/" {
		seg = ""
	}
	raw := baseEsc + seg
	// 服务器根（remote 为 "/"）也要保留结尾斜杠：部分服务端对不带斜杠的
	// 集合地址会回 301，PROPFIND/PUT 被重定向后语义就变了。
	if raw == "" {
		raw = "/"
	}
	if (isDir || seg == "") && !strings.HasSuffix(raw, "/") {
		raw += "/"
	}

	dec, err := url.PathUnescape(raw)
	if err != nil {
		dec = raw
	}
	u.Path = dec
	u.RawPath = raw
	return u.String()
}

// do 统一发请求：附加认证头、重试、错误映射。
func (c *Client) do(req *http.Request, retryable bool) (*http.Response, error) {
	c.applyAuth(req)
	req.Header.Set("User-Agent", "dav/"+version+" (webdav-cli-for-ai)")

	var lastErr error
	for attempt := 0; attempt <= c.retries; attempt++ {
		if attempt > 0 {
			backoff := time.Duration(300*(1<<(attempt-1))) * time.Millisecond
			c.logf("重试第 %d 次（等待 %v）", attempt, backoff)
			time.Sleep(backoff)
		}
		resp, err := c.hc.Do(req)
		if err != nil {
			lastErr = c.mapNetErr(err)
			if !retryable || attempt == c.retries {
				return nil, lastErr
			}
			// 请求体不可重放时绝对不能重试。
			//
			// 这是最危险的一处：第一次尝试已经把 body 读掉了，重试只会把
			// 「剩下没读的那部分」再发一遍。服务端收到一个截断的文件并回
			// 201/204，本地看起来是成功——用户上传 1MB 实际存了 3KB。
			// 典型来源：dav up - 从标准输入读，或调用方没提供 GetBody。
			if req.Body != nil && req.Body != http.NoBody && req.GetBody == nil {
				return nil, lastErr
			}
			if req.GetBody != nil {
				body, berr := req.GetBody()
				if berr != nil {
					return nil, lastErr
				}
				req.Body = body
			}
			continue
		}
		c.logf("%s %s -> %d", req.Method, redactURL(req.URL.String()), resp.StatusCode)
		if retryable && (resp.StatusCode == 429 || resp.StatusCode >= 500) && attempt < c.retries {
			// 与网络错误同理：请求体不能重放时，重试只会发出残缺的内容。
			// 这里直接把这一次的响应交给调用方，按状态码正常报错。
			if !bodyReplayable(req) {
				return resp, nil
			}
			drain(resp)
			lastErr = c.statusErr(req.Method, req.URL.Path, resp)
			if req.GetBody != nil {
				body, berr := req.GetBody()
				if berr != nil {
					return nil, lastErr
				}
				req.Body = body
			}
			continue
		}
		return resp, nil
	}
	return nil, lastErr
}

func (c *Client) logf(format string, args ...any) {
	if c.verbose {
		logf("· "+format, args...)
	}
}

// bodyReplayable 判断请求体能否原样再发一次。
// 没有请求体（GET/PROPFIND 之外的读操作）或提供了 GetBody 才算可重放。
func bodyReplayable(req *http.Request) bool {
	if req.Body == nil || req.Body == http.NoBody {
		return true
	}
	return req.GetBody != nil
}

func redactURL(s string) string {
	u, err := url.Parse(s)
	if err != nil {
		return s
	}
	if u.User != nil {
		u.User = url.User("***")
	}
	return u.String()
}

func (c *Client) applyAuth(req *http.Request) {
	switch c.authMode {
	case "bearer":
		req.Header.Set("Authorization", "Bearer "+c.token)
	case "basic":
		if c.user != "" || c.pass != "" {
			req.SetBasicAuth(c.user, c.pass)
		}
	}
}

// mapNetErr 把底层网络错误翻成 AI 看得懂的错误码。
func (c *Client) mapNetErr(err error) error {
	msg := err.Error()
	var dnsErr *net.DNSError
	var certErr *tls.CertificateVerificationError
	var unkCert x509.UnknownAuthorityError
	var hostErr x509.HostnameError

	switch {
	case errors.As(err, &certErr), errors.As(err, &unkCert), errors.As(err, &hostErr),
		strings.Contains(msg, "x509:"), strings.Contains(msg, "certificate"):
		return newErr(CodeTLSCert, "TLS 证书校验失败: "+msg,
			"若为自建服务端自签证书，可在登录时加 --insecure 跳过校验")
	case errors.As(err, &dnsErr):
		return newErr(CodeNetwork, "域名解析失败: "+dnsErr.Name,
			"检查地址拼写，或确认该主机在当前网络可访问")
	case errors.Is(err, os.ErrDeadlineExceeded) || strings.Contains(msg, "timeout") ||
		strings.Contains(msg, "i/o timeout"):
		return newErr(CodeTimeout, "请求超时: "+msg,
			"可加 --timeout 120 放宽；若目标在内网，确认已连上内网/VPN")
	case strings.Contains(msg, "connection refused"):
		return newErr(CodeNetwork, "连接被拒绝: "+msg,
			"确认服务端端口开放、地址与协议（http/https）匹配")
	default:
		return newErr(CodeNetwork, "网络请求失败: "+msg,
			"检查网络连通性与代理设置（HTTP_PROXY / HTTPS_PROXY）")
	}
}

// remoteOfRequest 把「请求 URL / URL 路径」还原成远端路径（相对服务器根）。
//
// 错误信息里的 path 字段必须是「相对工作根」的形式，跟成功输出、以及
// ls 返回的 path 用同一套坐标。否则 AI 拿到 path: "dav/team/x.md" 之后
// 直接把它当相对路径回填，请求就会变成 /team/dav/team/x.md。
//
// 入参可能是完整的 http(s) URL，也可能是已经解码的 URL 路径。
func (c *Client) remoteOfRequest(s string) string {
	if s == "" {
		return "/"
	}
	p := s
	if !strings.HasPrefix(p, "/") {
		if u, err := url.Parse(p); err == nil && u.Path != "" {
			p = u.Path // url.Parse 返回的 Path 已解码
		} else if i := strings.Index(p, "://"); i >= 0 {
			// 解析失败时手工剥掉 scheme://host
			if j := strings.Index(p[i+3:], "/"); j >= 0 {
				p = p[i+3+j:]
			} else {
				p = "/"
			}
		}
	}
	np, _ := normalizeRemote(p)
	if c.base == nil {
		return np
	}
	bp, _ := normalizeRemote(c.base.Path)
	if bp == "/" {
		return np
	}
	if np == bp {
		return "/"
	}
	if strings.HasPrefix(np, bp+"/") {
		return strings.TrimPrefix(np, bp)
	}
	return np
}

// statusErr 把 HTTP 状态码翻成带建议的错误。
func (c *Client) statusErr(method, path string, resp *http.Response) *AppError {
	display := displayPath(c.root, c.remoteOfRequest(path))
	switch resp.StatusCode {
	case 401:
		return &AppError{Code: CodeAuthFailed, Message: "认证失败 (401)",
			Hint: "用户名或密码错误；坚果云/部分网盘需使用「应用专用密码」而非登录密码", Path: display}
	case 403:
		return &AppError{Code: CodeForbidden, Message: "无权限 (403)",
			Hint: "账号对该路径没有读写权限，或服务端禁止了该操作", Path: display}
	case 404:
		return &AppError{Code: CodeNotFound, Message: "路径不存在 (404)",
			Hint: "先执行 dav ls 确认路径拼写；注意区分大小写", Path: display}
	case 405:
		return &AppError{Code: CodeNotSupported, Message: "服务端不支持该方法 (405)",
			Hint: "该 WebDAV 实现可能禁用了 " + method + "，或该地址并非 WebDAV 端点", Path: display}
	case 409:
		return &AppError{Code: CodeParentMiss, Message: "父目录不存在 (409)",
			Hint: "先用 dav mkdir 创建上级目录后重试", Path: display}
	case 400:
		return &AppError{Code: CodeNotSupported, Message: "服务端拒绝了这个请求 (400)",
			Hint: "常见原因：服务端禁用了该操作（如 Depth: infinity）、地址不是 WebDAV 端点，或路径含非法字符；可加 -v 看实际请求",
			Path: display}
	case 412:
		return &AppError{Code: CodeConflict, Message: "前置条件不满足 (412)",
			Hint: "文件已被他人修改（ETag 不匹配），请重新 ls 后重试", Path: display}
	case 413:
		return &AppError{Code: CodeTooLarge, Message: "文件过大被拒绝 (413)",
			Hint: "服务端限制了单个文件大小；拆分或压缩后再传，或改用支持大文件的服务端", Path: display}
	case 423:
		return &AppError{Code: CodeLocked, Message: "资源被锁定 (423)",
			Hint: "文件正被其他客户端编辑，稍后重试", Path: display}
	case 429:
		return &AppError{Code: CodeServerError, Message: "请求过于频繁被限流 (429)",
			Hint: "服务端限流，稍等几秒再试；批量操作时请降低并发", Path: display}
	case 507:
		return &AppError{Code: CodeQuota, Message: "存储空间不足 (507)",
			Hint: "先清理远端文件，或换一个目标目录", Path: display}
	// 3xx：写操作被重定向时不跟随（跟随会把 PUT 变成空请求），这里把
	// 跳转目标直接告诉用户——通常是 http→https 或地址少了结尾斜杠。
	case 301, 302, 303, 307, 308:
		loc := strings.TrimSpace(resp.Header.Get("Location"))
		hint := "服务端把请求重定向了；请用最终地址重新登录（dav login <最终地址> --name <同名> ...）"
		if loc != "" {
			hint = "服务端要求跳转到 " + loc + "；请用该地址重新登录（dav login <最终地址> --name <同名> ...）"
		}
		return &AppError{Code: CodeRedirect,
			Message: fmt.Sprintf("请求被重定向 (%d %s)", resp.StatusCode, method),
			Hint:    hint, Path: display}
	}
	if resp.StatusCode >= 500 {
		return &AppError{Code: CodeServerError, Message: fmt.Sprintf("服务端错误 (%d)", resp.StatusCode),
			Hint: "服务端暂时异常，稍后重试；若持续失败请检查服务端日志", Path: display}
	}
	return &AppError{Code: CodeInternal, Message: fmt.Sprintf("请求失败 (%d %s)", resp.StatusCode, method), Path: display}
}

// drain 读空并关闭响应体，保证连接可复用。
func drain(resp *http.Response) {
	if resp == nil || resp.Body == nil {
		return
	}
	io.Copy(io.Discard, io.LimitReader(resp.Body, 64*1024))
	resp.Body.Close()
}
