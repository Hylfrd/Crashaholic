package contest

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// A file origin is an authority only; paths, wildcards and implicit
// credentials are not configuration for an entire download host.
func ValidFileOrigin(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Path == "" && validPublicURL(u) && !strings.Contains(raw, "#")
}

func validPublicURL(u *url.URL) bool {
	if u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Opaque != "" ||
		u.RawQuery != "" || u.ForceQuery || u.Fragment != "" ||
		strings.ContainsAny(u.Host, "*%") || strings.HasSuffix(u.Host, ":") {
		return false
	}
	if p := u.Port(); p != "" {
		n, err := strconv.ParseUint(p, 10, 16)
		if err != nil || n == 0 {
			return false
		}
	}
	return true
}

func sameFileOrigin(a, b *url.URL) bool {
	port := func(u *url.URL) string {
		if u.Port() == "" {
			return "443"
		}
		return u.Port()
	}
	return strings.EqualFold(a.Hostname(), b.Hostname()) && port(a) == port(b)
}

// Download only an explicitly public file. Never reuse the authenticated
// RPC client's request builder, cookie jar, redirect policy or transport.
func (c *Client) publicFile(ctx context.Context, meta map[string]any, limit int) ([]byte, error) {
	if limit <= 0 {
		return nil, errors.New("附件大小超过限制")
	}
	denied := errors.New("附件须为允许来源的公开 HTTPS 文件")
	raw, _ := meta["download_url"].(string)
	if meta["requires_auth"] != false || raw == "" || strings.Contains(raw, "#") {
		return nil, denied
	}
	endpoint, err := url.Parse(c.cfg.URL)
	if err != nil || endpoint.Scheme != "https" || endpoint.Hostname() == "" || endpoint.User != nil {
		return nil, denied
	}
	u, err := url.Parse(raw)
	if err != nil || !validPublicURL(u) || u.Path == "" || strings.ContainsAny(u.Path, "\\;\r\n\x00") {
		return nil, denied
	}
	allowed := sameFileOrigin(endpoint, u)
	for _, entry := range c.cfg.FileOrigins {
		if !ValidFileOrigin(entry) {
			continue
		}
		origin, _ := url.Parse(entry)
		if sameFileOrigin(origin, u) {
			allowed = true
			break
		}
	}
	c.mu.Lock()
	closed, sid := c.closed, c.sid
	c.mu.Unlock()
	if closed {
		return nil, errors.New("MCP client closed")
	}
	for _, secret := range []string{c.token, sid} {
		if secret != "" && (strings.Contains(raw, secret) || strings.Contains(u.Path, secret)) {
			return nil, denied
		}
	}
	if !allowed {
		return nil, fmt.Errorf("未允许附件来源 https://%s", u.Host)
	}

	transport := &http.Transport{DisableKeepAlives: true, DisableCompression: true}
	if c.http != nil {
		if base, ok := c.http.Transport.(*http.Transport); ok && base.TLSClientConfig != nil {
			// Custom private CAs are trust anchors, not client credentials.
			transport.TLSClientConfig = &tls.Config{RootCAs: base.TLSClientConfig.RootCAs}
		}
	}
	client := http.Client{Transport: transport, Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, denied
	}
	res, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New("无法获取公开附件")
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK || res.Header.Get("Content-Range") != "" {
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
