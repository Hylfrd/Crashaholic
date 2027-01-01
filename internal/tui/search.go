package tui

import (
	"errors"
	"strings"

	"github.com/Hylfrd/Crashaholic/internal/settings"
)

func searchPreferences(c settings.Config) []preference {
	textHeading := preference{label: "DeepSeek 文本搜索", heading: true}
	textEnabled := toggle("启用文本搜索", "search", c.Search.TextEnabled, func(next *settings.Config, on bool) { next.Search.TextEnabled = on })
	endpoint := preference{label: "API 地址", section: "search", value: c.Search.BaseURL, hint: "DeepSeek API 根地址，例如 https://api.deepseek.com", set: func(next *settings.Config, value string) error {
		value = strings.TrimRight(strings.TrimSpace(value), "/")
		candidate := next.Search
		candidate.BaseURL = value
		if err := candidate.Validate(); err != nil {
			return err
		}
		next.Search.BaseURL = value
		return nil
	}}
	envName := settings.SearchKeyEnv(c.Search)
	display := "未设置"
	if key, err := settings.ReadEnvSecret(envName); err != nil {
		display = "格式错误"
	} else if key != "" {
		display = "已设置"
	}
	env := preference{label: "密钥变量", section: "search", value: envName, hint: "只保存环境变量名；凭据从进程环境读取", set: func(next *settings.Config, value string) error {
		name := strings.TrimSpace(value)
		if !settings.ValidEnvName(name) {
			return errors.New("请输入有效的环境变量名，例如 DEEPSEEK_API_KEY")
		}
		if name == settings.DefaultSearchKeyEnv() {
			name = ""
		}
		next.Search.APIKeyEnv = name
		return nil
	}}
	keyStatus := preference{label: "密钥状态", display: display}
	count := integer("默认结果数量", "search", c.Search.Count, 1, 50, func(next *settings.Config, n int) { next.Search.Count = n })
	content := toggle("默认返回页面正文", "search", c.Search.NeedContent, func(next *settings.Config, on bool) { next.Search.NeedContent = on })
	imageHeading := preference{label: "DeepSeek 图片搜索", heading: true}
	imageEnabled := toggle("启用图片搜索", "search", c.Search.ImageEnabled, func(next *settings.Config, on bool) { next.Search.ImageEnabled = on })
	imageCount := integer("图片结果数量", "search", c.Search.ImageCount, 1, 50, func(next *settings.Config, n int) { next.Search.ImageCount = n })
	return []preference{textHeading, textEnabled, endpoint, env, keyStatus, count, content, imageHeading, imageEnabled, imageCount}
}

func settleRow(fields []preference, row int) int {
	if len(fields) == 0 {
		return 0
	}
	row = max(0, min(row, len(fields)-1))
	for step := 0; step < len(fields) && fields[row].heading; step++ {
		row = (row + 1) % len(fields)
	}
	return row
}

func moveRow(fields []preference, row, delta int) int {
	if len(fields) == 0 {
		return 0
	}
	next := row + delta
	for next >= 0 && next < len(fields) && fields[next].heading {
		next += delta
	}
	if next < 0 || next >= len(fields) {
		return row
	}
	return next
}
