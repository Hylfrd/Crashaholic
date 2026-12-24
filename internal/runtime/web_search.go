package runtime

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/Autumn-27/artex/internal/reference"
	"github.com/Autumn-27/artex/internal/settings"
	"github.com/Autumn-27/norma/tool"
)

const (
	webSearchCacheTTL        = 5 * time.Minute
	webSearchCacheMaxEntries = 256
)

type webSearchCacheEntry struct {
	response reference.Response
	expires  time.Time
}

type webSearchFlight struct {
	done     chan struct{}
	response reference.Response
	err      error
}

// Exact-query caching is process-local and deliberately short lived. It avoids
// paying twice when several roles ask the same search while investigating, but
// never turns old search results into permanent project evidence.
var webSearchCache = struct {
	sync.Mutex
	entries map[string]webSearchCacheEntry
	flights map[string]*webSearchFlight
}{entries: map[string]webSearchCacheEntry{}, flights: map[string]*webSearchFlight{}}

func webSearchCacheKey(projectID, baseURL, apiKey, query, original, detail string, count int, includeContent bool) string {
	sum := sha256.Sum256([]byte(marshal([]any{
		projectID, baseURL, apiKey, query, original, detail, count, includeContent,
	})))
	return fmt.Sprintf("%x", sum[:])
}

func cachedWebSearch(ctx context.Context, key string, fetch func() (reference.Response, error)) (reference.Response, bool, error) {
	webSearchCache.Lock()
	if entry, ok := webSearchCache.entries[key]; ok {
		if time.Now().Before(entry.expires) {
			webSearchCache.Unlock()
			return entry.response, true, nil
		}
		delete(webSearchCache.entries, key)
	}
	if flight, ok := webSearchCache.flights[key]; ok {
		webSearchCache.Unlock()
		select {
		case <-ctx.Done():
			return reference.Response{}, false, ctx.Err()
		case <-flight.done:
			return flight.response, true, flight.err
		}
	}
	flight := &webSearchFlight{done: make(chan struct{})}
	webSearchCache.flights[key] = flight
	webSearchCache.Unlock()

	response, err := fetch()

	webSearchCache.Lock()
	now := time.Now()
	for existing, entry := range webSearchCache.entries {
		if !now.Before(entry.expires) {
			delete(webSearchCache.entries, existing)
		}
	}
	if err == nil {
		if len(webSearchCache.entries) >= webSearchCacheMaxEntries {
			var oldestKey string
			var oldest time.Time
			for existing, entry := range webSearchCache.entries {
				if oldestKey == "" || entry.expires.Before(oldest) {
					oldestKey, oldest = existing, entry.expires
				}
			}
			delete(webSearchCache.entries, oldestKey)
		}
		webSearchCache.entries[key] = webSearchCacheEntry{response: response, expires: now.Add(webSearchCacheTTL)}
	}
	flight.response, flight.err = response, err
	delete(webSearchCache.flights, key)
	close(flight.done)
	webSearchCache.Unlock()
	return response, false, err
}

// Search is granted per project and per turn. Recheck at call time too, so
// revoking the permission also applies to old tool handles.
func (r *Runtime) webSearch() tool.CoreTool {
	return ctxSpec("web_search", "调用 DeepSeek Search API 搜索互联网。默认遵循全局“默认返回页面正文”设置（默认摘要优先）：摘要模式只返回标题、来源、URL、日期和 160 字预览，完整结构与原文保存在 search_ref；单次传 detail=page 才强制请求正文预览，detail=snippet 强制只看精简摘要。可用 read_web_result 分页读取完整响应，不重复搜索。完全相同的查询在 5 分钟内会复用短期缓存（cache_hit=true），不会再次计费。支持自然语言及 site:、引号、排除词等查询运算符。", []field{
		{name: "query", description: "搜索词或检索表达式，例如 site:example.com osint username"},
		{name: "ori_question", optional: true, description: "触发搜索的原始问题，可选，用于改善搜索理解"},
		{name: "detail", choices: []string{"snippet", "page"}, optional: true, description: "省略时遵循全局默认；snippet 只回精简摘要，page 请求正文预览（结果数最多 2）。"},
	}, func(ctx context.Context, a args) (any, error) {
		o, err := r.Options()
		if err != nil {
			return nil, err
		}
		if !o.WebSearch {
			return nil, errors.New("此项目已关闭网络搜索")
		}
		cfg, err := settings.Load(r.Config.Root)
		if err != nil {
			return nil, err
		}
		if !cfg.Search.TextEnabled {
			return nil, errors.New("DeepSeek 文本搜索已在全局设置中关闭")
		}
		key, err := settings.ReadDeepSeekSearchKey(cfg.Root, cfg.Search.BaseURL)
		if err != nil {
			return nil, err
		}
		detail := a["detail"]
		includeContent := cfg.Search.NeedContent
		switch detail {
		case "":
			if includeContent {
				detail = "page"
			} else {
				detail = "snippet"
			}
		case "snippet":
			includeContent = false
		case "page":
			includeContent = true
		}
		count := cfg.Search.Count
		if count <= 0 {
			count = settings.DefaultDeepSeekSearchCount
		}
		if includeContent && count > 2 {
			count = 2
		}
		cacheKey := webSearchCacheKey(r.P.Info.ID, cfg.Search.BaseURL, key, a["query"], a["ori_question"], detail, count, includeContent)
		response, cacheHit, err := cachedWebSearch(ctx, cacheKey, func() (reference.Response, error) {
			tr, err := cfg.Limits.Transport()
			if err != nil {
				return reference.Response{}, err
			}
			defer tr.CloseIdleConnections()
			return reference.Search(ctx, reference.Config{
				BaseURL: cfg.Search.BaseURL, APIKey: key, Transport: tr,
				Count: count, NeedContent: includeContent,
			}, a["query"], a["ori_question"])
		})
		if err != nil {
			return nil, err
		}
		if len(response.Items) > count {
			response.Items = response.Items[:count]
		}
		rawArgs, _ := json.Marshal(map[string]any{
			"query": a["query"], "ori_question": a["ori_question"], "detail": detail,
		})
		rawText := marshal(response)
		ref := ""
		if len(rawText) <= maxObservationBytes {
			index := newObservationIndex(r.P, "web")
			var data any
			decoder := json.NewDecoder(strings.NewReader(rawText))
			decoder.UseNumber()
			if decoder.Decode(&data) != nil {
				data = rawText
			}
			ref = index.add("web_search", rawArgs, rawText, data)
		}

		// Default/snippet mode is the common path for research agents. Project
		// it to a conservative preview only when the complete raw response is
		// durably available through search_ref; otherwise keep every field.
		if !includeContent && ref != "" {
			items := make([]map[string]any, 0, len(response.Items))
			for i, item := range response.Items {
				entry := map[string]any{"index": i + 1}
				if item.Title != "" {
					entry["title"] = item.Title
				}
				if item.URL != "" {
					entry["url"] = item.URL
				}
				if item.Source != "" {
					entry["source"] = item.Source
				}
				if item.Published != "" {
					entry["published_at"] = item.Published
				}
				summary := item.Snippet
				if summary == "" {
					summary = item.Summary
				}
				entry["preview"] = searchPreview(summary, 160)
				items = append(items, entry)
			}
			return map[string]any{
				"search_ref": ref, "count": len(items), "items": items,
				"content_returned": false, "preview_only": true,
				"read_tool": "read_web_result", "cache_hit": cacheHit,
				"hint": "每条结果仅显示 160 字预览；完整字段和原文用 read_web_result(search_ref, byte_offset) 分页读取，或对同一查询传 detail=page 获取正文预览。",
			}, nil
		}

		items := make([]map[string]any, 0, len(response.Items))
		for _, item := range response.Items {
			entry := map[string]any{
				"title": item.Title, "url": item.URL, "snippet": item.Snippet,
				"source": item.Source, "published_at": item.Published,
				"score": item.Score, "authority": item.Authority,
			}
			if item.Summary != "" {
				entry["summary"] = item.Summary
			}
			if includeContent {
				preview := prefixUTF8(item.Content, 5000)
				entry["content"] = preview
				entry["content_bytes"] = len(item.Content)
				entry["content_truncated"] = len(preview) < len(item.Content)
			}
			items = append(items, entry)
		}
		out := map[string]any{
			"provider": response.Provider, "query": response.Query,
			"count": len(items), "content_returned": includeContent, "items": items,
			"cache_hit": cacheHit,
		}
		if ref != "" {
			out["search_ref"] = ref
		}
		if includeContent {
			out["hint"] = "content 只含每条前 5KB 预览；完整原文用 read_web_result(search_ref, byte_offset) 分页读取。"
		} else {
			out["hint"] = "当前未返回页面正文。需要正文时对同一查询传 detail=page；完整已保存响应可用 read_web_result 分页读取。"
		}
		return out, nil
	})
}

func searchPreview(s string, maxRunes int) string {
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	return string(runes[:maxRunes]) + "…"
}

func (r *Runtime) readWebResultTool() tool.CoreTool {
	return storedObservationReadTool("read_web_result", "search_ref", "web", newObservationIndex(r.P, "web"),
		"web_search 返回的 search_ref；同一项目跨轮可用。",
		"分页读取 web_search 保存的完整原始响应，不重新请求搜索服务。第一个文本块是 JSON 元数据（含 search_ref、byte_offset、total_bytes、truncated、next_byte_offset），第二个文本块是原始 JSON 片段；按 next_byte_offset 续读。")
}

func (r *Runtime) imageSearch() tool.CoreTool {
	return ctxSpec("image_search", "通过 Brave Image Search 搜索全球网页图片，返回标题、来源页面、原图 URL、缩略图、尺寸、抓取时间和置信度。支持自然语言及常见检索表达式。", []field{{name: "query", description: "图片搜索词，例如 site:example.com logo"}}, func(ctx context.Context, a args) (any, error) {
		o, err := r.Options()
		if err != nil {
			return nil, err
		}
		if !o.WebSearch {
			return nil, errors.New("此项目已关闭网络搜索")
		}
		cfg, err := settings.Load(r.Config.Root)
		if err != nil {
			return nil, err
		}
		if !cfg.Search.ImageEnabled {
			return nil, errors.New("Brave 图片搜索已在全局设置中关闭")
		}
		key, err := settings.ReadBraveImageSearchKey(cfg.Root)
		if err != nil {
			return nil, err
		}
		tr, err := cfg.Limits.Transport()
		if err != nil {
			return nil, err
		}
		defer tr.CloseIdleConnections()
		return reference.ImageSearch(ctx, reference.ImageConfig{APIKey: key, Count: cfg.Search.ImageCount, Transport: tr}, a["query"])
	})
}
