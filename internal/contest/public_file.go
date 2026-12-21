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

func (c *Client) publicFile(ctx context.Context, meta map[string]any, limit int) ([]byte, error) {
	return c.fetchFile(ctx, meta, limit, fileNetwork{proxy: http.ProxyFromEnvironment, lookup: net.DefaultResolver.LookupNetIP, dial: (&net.Dialer{Timeout: 10 * time.Second}).DialContext})
}

func (c *Client) fetchFile(ctx context.Context, meta map[string]any, limit int, network fileNetwork) ([]byte, error) {
	if limit <= 0 {
		return nil, errors.New("附件大小超过限制")
	}
	denied := errors.New("附件须为公开 HTTPS 文件")
	raw, _ := meta["download_url"].(string)
	if meta["requires_auth"] != false || raw == "" || strings.Contains(raw, "#") {
		return nil, denied
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Opaque != "" || u.Path == "" ||
		strings.ContainsAny(u.Path, "\\;\r\n\x00") || strings.ContainsAny(u.Host, "*%") || strings.HasSuffix(u.Host, ":") {
		return nil, denied
	}
	if p := u.Port(); p != "" {
		port, e := strconv.ParseUint(p, 10, 16)
		if e != nil || port == 0 {
			return nil, denied
		}
	}
	c.mu.Lock()
	closed, sid := c.closed, c.sid
	c.mu.Unlock()
	if closed {
		return nil, errors.New("MCP client closed")
	}
	// Inspect the raw and decoded query without re-encoding the signed URL.
	decoded, err := url.QueryUnescape(u.RawQuery)
	if err != nil {
		return nil, denied
	}
	for _, secret := range []string{c.token, sid} {
		if secret != "" && (strings.Contains(raw, secret) || strings.Contains(u.Path, secret) || strings.Contains(decoded, secret)) {
			return nil, denied
		}
	}

	// Separate GET without redirects, a cookie jar, HTTP credentials,
	// client certificates or the MCP transport's session headers.
	transport := &http.Transport{DialContext: network.dialPublic, DisableKeepAlives: true, DisableCompression: true, TLSHandshakeTimeout: 10 * time.Second, ResponseHeaderTimeout: 20 * time.Second}
	if c.http != nil {
		if base, ok := c.http.Transport.(*http.Transport); ok && base.TLSClientConfig != nil {
			transport.TLSClientConfig = &tls.Config{RootCAs: base.TLSClientConfig.RootCAs}
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 75*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil {
		return nil, denied
	}
	// Use the same system proxy policy as the MCP client (including NO_PROXY).
	// CONNECT must target a vetted IP, while Host and TLS keep the CDN name.
	route := "直连"
	if network.proxy != nil {
		proxy, e := network.proxy(req)
		if e != nil {
			return nil, errors.New("系统代理配置无效")
		}
		if proxy != nil {
			route = "系统代理"
			ips, e := network.resolvePublic(ctx, u.Hostname())
			if e != nil {
				return nil, e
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
	if err != nil || len(data) == 0 || len(data) > limit || res.ContentLength >= 0 && int64(len(data)) != res.ContentLength {
		return nil, errors.New("附件为空、超限或内容不完整")
	}
	media, _, _ := strings.Cut(res.Header.Get("Content-Type"), ";")
	prefix := bytes.TrimSpace(bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf}))
	if strings.EqualFold(strings.TrimSpace(media), "text/html") || strings.EqualFold(strings.TrimSpace(media), "application/xhtml+xml") || strings.HasPrefix(http.DetectContentType(prefix), "text/html") {
		return nil, errors.New("附件响应为 HTML 页面")
	}
	return data, nil
}
