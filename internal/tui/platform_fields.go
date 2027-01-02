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
	endpointResolution, endpointErr := c.APIEndpoint(id)
	endpoint := preference{label: "地址", section: "api", value: profile.Endpoint, display: addressDisplay(endpointResolution, endpointErr), hint: "编辑写入本地配置；非空环境变量优先", set: func(next *settings.Config, value string) error {
		if !settings.ValidContestEndpoint(value) {
			return errors.New("请填写 HTTPS 地址（本机可用 HTTP），不含凭据、查询或片段")
		}
		candidate := next.APIs[id]
		candidate.Endpoint = strings.TrimRight(strings.TrimSpace(value), "/")
		next.APIs[id] = candidate
		return nil
	}}
	endpointEnvName := profile.EffectiveEndpointEnv(id)
	endpointEnv := preference{label: "地址变量名", section: "api", value: endpointEnvName, hint: "非空环境变量优先于本地地址", set: func(next *settings.Config, value string) error {
		name := strings.TrimSpace(value)
		if !settings.ValidEnvName(name) {
			return errors.New("请输入有效的地址环境变量名")
		}
		candidate := next.APIs[id]
		if name == candidate.EffectiveTokenEnv(id) {
			return errors.New("地址环境变量名不能与 Token 环境变量名相同")
		}
		candidate.EndpointEnv = name
		next.APIs[id] = candidate
		return nil
	}}
	tokenResolution, tokenErr := c.APIToken(id)
	localToken := profile.Token
	if localToken == "" && tokenErr == nil && tokenResolution.Source == "config" {
		localToken = tokenResolution.Value
	}
	token := configuredSecretField("Token", "api", localToken, secretDisplay(tokenResolution, tokenErr), "输入后保存到本地 config；非空环境变量优先", func(next *settings.Config, value string) {
		candidate := next.APIs[id]
		candidate.Token = value
		next.APIs[id] = candidate
	})
	envName := profile.EffectiveTokenEnv(id)
	tokenEnv := preference{label: "Token变量名", section: "api", value: envName, hint: "非空环境变量优先于本地 Token", set: func(next *settings.Config, value string) error {
		name := strings.TrimSpace(value)
		if !settings.ValidEnvName(name) {
			return errors.New("请输入有效的 Token 环境变量名，例如 COMPETITION_TOKEN")
		}
		candidate := next.APIs[id]
		if name == candidate.EffectiveEndpointEnv(id) {
			return errors.New("Token 环境变量名不能与地址环境变量名相同")
		}
		candidate.TokenEnv = name
		next.APIs[id] = candidate
		return nil
	}}
	check := preference{label: "验证连接", display: "读取题目列表", action: func(a *app) { a.checkPlatform(settings.PlatformKey(settings.AccessAPI, id)) }}
	return []preference{endpoint, endpointEnv, token, tokenEnv, check}
}

func sdkPreferences(c settings.Config, id string) []preference {
	profile, ok := c.SDKs[id]
	if !ok {
		return nil
	}
	python := preference{label: "Python 运行时", section: "sdk", value: profile.Python, hint: "运行 SDK 的 Python 可执行文件，例如 python3", set: func(next *settings.Config, value string) error {
		value = strings.TrimSpace(value)
		if value == "" || strings.ContainsAny(value, "\r\n\x00") {
			return errors.New("请输入 Python 可执行文件")
		}
		candidate := profile
		candidate.Python = value
		next.SDKs[id] = candidate
		return nil
	}}
	endpoint := preference{label: "服务地址", section: "sdk", value: profile.Endpoint, set: func(next *settings.Config, value string) error {
		value = strings.TrimRight(strings.TrimSpace(value), "/")
		if value != "" && !settings.ValidContestEndpoint(value) {
			return errors.New("请填写 HTTPS 地址（本机可用 HTTP），不含凭据、查询或片段")
		}
		candidate := profile
		candidate.Endpoint = value
		next.SDKs[id] = candidate
		return nil
	}}
	envName := profile.EffectiveTokenEnv(id)
	token := localCredentialField(c.Root, envName)
	tokenEnv := preference{label: "Token变量名", section: "sdk", value: envName, hint: "非空环境变量优先于本地 Token", set: func(next *settings.Config, value string) error {
		name := strings.TrimSpace(value)
		if !settings.ValidEnvName(name) {
			return errors.New("请输入有效的环境变量名，例如 COMPETITION_TOKEN")
		}
		if name == settings.DefaultSDKTokenEnv(id) {
			name = ""
		}
		candidate := next.SDKs[id]
		candidate.TokenEnv = name
		next.SDKs[id] = candidate
		return nil
	}}
	return []preference{python, endpoint, token, tokenEnv}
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
