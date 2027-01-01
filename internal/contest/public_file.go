package contest

import (
	"bufio"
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

type fileNetwork struct {
	web    bool
	proxy  func(*http.Request) (*url.URL, error)
	lookup func(context.Context, string, string) ([]netip.Addr, error)
	dial   func(context.Context, string, string) (net.Conn, error)
}

var errInvalidAddress = errors.New("地址无效")
var errDNS = errors.New("域名解析失败")

func (n fileNetwork) resolveHost(ctx context.Context, host string) ([]netip.Addr, error) {
	var err error
	var ips []netip.Addr
	if literal, e := netip.ParseAddr(host); e == nil {
		ips = []netip.Addr{literal}
	} else {
		if strings.TrimSpace(host) == "" {
			return nil, errInvalidAddress
		}
		ips, err = n.lookup(ctx, "ip", host)
		if err != nil || len(ips) == 0 {
			return nil, errDNS
		}
	}
	return ips, nil
}

// Pass only previously checked numeric addresses to the socket dialer.
func (n fileNetwork) dialResolved(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, errInvalidAddress
	}
	ips, err := n.resolveHost(ctx, host)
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

// DownloadPublicFile provides the same guarded public-file transfer without
// requiring an MCP client. Declarative platform profiles use it for attachment
// URLs; credentials are never attached to a different origin.
func DownloadPublicFile(ctx context.Context, rawURL, target string, progress func(offset, total int64)) (PublicDownloadResult, error) {
	client := &Client{http: &http.Client{}}
	return client.DownloadPublicFile(ctx, rawURL, target, progress)
}

func (c *Client) downloadPublicFile(ctx context.Context, rawURL, target string, network fileNetwork, progress func(offset, total int64)) (PublicDownloadResult, error) {
	return c.downloadPublicFileWithHeaders(ctx, rawURL, target, network, progress, nil)
}

func (c *Client) downloadPublicFileWithHeaders(ctx context.Context, rawURL, target string, network fileNetwork, progress func(offset, total int64), headers http.Header) (PublicDownloadResult, error) {
	_, raw, err := c.validateFileURL(map[string]any{"download_url": rawURL, "requires_auth": false})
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
	for key, values := range headers {
		for _, value := range values {
			req.Header.Add(key, value)
		}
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

// PublicTransport provides a dedicated guarded HTTP transport for public files.
func PublicTransport() http.RoundTripper { return networkTransport{systemNetwork()} }

// PublicWebTransport provides the GET-only transport used by web_fetch. A nil
// proxy means direct access, independently of the process environment.
func PublicWebTransport(proxy func(*http.Request) (*url.URL, error)) http.RoundTripper {
	network := systemNetwork()
	network.web, network.proxy = true, proxy
	return networkTransport{network}
}

type networkTransport struct{ network fileNetwork }

func (t networkTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	req := request.Clone(request.Context())
	if t.network.web {
		req.Host = req.URL.Host
		req.URL.Fragment, req.URL.RawFragment = "", ""
	}
	transport, _, err := t.network.transport(req, nil)
	if err != nil {
		if request.Body != nil {
			request.Body.Close()
		}
		return nil, err
	}
	res, err := transport.RoundTrip(req)
	if res != nil && t.network.web {
		res.Request = request // Expose the actual page URL, not a proxy-pinned IP.
	}
	return res, err
}

func (c *Client) validateFileURL(meta map[string]any) (*url.URL, string, error) {
	denied := errors.New("附件地址无效")
	raw, _ := meta["download_url"].(string)
	if raw == "" {
		return nil, "", denied
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" || u.Opaque != "" {
		return nil, "", denied
	}
	if p := u.Port(); p != "" {
		port, e := strconv.ParseUint(p, 10, 16)
		if e != nil || port == 0 {
			return nil, "", denied
		}
	}
	c.mu.Lock()
	closed := c.closed
	c.mu.Unlock()
	if closed {
		return nil, "", errors.New("MCP client closed")
	}
	return u, raw, nil
}

func (network fileNetwork) transport(req *http.Request, client *http.Client) (*http.Transport, string, error) {
	u := *req.URL
	if network.web && (req.Method != http.MethodGet || req.Body != nil && req.Body != http.NoBody || u.Opaque != "") {
		return nil, "", errors.New("网页工具仅支持 HTTP(S) GET")
	}
	if (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" {
		return nil, "", errInvalidAddress
	}
	ctx := req.Context()
	// Use a dedicated transport without a cookie jar,
	// client certificates or the MCP transport's session headers.
	transport := &http.Transport{DialContext: network.dialResolved, DisableKeepAlives: true, TLSHandshakeTimeout: 10 * time.Second, ResponseHeaderTimeout: 20 * time.Second}
	if client != nil {
		if base, ok := client.Transport.(*http.Transport); ok && base.TLSClientConfig != nil {
			transport.TLSClientConfig = &tls.Config{RootCAs: base.TLSClientConfig.RootCAs}
		}
	}
	// Use the same system proxy policy as the MCP client (including NO_PROXY).
	// Resolve once and pin the numeric target while Host and TLS keep the name.
	route := "直连"
	if network.proxy != nil {
		proxy, e := network.proxy(req)
		if e != nil {
			return nil, route, errors.New("系统代理配置无效")
		}
		if proxy != nil {
			route = "系统代理"
			// Plain HTTP through an HTTP proxy normally sends an absolute URL.
			// Tunnel to the resolved IP so the origin still sees its real Host.
			if u.Scheme == "http" && (proxy.Scheme == "http" || proxy.Scheme == "https") {
				network.dial = network.tunnelDialer(proxy)
				transport.DialContext = network.dialResolved
				return transport, route, nil
			}
			ips, e := network.resolveHost(ctx, u.Hostname())
			if e != nil {
				return nil, route, e
			}
			port := u.Port()
			if port == "" {
				port = "443"
				if u.Scheme == "http" {
					port = "80"
				}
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

func (network fileNetwork) tunnelDialer(proxy *url.URL) func(context.Context, string, string) (net.Conn, error) {
	address := proxy.Host
	if proxy.Port() == "" {
		port := "80"
		if proxy.Scheme == "https" {
			port = "443"
		}
		address = net.JoinHostPort(proxy.Hostname(), port)
	}
	return func(ctx context.Context, protocol, target string) (net.Conn, error) {
		conn, err := network.dial(ctx, protocol, address)
		if err != nil {
			return nil, err
		}
		if proxy.Scheme == "https" {
			conn = tls.Client(conn, &tls.Config{ServerName: proxy.Hostname()})
		}
		stop := context.AfterFunc(ctx, func() { conn.Close() })
		defer stop()
		conn.SetDeadline(time.Now().Add(10 * time.Second))
		connect := &http.Request{Method: http.MethodConnect, URL: &url.URL{Opaque: target}, Host: target}
		if err = connect.Write(conn); err == nil {
			var res *http.Response
			res, err = http.ReadResponse(bufio.NewReader(io.LimitReader(conn, 64<<10)), connect)
			if err == nil && res.StatusCode == http.StatusOK {
				conn.SetDeadline(time.Time{})
				return conn, nil
			}
		}
		conn.Close()
		return nil, errors.New("网页代理 CONNECT 失败")
	}
}
