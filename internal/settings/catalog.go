package settings

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/Autumn-27/artex/agent"
)

type catalogPage struct {
	Data []struct {
		ID string `json:"id"`
	} `json:"data"`
	HasMore bool   `json:"has_more"`
	LastID  string `json:"last_id"`
}

// FetchModels only contacts the selected API host. Never follow provider-
// supplied URLs or include raw responses, keys, or request URLs in errors.
func FetchModels(ctx context.Context, p Provider, key string) ([]string, error) {
	protocol := strings.TrimSpace(p.Protocol)
	base := agent.ConfigFrom(protocol, "", p.BaseURL, "", "").BaseURL
	switch protocol {
	case "anthropic":
		if base == "" {
			base = os.Getenv("ANTHROPIC_BASE_URL")
		}
		if base == "" {
			base = "https://api.anthropic.com"
		}
		base = strings.TrimSuffix(strings.TrimRight(base, "/"), "/v1") + "/v1"
	case "openai", "openai-responses":
		if base == "" {
			base = os.Getenv("OPENAI_BASE_URL")
		}
		if base == "" {
			base = "https://api.openai.com/v1"
		}
	default:
		return nil, errors.New("不支持该 API 协议")
	}
	endpoint, err := url.Parse(strings.TrimRight(base, "/") + "/models")
	if err != nil || endpoint.Hostname() == "" || endpoint.User != nil || (endpoint.Scheme != "http" && endpoint.Scheme != "https") || endpoint.RawQuery != "" || endpoint.Fragment != "" {
		return nil, errors.New("模型目录地址无效")
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.Proxy = nil
	if p.Proxy != "" {
		addr, e := url.Parse(p.Proxy)
		if e != nil || addr.Hostname() == "" || addr.User != nil {
			return nil, errors.New("模型代理地址无效")
		}
		tr.Proxy = http.ProxyURL(addr)
	}
	defer tr.CloseIdleConnections()
	client := &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	var ids []string
	cursors := map[string]bool{}
	key = strings.TrimSpace(key)
	for range 100 {
		req, e := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
		if e != nil {
			return nil, errors.New("无法创建模型目录请求")
		}
		req.Header.Set("Accept", "application/json")
		if protocol == "anthropic" {
			req.Header.Set("anthropic-version", "2023-06-01")
			if key != "" {
				req.Header.Set("x-api-key", key)
			}
		} else if key != "" {
			req.Header.Set("Authorization", "Bearer "+key)
		}
		resp, e := client.Do(req)
		if e != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, errors.New("无法连接模型目录，请检查 API 地址和网络")
		}
		if resp.StatusCode != http.StatusOK {
			resp.Body.Close()
			return nil, fmt.Errorf("模型目录返回 HTTP %d，可手动填写模型 ID", resp.StatusCode)
		}
		const maxPage = 4 << 20
		raw, e := io.ReadAll(io.LimitReader(resp.Body, maxPage+1))
		resp.Body.Close()
		var page catalogPage
		if e != nil || len(raw) > maxPage || json.Unmarshal(raw, &page) != nil || page.Data == nil {
			return nil, errors.New("模型目录响应无效，可手动填写模型 ID")
		}
		for _, m := range page.Data {
			id := strings.TrimSpace(m.ID)
			if id != "" && len(id) <= 1024 && strings.IndexFunc(id, unicode.IsControl) < 0 && (key == "" || !strings.Contains(id, key)) {
				ids = append(ids, id)
			}
		}
		if !page.HasMore {
			if len(ids) == 0 {
				return nil, errors.New("目录中没有可用模型，可手动填写模型 ID")
			}
			slices.Sort(ids)
			return slices.Compact(ids), nil
		}
		cursor := strings.TrimSpace(page.LastID)
		if cursor == "" && len(page.Data) > 0 {
			cursor = strings.TrimSpace(page.Data[len(page.Data)-1].ID)
		}
		if cursor == "" || len(cursor) > 2048 || cursors[cursor] || (key != "" && strings.Contains(cursor, key)) {
			return nil, errors.New("模型目录分页游标缺失或无效")
		}
		cursors[cursor] = true
		endpoint.RawQuery = url.Values{"after_id": {cursor}}.Encode()
	}
	return nil, errors.New("模型目录超过 100 页，已停止读取")
}

// CheckModel requires an actual tool round trip. Gateways can include secrets
// in their error response, so never pass provider text straight to the UI.
func CheckModel(ctx context.Context, cfg agent.Config) (time.Duration, error) {
	if strings.TrimSpace(cfg.Model) == "" {
		return 0, errors.New("请先选择模型")
	}
	if cfg.APIKey == "" {
		cfg.APIKey = "local-no-auth"
	}
	elapsed, _, e := agent.TestAgentConnection(ctx, cfg)
	if e == nil {
		return elapsed, nil
	}
	if ctx.Err() != nil {
		return elapsed, ctx.Err()
	}
	if errors.Is(e, context.DeadlineExceeded) {
		return elapsed, errors.New("模型验证超时")
	}
	if strings.Contains(e.Error(), "工具调用/结果回传未通过验证") {
		return elapsed, errors.New("模型已回复，但工具调用或结果回传未通过验证")
	}
	return elapsed, errors.New("模型验证失败，请检查协议、地址、密钥和模型 ID")
}
