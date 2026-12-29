package reference

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Hylfrd/Crashaholic/internal/contest"
	"golang.org/x/net/html/charset"
)

const maxPageBytes = 64 << 20

type Page struct {
	URL         string `json:"url"`
	Title       string `json:"title,omitempty"`
	ContentType string `json:"content_type"`
	Format      string `json:"format"`
	Status      int    `json:"status"`
	Content     string `json:"-"`
	NoCache     bool   `json:"-"`
}

var errPageURL = errors.New("请提供不含账号密码的 HTTP(S) 网页 URL")

func validPageURL(u *url.URL) bool {
	return (u.Scheme == "https" || u.Scheme == "http") && u.Hostname() != "" &&
		u.Opaque == "" && !strings.ContainsAny(u.Host, "%*") && !strings.HasSuffix(u.Host, ":") && len(u.String()) <= 4096
}

// Fetch reads a single web document. Neither a search API nor browser
// state participates in the request, including on redirects.
func Fetch(ctx context.Context, raw, format string, proxy func(*http.Request) (*url.URL, error)) (Page, error) {
	return fetch(ctx, raw, format, contest.PublicWebTransport(proxy))
}

func fetch(ctx context.Context, raw, format string, tr http.RoundTripper) (Page, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil || !validPageURL(req.URL) {
		return Page{}, errPageURL
	}
	req.Header.Set("Accept", "text/html, application/xhtml+xml, text/plain, text/markdown, application/json, application/xml;q=0.9")
	req.Header.Set("User-Agent", "ctfagent/1.0 (web_fetch)")
	redirectError := errors.New("网页重定向次数过多或目标不允许")
	client := http.Client{Transport: tr, Timeout: 30 * time.Second, CheckRedirect: func(next *http.Request, via []*http.Request) error {
		if len(via) > 10 || !validPageURL(next.URL) {
			return redirectError
		}
		return nil
	}}
	res, err := client.Do(req)
	if err != nil {
		switch {
		case ctx.Err() != nil:
			return Page{}, ctx.Err()
		case errors.Is(err, context.DeadlineExceeded):
			return Page{}, errors.New("网页请求超时")
		case errors.Is(err, redirectError):
			return Page{}, redirectError
		default:
			return Page{}, errors.New("无法访问网页，请检查地址、连接、证书或代理")
		}
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return Page{}, fmt.Errorf("网页请求返回 HTTP %d", res.StatusCode)
	}
	if res.ContentLength > maxPageBytes {
		return Page{}, errors.New("网页超过 64 MiB")
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, maxPageBytes+1))
	if err != nil {
		return Page{}, errors.New("网页读取中断")
	}
	if len(data) > maxPageBytes {
		return Page{}, errors.New("解压后网页超过 64 MiB")
	}
	header := res.Header.Get("Content-Type")
	if header == "" {
		header = http.DetectContentType(data)
	}
	media, params, err := mime.ParseMediaType(header)
	if err != nil || !(strings.HasPrefix(media, "text/") || media == "application/json" || media == "application/xml" ||
		media == "application/javascript" || strings.HasSuffix(media, "+json") || strings.HasSuffix(media, "+xml")) {
		return Page{}, errors.New("仅支持 HTML 和文本资料，不能读取二进制附件")
	}
	if params["charset"] != "" || !utf8.Valid(data) {
		reader, err := charset.NewReader(bytes.NewReader(data), header)
		if err != nil {
			return Page{}, errors.New("无法识别网页编码")
		}
		data, err = io.ReadAll(io.LimitReader(reader, maxPageBytes+1))
		if err != nil || len(data) > maxPageBytes {
			return Page{}, errors.New("网页转码失败或超过 64 MiB")
		}
	}
	if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		return Page{}, errors.New("网页内容不是有效文本")
	}
	page := Page{URL: res.Request.URL.String(), Status: res.StatusCode, ContentType: media, Format: format}
	cc := strings.ToLower(strings.Join(res.Header.Values("Cache-Control"), ","))
	page.NoCache = strings.Contains(cc, "no-store") || strings.Contains(cc, "no-cache") || strings.Contains(cc, "max-age=0")
	source := strings.TrimPrefix(string(data), "\uFEFF")
	if media == "text/html" || media == "application/xhtml+xml" {
		page.Title, page.Content, err = renderHTML(source, page.URL, format)
		if err != nil {
			return Page{}, errors.New("网页正文转换失败，可改用 format=html")
		}
	} else {
		page.Format, page.Content = "text", source
	}
	if strings.TrimSpace(page.Content) == "" {
		return Page{}, errors.New("没有可读的静态正文，页面可能需要 JavaScript")
	}
	if len(page.Content) > maxPageBytes {
		return Page{}, errors.New("网页转换结果超过 64 MiB")
	}
	return page, nil
}
