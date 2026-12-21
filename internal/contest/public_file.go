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
	lookup func(context.Context, string, string) ([]netip.Addr, error)
	dial   func(context.Context, string, string) (net.Conn, error)
}

// Resolve inside DialContext, not during URL validation. Never give the
// original hostname to the socket dialer, even during fallback to another IP.
func (n fileNetwork) dialPublic(ctx context.Context, network, address string) (net.Conn, error) {
	denied := errors.New("附件地址不可用或非公网地址")
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, denied
	}
	var ips []netip.Addr
	if literal, e := netip.ParseAddr(host); e == nil {
		ips = []netip.Addr{literal}
	} else {
		name := strings.TrimSuffix(strings.ToLower(host), ".")
		if !strings.Contains(name, ".") || strings.HasSuffix(name, ".invalid") || strings.HasSuffix(name, ".localhost") || strings.HasSuffix(name, ".local") {
			return nil, denied
		}
		ips, err = n.lookup(ctx, "ip", host)
		if err != nil || len(ips) == 0 {
			return nil, denied
		}
	}
	for _, ip := range ips {
		if !publicFileAddress(ip) {
			return nil, denied
		}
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
	return nil, denied
}

func (c *Client) publicFile(ctx context.Context, meta map[string]any, limit int) ([]byte, error) {
	return c.fetchFile(ctx, meta, limit, fileNetwork{lookup: net.DefaultResolver.LookupNetIP, dial: (&net.Dialer{Timeout: 10 * time.Second}).DialContext})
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

	// Direct GET without proxies, redirects, a cookie jar, HTTP credentials,
	// client certificates or the MCP transport's session headers.
	transport := &http.Transport{DialContext: network.dialPublic, DisableKeepAlives: true, DisableCompression: true}
	if c.http != nil {
		if base, ok := c.http.Transport.(*http.Transport); ok && base.TLSClientConfig != nil {
			transport.TLSClientConfig = &tls.Config{RootCAs: base.TLSClientConfig.RootCAs}
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil {
		return nil, denied
	}
	res, err := transport.RoundTrip(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New("无法获取公开附件")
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
