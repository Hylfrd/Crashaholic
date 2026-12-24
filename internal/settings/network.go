package settings

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
)

func (l Limits) validate() error {
	if l.Solvers < 1 || l.Solvers > 4 {
		return errors.New("solvers_per_challenge 必须在 1 到 4 之间")
	}
	if l.Parallel < 1 || l.Parallel > MaxParallelSessions {
		return fmt.Errorf("项目并发上限须在 1 到 %d 之间", MaxParallelSessions)
	}
	_, err := l.proxyURL()
	return err
}

func (l Limits) proxyURL() (*url.URL, error) {
	if l.Proxy == "" {
		return nil, nil
	}
	u, err := url.Parse(l.Proxy)
	if err != nil || u.Hostname() == "" || u.User != nil || (u.Scheme != "http" && u.Scheme != "https" && u.Scheme != "socks5") || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Path != "" && u.Path != "/" {
		return nil, errors.New("代理地址应为 HTTP、HTTPS 或 SOCKS5 地址，不含账号密码")
	}
	return u, nil
}

// Transport applies the same explicit route as the LLM client. Never mutate
// the process-wide transport: other projects may use a different data root.
func (l Limits) Transport() (*http.Transport, error) {
	addr, err := l.proxyURL()
	if err != nil {
		return nil, err
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.Proxy = nil
	if addr != nil {
		tr.Proxy = http.ProxyURL(addr)
	}
	return tr, nil
}
