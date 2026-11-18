package main

import (
	"bytes"
	"encoding/xml"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// multistatus 只解析我们真正用到的字段。命名空间用 DAV: 前缀匹配，
// 这样不论服务端用什么命名空间别名（d:、ns0:、D:）都能认。
type multistatus struct {
	XMLName  xml.Name      `xml:"DAV: multistatus"`
	Response []davResponse `xml:"DAV: response"`
}

type davResponse struct {
	Href      string        `xml:"DAV: href"`
	Propstats []davPropstat `xml:"DAV: propstat"`
	Status    string        `xml:"DAV: status"`
}

type davPropstat struct {
	Status string  `xml:"DAV: status"`
	Prop   davProp `xml:"DAV: prop"`
}

type davProp struct {
	DisplayName   string     `xml:"DAV: displayname"`
	ContentLength string     `xml:"DAV: getcontentlength"`
	LastModified  string     `xml:"DAV: getlastmodified"`
	ETag          string     `xml:"DAV: getetag"`
	ContentType   string     `xml:"DAV: getcontenttype"`
	ResourceType  davResType `xml:"DAV: resourcetype"`
}

type davResType struct {
	Collection *struct{} `xml:"DAV: collection"`
}

// Entry 是输出给 AI 的单条目录项。
type Entry struct {
	Name    string `json:"name"`
	Path    string `json:"path"`
	IsDir   bool   `json:"is_dir"`
	Size    int64  `json:"size"`
	ModTime string `json:"mtime,omitempty"`
	ETag    string `json:"etag,omitempty"`
	Type    string `json:"content_type,omitempty"`
	// sizeKnown 表示服务端确实返回了 getcontentlength。
	// 有些服务端对文件不返回该属性，此时 Size 恒为 0；把它当成「真的 0 字节」
	// 会导致上传后的大小校验误报。不参与 JSON 输出。
	sizeKnown bool
}

var propfindBody = []byte(`<?xml version="1.0" encoding="utf-8"?>
<d:propfind xmlns:d="DAV:">
  <d:prop>
    <d:displayname/>
    <d:resourcetype/>
    <d:getcontentlength/>
    <d:getlastmodified/>
    <d:getetag/>
    <d:getcontenttype/>
  </d:prop>
</d:propfind>`)

// propfind 对指定路径做 Depth:1 或 0 的枚举。
// 返回结果已剔除请求路径自身（Depth:1 时服务端一定把自己也返回）。
//
// 关于结尾斜杠：PROPFIND 一个「文件」时补斜杠会被部分服务端判成 404/301，
// 而 PROPFIND 一个「目录」时不补斜杠又常被 301 到带斜杠的地址。这里先按
// 带斜杠请求，遇到 301/302/307/308/404 再退回不带斜杠重试一次——两种形态
// 各试一次，不依赖服务端的具体怪癖。
func (c *Client) propfind(remote string, depth string) ([]Entry, error) {
	var lastErr error
	for attempt, withSlash := range []bool{true, false} {
		entries, err, retryable := c.propfindOnce(remote, depth, withSlash)
		if err == nil {
			return entries, nil
		}
		lastErr = err
		if !retryable || attempt == 1 {
			break
		}
		c.logf("PROPFIND 换一种结尾斜杠形态重试（%s）", displayPath(c.root, remote))
	}
	return nil, lastErr
}

// propfindOnce 发一次 PROPFIND。retryable 表示值得换斜杠形态再试。
func (c *Client) propfindOnce(remote, depth string, withSlash bool) ([]Entry, error, bool) {
	urlStr := c.urlFor(remote)
	if withSlash && !strings.HasSuffix(urlStr, "/") {
		urlStr += "/"
	}
	req, err := http.NewRequest("PROPFIND", urlStr, bytes.NewReader(propfindBody))
	if err != nil {
		return nil, newErr(CodeInternal, err.Error(), ""), false
	}
	req.Header.Set("Depth", depth)
	req.Header.Set("Content-Type", `application/xml; charset=utf-8`)
	req.GetBody = func() (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(propfindBody)), nil
	}

	resp, err := c.do(req, true)
	if err != nil {
		return nil, err, false
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case 207, 200:
		// ok
	case 301, 302, 303, 307, 308:
		// 先按「换一种结尾斜杠」再试一次（集合地址少斜杠是最常见的 301 原因）；
		// 两种形态都被重定向，说明真的是换了地址（http→https、换了主机），
		// 这时把 Location 直接给出来，比「路径不存在」有用得多。
		loc := strings.TrimSpace(resp.Header.Get("Location"))
		drain(resp)
		hint := "两种结尾形态都被重定向；确认地址是否需要改成 https 或换主机"
		if loc != "" {
			hint = "服务端要求跳转到 " + loc + "；请用该地址重新登录（dav login " + loc + " --name <同名>）"
		}
		return nil, &AppError{Code: CodeRedirect, Message: "路径被重定向",
			Hint: hint, Path: displayPath(c.root, remote)}, true
	case 404:
		drain(resp)
		return nil, &AppError{Code: CodeNotFound, Message: "路径不存在 (404)",
			Hint: "先执行 dav ls 确认路径拼写；注意区分大小写", Path: displayPath(c.root, remote)}, true
	default:
		drain(resp)
		return nil, c.statusErr("PROPFIND", urlStr, resp), false
	}

	// 目录极大时响应可能超过上限。这里多读 1 字节来判断「是不是被截断了」，
	// 否则 XML 解析在半个标签处失败，会被误报成「该地址不是 WebDAV 端点」。
	const maxBody = 32 << 20
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return nil, newErr(CodeNetwork, "读取服务端响应失败: "+err.Error(), "网络中断，请重试"), false
	}
	if len(body) > maxBody {
		return nil, &AppError{Code: CodeTooLarge,
			Message: "目录内容过多，服务端响应超过 32MB",
			Hint:    "请对子目录分批列举（dav ls <子目录> --recursive），或用 --limit 限制条数",
			Path:    displayPath(c.root, remote)}, false
	}

	entries, err := parseMultistatus(body, c, remote, depth)
	if err != nil {
		return nil, err, false
	}
	// 有些服务端（如 wsgidav）对不存在的资源返回 207 空体而非 404，
	// 这里靠「连自身都没返回」判定为不存在，避免误报成功。
	if depth == "0" && len(entries) == 0 {
		return nil, &AppError{Code: CodeNotFound, Message: "资源不存在",
			Hint: "先执行 dav ls 查看该目录下有哪些文件", Path: displayPath(c.root, remote)}, false
	}
	return entries, nil, false
}

// maxDeepEntries 是递归列举的硬上限，防止用错方向把内存打满。
// 达到上限时结果不完整，调用方必须如实告知用户。
const maxDeepEntries = 200000

// propfindDeep 递归列出全部层级。
// 优先用 Depth: infinity——一次请求拿完，快；但不少服务端为了防滥用禁用了它
// （返回 403/400/501），这时退回逐层 BFS，宁可慢也不报错。
// 第二个返回值表示是否走了 BFS 兜底，便于在输出里说明。
func (c *Client) propfindDeep(remote string) ([]Entry, bool, error) {
	entries, err := c.propfind(remote, "infinity")
	if err == nil {
		return entries, false, nil
	}
	ae := toApp(err)
	switch ae.Code {
	case CodeForbidden, CodeNotSupported, CodeServerError, CodeInternal, CodeParentMiss:
		// 换 BFS
	default:
		return nil, false, err
	}

	c.logf("服务端不支持 Depth: infinity，改用逐层遍历")
	out := make([]Entry, 0, 64)
	queue := []string{remote}
	visited := map[string]bool{}
	const maxEntries = maxDeepEntries
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		if visited[cur] {
			continue
		}
		visited[cur] = true
		kids, kerr := c.propfind(cur, "1")
		if kerr != nil {
			if cur == remote {
				return nil, true, kerr
			}
			c.logf("跳过不可读目录: %s", displayPath(c.root, cur))
			continue
		}
		for _, k := range kids {
			out = append(out, k)
			if k.IsDir {
				queue = append(queue, k.Path)
			}
		}
		if len(out) >= maxEntries {
			return out, true, nil
		}
	}
	return out, true, nil
}

// stat 用 PROPFIND Depth:0 取单个资源元信息，比 HEAD 更通用
// （很多 WebDAV 实现对目录不响应 HEAD）。
func (c *Client) stat(remote string) (*Entry, bool, error) {
	entries, err := c.propfind(remote, "0")
	if err != nil {
		if toApp(err).Code == CodeNotFound {
			return nil, false, nil
		}
		return nil, false, err
	}
	if len(entries) == 0 {
		return nil, false, nil
	}
	e := entries[0]
	e.Path = remote
	e.Name = baseName(remote, e.IsDir)
	return &e, true, nil
}

// exists 判断是否存在。
func (c *Client) exists(remote string) (bool, error) {
	entries, err := c.propfind(remote, "0")
	if err != nil {
		if toApp(err).Code == CodeNotFound {
			return false, nil
		}
		return false, err
	}
	return len(entries) > 0, nil
}

// parseMultistatus 解析 207 响应，跳过非 2xx 的 propstat，并把 href 还原成相对 base 的路径。
func parseMultistatus(body []byte, c *Client, requested, depth string) ([]Entry, error) {
	var ms multistatus
	dec := xml.NewDecoder(bytes.NewReader(body))
	dec.CharsetReader = func(charset string, input io.Reader) (io.Reader, error) {
		// 服务端偶尔返回非 utf-8 声明，直接按 utf-8 处理，避免整体解析失败
		return input, nil
	}
	if err := dec.Decode(&ms); err != nil {
		// 有些实现返回的是空体或纯 HTML，给出可诊断的信息
		head := strings.TrimSpace(string(body))
		if len(head) > 200 {
			head = head[:200]
		}
		return nil, newErr(CodeNotSupported, "无法解析 PROPFIND 响应: "+err.Error(),
			"该地址可能不是 WebDAV 端点（返回了非 207 内容）。响应开头: "+head)
	}

	reqNorm, _ := normalizeRemote(requested)
	out := make([]Entry, 0, len(ms.Response))
	for _, r := range ms.Response {
		if strings.TrimSpace(r.Href) == "" {
			continue
		}
		// 直接把原始 href 交给 hrefToRemote：解码只在那里做一次。
		np, _ := normalizeRemote(c.hrefToRemote(r.Href))
		// 服务端返回的 href 理应都在本次请求的路径之下。若不在，说明它回了
		// 别处的资源（异常实现或恶意响应）。这种条目一律丢弃：否则
		// `ls --recursive` 会把工作根之外的东西列出来，甚至被 BFS 继续下钻。
		if depth != "0" && !withinBase(reqNorm, np) {
			continue
		}
		// Depth:0 时服务端只返回自身，必须保留；Depth:1/infinity 时剔除自身。
		if np == reqNorm && depth != "0" {
			continue
		}
		e, ok := buildEntry(r.Propstats, np)
		if !ok {
			continue // 该资源的属性全不可读（例如无权访问），跳过
		}
		out = append(out, e)
	}
	return out, nil
}

// buildEntry 从 propstat 组装条目；所有 propstat 都不是 200 时返回 false。
func buildEntry(propstats []davPropstat, np string) (Entry, bool) {
	var prop davProp
	ok := false
	for _, ps := range propstats {
		if strings.Contains(ps.Status, " 200") {
			prop = ps.Prop
			ok = true
			break
		}
	}
	if !ok {
		return Entry{}, false
	}

	e := Entry{
		Path:  np,
		IsDir: prop.ResourceType.Collection != nil,
		ETag:  strings.Trim(prop.ETag, `"`),
		Type:  prop.ContentType,
	}
	e.Name = baseName(np, e.IsDir)
	// displayname 偶尔比 href 更准；多数服务端直接回显百分号编码，这种不采用。
	if dn := strings.TrimSpace(prop.DisplayName); dn != "" && !e.IsDir {
		decodedDN := dn
		if d, err := url.PathUnescape(dn); err == nil {
			decodedDN = d
		}
		if decodedDN != e.Name && !strings.Contains(dn, "%") {
			e.Name = dn
		}
	}
	if prop.ContentLength != "" {
		if n, err := strconv.ParseInt(prop.ContentLength, 10, 64); err == nil {
			e.Size = n
			e.sizeKnown = true
		}
	}
	if prop.LastModified != "" {
		if t, err := http.ParseTime(prop.LastModified); err == nil {
			e.ModTime = t.UTC().Format(time.RFC3339)
		}
	}
	if e.IsDir {
		e.Type = "inode/directory"
	}
	return e, true
}

// hrefToRemote 把服务器给的 href 转成「规范化远端绝对路径」。
// 服务器可能返回：绝对路径 /dav/a/b、带主机 http://h/dav/a/b、或相对编码。
// 注意：这里不能改 c.base（并发调用下是数据竞争，且会让后续请求带上副作用）。
//
// 这是**唯一**解码百分号编码的地方：入参是服务端原样给的 href。
// 调用方不要再自己 unescape 一遍——解两次会把文件名里字面存在的 %20
// 解成空格，于是 ls 报的名字与服务器上的真名不一致，get 必然 404。
func (c *Client) hrefToRemote(p string) string {
	unesc := unescapeHref(p)
	if i := strings.Index(unesc, "://"); i >= 0 {
		// 去掉 scheme://host 前缀
		rest := unesc[i+3:]
		if j := strings.Index(rest, "/"); j >= 0 {
			unesc = rest[j:]
		} else {
			unesc = "/"
		}
	}
	unesc, _ = normalizeRemote(unesc)
	bp, _ := normalizeRemote(c.base.Path)
	if bp == "/" {
		return unesc
	}
	// 必须在段边界上判断，否则 /dav2/x 会被 /dav 误判为子路径
	if unesc == bp {
		return "/"
	}
	if strings.HasPrefix(unesc, bp+"/") {
		return strings.TrimPrefix(unesc, bp)
	}
	return unesc
}

// baseName 取路径最后一段。传入的路径已规范化（不带结尾斜杠），
// 所以目录与文件取法一致，不需要特殊分支。
func baseName(p string, isDir bool) string {
	_ = isDir
	s := strings.Trim(p, "/")
	if s == "" {
		return "/"
	}
	segs := strings.Split(s, "/")
	return segs[len(segs)-1]
}

// mkcol 创建单层集合。返回 (已创建, 错误)。409/405 需要上层调用处理。
func (c *Client) mkcol(remote string) (bool, error) {
	u := c.dirURL(remote)
	req, err := http.NewRequest("MKCOL", u, nil)
	if err != nil {
		return false, newErr(CodeInternal, err.Error(), "")
	}
	resp, err := c.do(req, true)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case 201, 200, 204:
		return true, nil
	case 405:
		// 405 = 已存在，不算错误
		drain(resp)
		return false, nil
	case 409:
		drain(resp)
		return false, &AppError{Code: CodeParentMiss, Message: "父目录不存在或不是目录",
			Hint: "若上级路径其实是个文件，请先改名或改用其他路径",
			Path: displayPath(c.root, remote)}
	default:
		drain(resp)
		return false, c.statusErr("MKCOL", u, resp)
	}
}

// mkdirAll 逐层创建目录，已存在的层自动跳过。
func (c *Client) mkdirAll(remote string) ([]string, error) {
	norm, _ := normalizeRemote(remote)
	if norm == "/" {
		return nil, nil
	}
	segs := strings.Split(strings.Trim(norm, "/"), "/")
	created := []string{}
	cur := ""
	for _, s := range segs {
		cur += "/" + s
		ok, err := c.mkcol(cur)
		if err != nil {
			return created, err
		}
		if ok {
			created = append(created, cur)
		}
	}
	return created, nil
}

// delete 删除资源。集合需要 Depth:infinity 才能递归删（部分服务端默认即递归）。
func (c *Client) delete(remote string, recursive bool) error {
	u := c.urlFor(remote)
	req, err := http.NewRequest("DELETE", u, nil)
	if err != nil {
		return newErr(CodeInternal, err.Error(), "")
	}
	if recursive {
		req.Header.Set("Depth", "infinity")
	}
	resp, err := c.do(req, true)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case 200, 202, 204:
		drain(resp)
		return nil
	case 404:
		drain(resp)
		return &AppError{Code: CodeNotFound, Message: "要删除的路径不存在", Path: displayPath(c.root, remote)}
	}
	drain(resp)
	return c.statusErr("DELETE", u, resp)
}

// missingLayers 返回该目录路径中尚不存在的层级（由浅到深）。
// 用于上传前的 --dry-run：只报告会创建什么，不改动服务端。
func (c *Client) missingLayers(dir string) []string {
	norm, _ := normalizeRemote(dir)
	if norm == "/" {
		return nil
	}
	var out []string
	cur := ""
	for _, s := range strings.Split(strings.Trim(norm, "/"), "/") {
		cur += "/" + s
		if _, exist, err := c.stat(cur); err == nil && !exist {
			out = append(out, cur)
		}
	}
	return out
}

// countChildren 统计目录下的直接子项数量，避免 AI 误删非空目录。
func (c *Client) countChildren(remote string) (int, error) {
	entries, err := c.propfind(remote, "1")
	if err != nil {
		return 0, err
	}
	return len(entries), nil
}
