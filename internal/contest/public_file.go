package contest

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

// IsGlobalUnicast also accepts private, documentation and benchmark
// networks. Exclude special-use ranges even for IPv4-mapped IPv6 answers.
var specialFileNetworks = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("168.63.129.16/32"), // Azure host services
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("2001::/23"),
	netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("2002::/16"),
	netip.MustParsePrefix("3fff::/20"),
}
var publicIPv6 = netip.MustParsePrefix("2000::/3")

func publicFileAddress(ip netip.Addr) bool {
	if ip.Zone() != "" {
		return false
	}
	ip = ip.Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.Is6() && !publicIPv6.Contains(ip) {
		return false
	}
	for _, block := range specialFileNetworks {
		if block.Contains(ip) {
			return false
		}
	}
	return true
}

type fileNetwork struct {
	proxy  func(*http.Request) (*url.URL, error)
	lookup func(context.Context, string, string) ([]netip.Addr, error)
	dial   func(context.Context, string, string) (net.Conn, error)
}

var errFileAddress = errors.New("附件地址不可用或非公网地址")
var errFileDNS = errors.New("附件域名解析失败")

func (n fileNetwork) resolvePublic(ctx context.Context, host string) ([]netip.Addr, error) {
	var err error
	var ips []netip.Addr
	if literal, e := netip.ParseAddr(host); e == nil {
		ips = []netip.Addr{literal}
	} else {
		name := strings.TrimSuffix(strings.ToLower(host), ".")
		if !strings.Contains(name, ".") || strings.HasSuffix(name, ".invalid") || strings.HasSuffix(name, ".localhost") || strings.HasSuffix(name, ".local") {
			return nil, errFileAddress
		}
		ips, err = n.lookup(ctx, "ip", host)
		if err != nil || len(ips) == 0 {
			return nil, errFileDNS
		}
	}
	for _, ip := range ips {
		if !publicFileAddress(ip) {
			return nil, errFileAddress
		}
	}
	return ips, nil
}

// Pass only previously checked numeric addresses to the socket dialer.
func (n fileNetwork) dialPublic(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, errFileAddress
	}
	ips, err := n.resolvePublic(ctx, host)
	if err != nil {
		return nil, err
	}
	for _, ip := range ips {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		conn, e := n.dial(ctx, network, net.JoinHostPort(ip.Unmap().String(), port))
		if e == nil {
			return conn, nil
		}
	}
	return nil, errors.New("附件连接失败")
}

func systemNetwork() fileNetwork {
	return fileNetwork{proxy: http.ProxyFromEnvironment, lookup: net.DefaultResolver.LookupNetIP, dial: (&net.Dialer{Timeout: 10 * time.Second}).DialContext}
}

// FetchPublicFile downloads an explicitly registered public HTTPS file without
// forwarding MCP credentials or session headers.
func (c *Client) FetchPublicFile(ctx context.Context, raw string, limit int) ([]byte, error) {
	meta := map[string]any{"download_url": raw, "requires_auth": false}
	var last error
	for attempt := 0; attempt < 2; attempt++ {
		data, err := c.fetchFile(ctx, meta, limit, systemNetwork())
		if err == nil {
			return data, nil
		}
		last = err
		if ctx.Err() != nil || !strings.Contains(err.Error(), "超时") && !strings.Contains(err.Error(), "连接失败") {
			return nil, err
		}
	}
	return nil, last
}

type PublicDownloadResult struct {
	Offset   int64
	Total    int64
	Complete bool
}

func parseContentRange(raw string) (start, end, total int64, err error) {
	raw = strings.TrimSpace(raw)
	if !strings.HasPrefix(strings.ToLower(raw), "bytes ") {
		return 0, 0, 0, errors.New("invalid Content-Range")
	}
	raw = strings.TrimSpace(raw[len("bytes "):])
	rangePart, totalPart, ok := strings.Cut(raw, "/")
	if !ok || totalPart == "" {
		return 0, 0, 0, errors.New("invalid Content-Range")
	}
	if totalPart == "*" {
		total = -1
	} else {
		total, err = strconv.ParseInt(totalPart, 10, 64)
		if err != nil || total < 0 {
			return 0, 0, 0, errors.New("invalid Content-Range total")
		}
	}
	if rangePart == "*" {
		return -1, -1, total, nil
	}
	left, right, ok := strings.Cut(rangePart, "-")
	if !ok {
		return 0, 0, 0, errors.New("invalid Content-Range bounds")
	}
	start, err = strconv.ParseInt(left, 10, 64)
	if err != nil || start < 0 {
		return 0, 0, 0, errors.New("invalid Content-Range start")
	}
	end, err = strconv.ParseInt(right, 10, 64)
	if err != nil || end < start || total >= 0 && end >= total {
		return 0, 0, 0, errors.New("invalid Content-Range end")
	}
	return start, end, total, nil
}

// Only append bytes when a strong entity tag binds the partial file to the
// response. A URL (including a signed URL) need not identify immutable data.
func strongETag(tag string) bool {
	if len(tag) < 2 || tag[0] != '"' || tag[len(tag)-1] != '"' {
		return false
	}
	for _, b := range []byte(tag[1 : len(tag)-1]) {
		if b <= ' ' || b == '"' || b == 127 {
			return false
		}
	}
	return true
}

// DownloadPublicFile performs one transfer. Retry from zero if the origin
// cannot validate a previous prefix. Only connect, header and idle limits apply.
func (c *Client) DownloadPublicFile(ctx context.Context, rawURL, target string, progress func(offset, total int64)) (PublicDownloadResult, error) {
	return c.downloadPublicFile(ctx, rawURL, target, systemNetwork(), progress)
}

func (c *Client) downloadPublicFile(ctx context.Context, rawURL, target string, network fileNetwork, progress func(offset, total int64)) (PublicDownloadResult, error) {
	_, raw, err := c.validatePublicFile(map[string]any{"download_url": rawURL, "requires_auth": false})
	if err != nil {
		return PublicDownloadResult{}, err
	}
	var offset int64
	tagPath := target + ".etag"
	var tag string
	if st, statErr := os.Lstat(target); statErr == nil {
		if !st.Mode().IsRegular() {
			return PublicDownloadResult{}, errors.New("下载暂存路径不是普通文件")
		}
		if saved, err := os.ReadFile(tagPath); err == nil && strongETag(string(saved)) {
			offset, tag = st.Size(), string(saved)
		}
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return PublicDownloadResult{}, statErr
	}
	attemptCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	idle := time.AfterFunc(60*time.Second, cancel)
	defer idle.Stop()
	req, err := http.NewRequestWithContext(attemptCtx, http.MethodGet, raw, nil)
	if err != nil {
		return PublicDownloadResult{}, errors.New("附件地址无效")
	}
	if offset > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", offset))
		req.Header.Set("If-Range", tag)
	}
	transport, route, err := network.transport(req, c.http)
	if err != nil {
		return PublicDownloadResult{}, err
	}
	res, err := transport.RoundTrip(req)
	idle.Stop()
	if err != nil {
		if ctx.Err() != nil {
			return PublicDownloadResult{}, ctx.Err()
		}
		var timeout net.Error
		if attemptCtx.Err() != nil || errors.As(err, &timeout) && timeout.Timeout() {
			return PublicDownloadResult{}, fmt.Errorf("附件连接或响应超时（%s）", route)
		}
		return PublicDownloadResult{}, fmt.Errorf("附件连接失败（%s）", route)
	}
	defer res.Body.Close()
	if ce := res.Header.Get("Content-Encoding"); ce != "" && !strings.EqualFold(ce, "identity") {
		return PublicDownloadResult{}, errors.New("不支持的附件内容编码")
	}
	responseTag := res.Header.Get("ETag")
	if res.StatusCode == http.StatusRequestedRangeNotSatisfiable && offset > 0 {
		_, _, total, parseErr := parseContentRange(res.Header.Get("Content-Range"))
		_ = os.Remove(tagPath)
		if parseErr == nil && total == offset && responseTag == tag {
			return PublicDownloadResult{Offset: offset, Total: total, Complete: true}, nil
		}
		return PublicDownloadResult{}, errors.New("附件续传范围无效（HTTP 416）")
	}
	flags := os.O_CREATE | os.O_WRONLY
	expected := res.ContentLength
	switch res.StatusCode {
	case http.StatusPartialContent:
		if offset <= 0 {
			return PublicDownloadResult{}, errors.New("附件服务返回了意外的部分内容")
		}
		start, end, total, parseErr := parseContentRange(res.Header.Get("Content-Range"))
		if parseErr != nil || start != offset || end+1 != total || responseTag != tag {
			_ = os.Remove(tagPath)
			return PublicDownloadResult{}, errors.New("附件续传范围与服务端不一致")
		}
		expected = total
	case http.StatusOK:
		// The origin ignored Range and is sending the entire file. Replace any
		// prior partial bytes rather than appending a duplicate prefix.
		offset = 0
		if err := os.Remove(tagPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return PublicDownloadResult{}, err
		}
		flags |= os.O_TRUNC
	default:
		return PublicDownloadResult{}, fmt.Errorf("附件下载失败（HTTP %d）", res.StatusCode)
	}
	dst, err := os.OpenFile(target, flags, 0600)
	if err != nil {
		return PublicDownloadResult{}, err
	}
	if offset == 0 && strongETag(responseTag) {
		if err := os.WriteFile(tagPath, []byte(responseTag), 0600); err != nil {
			dst.Close()
			return PublicDownloadResult{}, err
		}
	}
	if _, err = dst.Seek(offset, io.SeekStart); err != nil {
		dst.Close()
		return PublicDownloadResult{}, err
	}
	ok := false
	defer func() {
		if !ok {
			_ = dst.Close()
		}
	}()
	if progress != nil {
		progress(offset, expected)
	}
	var head [512]byte
	headN := 0
	htmlChecked := offset > 0
	buf := make([]byte, 1<<20)
	for {
		idle.Reset(60 * time.Second)
		n, readErr := res.Body.Read(buf)
		idle.Stop()
		if n > 0 {
			if !htmlChecked {
				need := len(head) - headN
				if need > n {
					need = n
				}
				if need > 0 {
					copy(head[headN:], buf[:need])
					headN += need
				}
				if headN >= 512 || headN >= 64 {
					media, _, _ := strings.Cut(res.Header.Get("Content-Type"), ";")
					prefix := bytes.TrimSpace(bytes.TrimPrefix(head[:headN], []byte{0xef, 0xbb, 0xbf}))
					if strings.EqualFold(strings.TrimSpace(media), "text/html") || strings.EqualFold(strings.TrimSpace(media), "application/xhtml+xml") || strings.HasPrefix(http.DetectContentType(prefix), "text/html") {
						_ = os.Remove(target)
						return PublicDownloadResult{}, errors.New("附件响应为 HTML 页面")
					}
					htmlChecked = true
				}
			}
			if _, writeErr := dst.Write(buf[:n]); writeErr != nil {
				return PublicDownloadResult{}, writeErr
			}
			offset += int64(n)
			if progress != nil {
				progress(offset, expected)
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				break
			}
			if ctx.Err() != nil {
				return PublicDownloadResult{}, ctx.Err()
			}
			if attemptCtx.Err() != nil {
				return PublicDownloadResult{}, fmt.Errorf("附件传输空闲超时（%s）", route)
			}
			return PublicDownloadResult{}, fmt.Errorf("附件传输中断：已保存 %d 字节（%s）", offset, route)
		}
	}
	if err = dst.Sync(); err != nil {
		return PublicDownloadResult{}, err
	}
	if err = dst.Close(); err != nil {
		return PublicDownloadResult{}, err
	}
	ok = true
	if offset == 0 {
		_ = os.Remove(target)
		return PublicDownloadResult{}, errors.New("附件服务返回了空文件")
	}
	if expected >= 0 && offset != expected {
		return PublicDownloadResult{}, fmt.Errorf("附件传输中断：收到 %d / %d 字节（%s）", offset, expected, route)
	}
	_ = os.Remove(tagPath)
	return PublicDownloadResult{Offset: offset, Total: offset, Complete: true}, nil
}

// PublicTransport enforces the same public HTTPS destination and proxy
// policy for OAuth. Do not mutate a caller's URL while pinning the address.
func PublicTransport() http.RoundTripper { return publicTransport{systemNetwork()} }

type publicTransport struct{ network fileNetwork }

func (t publicTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	req := request.Clone(request.Context())
	transport, _, err := t.network.transport(req, nil)
	if err != nil {
		if request.Body != nil {
			request.Body.Close()
		}
		return nil, err
	}
	return transport.RoundTrip(req)
}

func (c *Client) fetchFile(ctx context.Context, meta map[string]any, limit int, network fileNetwork) ([]byte, error) {
	if limit <= 0 {
		return nil, errors.New("附件大小超过限制")
	}
	_, raw, err := c.validatePublicFile(meta)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil {
		return nil, errors.New("附件地址无效")
	}
	transport, route, err := network.transport(req, c.http)
	if err != nil {
		return nil, err
	}
	res, err := transport.RoundTrip(req)
	if err != nil {
		if errors.Is(err, errFileAddress) || errors.Is(err, errFileDNS) {
			return nil, err
		}
		if errors.Is(ctx.Err(), context.Canceled) {
			return nil, ctx.Err()
		}
		var timeout net.Error
		if ctx.Err() != nil || errors.As(err, &timeout) && timeout.Timeout() {
			return nil, fmt.Errorf("附件连接或响应超时（%s）", route)
		}
		return nil, fmt.Errorf("附件连接失败（%s）", route)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("附件下载失败（HTTP %d）", res.StatusCode)
	}
	if res.Header.Get("Content-Range") != "" {
		return nil, errors.New("附件服务未返回完整文件")
	}
	if ce := res.Header.Get("Content-Encoding"); ce != "" && !strings.EqualFold(ce, "identity") {
		return nil, errors.New("不支持的附件内容编码")
	}
	limit = min(limit, 128<<20)
	if res.ContentLength > int64(limit) {
		return nil, errors.New("附件大小超过限制")
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, int64(limit)+1))
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return nil, fmt.Errorf("附件传输超时（%s）", route)
	}
	switch {
	case len(data) > limit:
		return nil, fmt.Errorf("附件超过本题剩余 %d 字节", limit)
	case res.ContentLength >= 0 && int64(len(data)) != res.ContentLength:
		return nil, fmt.Errorf("附件传输中断：收到 %d / %d 字节（%s）", len(data), res.ContentLength, route)
	case err != nil:
		return nil, fmt.Errorf("附件传输中断：收到 %d 字节（%s）", len(data), route)
	case len(data) == 0:
		return nil, errors.New("附件服务返回了空文件")
	}
	media, _, _ := strings.Cut(res.Header.Get("Content-Type"), ";")
	prefix := bytes.TrimSpace(bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf}))
	if strings.EqualFold(strings.TrimSpace(media), "text/html") || strings.EqualFold(strings.TrimSpace(media), "application/xhtml+xml") || strings.HasPrefix(http.DetectContentType(prefix), "text/html") {
		return nil, errors.New("附件响应为 HTML 页面")
	}
	return data, nil
}

func (c *Client) validatePublicFile(meta map[string]any) (*url.URL, string, error) {
	denied := errors.New("附件须为公开 HTTPS 文件")
	raw, _ := meta["download_url"].(string)
	if meta["requires_auth"] != false || raw == "" || strings.Contains(raw, "#") {
		return nil, "", denied
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Opaque != "" || u.Path == "" ||
		strings.ContainsAny(u.Path, "\\;\r\n\x00") || strings.ContainsAny(u.Host, "*%") || strings.HasSuffix(u.Host, ":") {
		return nil, "", denied
	}
	if p := u.Port(); p != "" {
		port, e := strconv.ParseUint(p, 10, 16)
		if e != nil || port == 0 {
			return nil, "", denied
		}
	}
	c.mu.Lock()
	closed, sid := c.closed, c.sid
	c.mu.Unlock()
	if closed {
		return nil, "", errors.New("MCP client closed")
	}
	// Inspect the raw and decoded query without re-encoding the signed URL.
	decoded, err := url.QueryUnescape(u.RawQuery)
	if err != nil {
		return nil, "", denied
	}
	for _, secret := range []string{c.token, sid} {
		if secret != "" && (strings.Contains(raw, secret) || strings.Contains(u.Path, secret) || strings.Contains(decoded, secret)) {
			return nil, "", denied
		}
	}
	return u, raw, nil
}

func (network fileNetwork) transport(req *http.Request, client *http.Client) (*http.Transport, string, error) {
	u := *req.URL
	if u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
		return nil, "", errFileAddress
	}
	ctx := req.Context()
	// Use a dedicated transport without a cookie jar,
	// client certificates or the MCP transport's session headers.
	transport := &http.Transport{DialContext: network.dialPublic, DisableKeepAlives: true, DisableCompression: true, TLSHandshakeTimeout: 10 * time.Second, ResponseHeaderTimeout: 20 * time.Second}
	if client != nil {
		if base, ok := client.Transport.(*http.Transport); ok && base.TLSClientConfig != nil {
			transport.TLSClientConfig = &tls.Config{RootCAs: base.TLSClientConfig.RootCAs}
		}
	}
	// Use the same system proxy policy as the MCP client (including NO_PROXY).
	// CONNECT must target a vetted IP, while Host and TLS keep the CDN name.
	route := "直连"
	if network.proxy != nil {
		proxy, e := network.proxy(req)
		if e != nil {
			return nil, route, errors.New("系统代理配置无效")
		}
		if proxy != nil {
			route = "系统代理"
			ips, e := network.resolvePublic(ctx, u.Hostname())
			if e != nil {
				return nil, route, e
			}
			port := u.Port()
			if port == "" {
				port = "443"
			}
			target := ips[0]
			for _, ip := range ips {
				if ip.Unmap().Is4() {
					target = ip
					break
				}
			}
			req.Host = u.Host
			req.URL.Host = net.JoinHostPort(target.Unmap().String(), port)
			transport.Proxy = http.ProxyURL(proxy)
			transport.DialContext = network.dial
			if transport.TLSClientConfig == nil {
				transport.TLSClientConfig = &tls.Config{}
			}
			transport.TLSClientConfig.ServerName = u.Hostname()
			if proxy.Scheme == "https" {
				// The proxy and the file host have distinct TLS identities.
				proxyTLS := &tls.Dialer{NetDialer: &net.Dialer{Timeout: 10 * time.Second}, Config: &tls.Config{ServerName: proxy.Hostname()}}
				transport.DialTLSContext = proxyTLS.DialContext
			}
		}
	}
	return transport, route, nil
}
