package tui

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/Hylfrd/Crashaholic/internal/runtime"
	"github.com/Hylfrd/Crashaholic/internal/settings"
)

func apiPreferences(c settings.Config, id string) []preference {
	profile, ok := c.APIs[id]
	if !ok {
		return nil
	}
	endpoint := preference{label: "地址", section: "api", value: profile.Endpoint, hint: "比赛 API 根地址，例如 https://benchmark.example.com", set: func(next *settings.Config, value string) error {
		if !settings.ValidContestEndpoint(value) {
			return errors.New("请填写 HTTPS 地址（本机可用 HTTP），不含凭据、查询或片段")
		}
		candidate := profile
		candidate.Endpoint = strings.TrimRight(strings.TrimSpace(value), "/")
		next.APIs[id] = candidate
		return nil
	}}
	envName := profile.EffectiveTokenEnv(id)
	status := "未设置"
	if value, err := settings.ReadEnvSecret(envName); err != nil {
		status = "格式错误"
	} else if value != "" {
		status = "已设置"
	}
	tokenEnv := preference{label: "Token 变量", section: "api", value: envName, hint: "只保存环境变量名；凭据从进程环境读取", set: func(next *settings.Config, value string) error {
		name := strings.TrimSpace(value)
		if !settings.ValidEnvName(name) {
			return errors.New("请输入有效的环境变量名，例如 BENCHMARK_TOKEN")
		}
		if name == settings.DefaultAPITokenEnv(id) {
			name = ""
		}
		candidate := next.APIs[id]
		candidate.TokenEnv = name
		next.APIs[id] = candidate
		return nil
	}}
	tokenStatus := preference{label: "Token 状态", display: status}
	check := preference{label: "验证连接", display: "读取题目列表", action: func(a *app) { a.checkPlatform(settings.PlatformKey(settings.AccessAPI, id)) }}
	return []preference{endpoint, tokenEnv, tokenStatus, check}
}

func sdkPreferences(c settings.Config, id string) []preference {
	profile, ok := c.SDKs[id]
	if !ok {
		return nil
	}
	python := preference{label: "Python", section: "sdk", value: profile.Python, hint: "Python 可执行文件，例如 python3；SDK 包需已安装在该环境", set: func(next *settings.Config, value string) error {
		value = strings.TrimSpace(value)
		if value == "" || strings.ContainsAny(value, "\r\n\x00") {
			return errors.New("请输入 Python 可执行文件")
		}
		candidate := profile
		candidate.Python = value
		next.SDKs[id] = candidate
		return nil
	}}
	endpoint := preference{label: "地址", section: "sdk", value: profile.Endpoint, hint: "比赛 SDK 使用的 API 根地址", set: func(next *settings.Config, value string) error {
		if !settings.ValidContestEndpoint(value) {
			return errors.New("请填写 HTTPS 地址（本机可用 HTTP），不含凭据、查询或片段")
		}
		candidate := profile
		candidate.Endpoint = strings.TrimRight(strings.TrimSpace(value), "/")
		next.SDKs[id] = candidate
		return nil
	}}
	vpn := toggle("跳过 VPN 检查", "sdk", profile.SkipVPNCheck, func(next *settings.Config, on bool) {
		candidate := profile
		candidate.SkipVPNCheck = on
		next.SDKs[id] = candidate
	})
	envName := profile.EffectiveTokenEnv(id)
	status := "未设置"
	if value, err := settings.ReadEnvSecret(envName); err != nil {
		status = "格式错误"
	} else if value != "" {
		status = "已设置"
	}
	tokenEnv := preference{label: "Token 变量", section: "sdk", value: envName, hint: "只保存环境变量名；凭据从进程环境读取", set: func(next *settings.Config, value string) error {
		name := strings.TrimSpace(value)
		if !settings.ValidEnvName(name) {
			return errors.New("请输入有效的环境变量名，例如 BENCHMARK_TOKEN")
		}
		if name == settings.DefaultSDKTokenEnv(id) {
			name = ""
		}
		candidate := next.SDKs[id]
		candidate.TokenEnv = name
		next.SDKs[id] = candidate
		return nil
	}}
	tokenStatus := preference{label: "Token 状态", display: status}
	check := preference{label: "验证连接", display: "读取题目列表", action: func(a *app) { a.checkPlatform(settings.PlatformKey(settings.AccessSDK, id)) }}
	return []preference{python, endpoint, vpn, tokenEnv, tokenStatus, check}
}

func (a *app) checkPlatform(key string) {
	cfg := a.cfg
	label := settings.PlatformLabel(key)
	a.runQuery("正在验证 "+label, func(ctx context.Context) modelResponse {
		check, err := runtime.CheckPlatform(ctx, cfg, key)
		if err != nil {
			return modelResponse{err: err}
		}
		kind, _ := settings.SplitPlatformKey(key)
		if kind == settings.AccessMCP {
			return modelResponse{note: fmt.Sprintf("已连接 · %d 个工具", check.Tools)}
		}
		return modelResponse{note: fmt.Sprintf("已连接 · %d 道题", check.Challenges)}
	})
}

func (a *app) deletePlatformProfile(kind, id string) {
	if id == "" {
		return
	}
	label := settings.PlatformLabel(settings.PlatformKey(kind, id))
	page := apiPage
	section := "api"
	if kind == settings.AccessSDK {
		page, section = sdkPage, "sdk"
	}
	a.showEdit(preference{label: "删除 " + label + "？", value: "取消", options: []string{"取消", "确认删除"}, submit: func(a *app, value string) error {
		if value != "确认删除" {
			return nil
		}
		cfg, err := settings.Update(a.cfg, section, func(next *settings.Config) error {
			if kind == settings.AccessSDK {
				delete(next.SDKs, id)
			} else {
				delete(next.APIs, id)
			}
			return nil
		})
		if err != nil {
			return err
		}
		a.cfg = cfg
		var ids []string
		if kind == settings.AccessSDK {
			ids = slices.Sorted(maps.Keys(cfg.SDKs))
		} else {
			ids = slices.Sorted(maps.Keys(cfg.APIs))
		}
		next := ""
		if len(ids) > 0 {
			next = ids[0]
		}
		a.prefs = preferences{page: page, profile: next}
		a.note = "已删除 " + label
		return nil
	}})
}
