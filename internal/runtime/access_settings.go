package runtime

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/Autumn-27/norma/tool"
	"github.com/Hylfrd/Crashaholic/internal/contest"
	"github.com/Hylfrd/Crashaholic/internal/settings"
)

const accessConfirmationTTL = 10 * time.Minute

type accessTarget struct {
	Kind string
	ID   string
}

func (t accessTarget) key() string { return t.Kind + ":" + t.ID }

func parseAccessTarget(raw string) (accessTarget, error) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return accessTarget{}, errors.New("target 不能为空")
	}
	if id, ok := strings.CutPrefix(value, "provider:"); ok {
		id = strings.TrimSpace(id)
		if id == "" {
			return accessTarget{}, errors.New("target 缺少提供商 ID")
		}
		return accessTarget{Kind: "provider", ID: id}, nil
	}
	kind, id := settings.SplitPlatformKey(value)
	id = strings.TrimSpace(id)
	if id == "" {
		return accessTarget{}, errors.New("target 缺少接入 ID")
	}
	switch kind {
	case settings.AccessMCP, settings.AccessAPI, settings.AccessSDK:
		return accessTarget{Kind: kind, ID: id}, nil
	default:
		return accessTarget{}, errors.New("target 须为 provider:<id>、api:<id>、sdk:<id> 或 mcp:<id>")
	}
}

type accessChange struct {
	Target      accessTarget `json:"target"`
	Endpoint    *string      `json:"endpoint,omitempty"`
	EndpointEnv *string      `json:"endpoint_env,omitempty"`
	Token       *string      `json:"token,omitempty"`
	TokenEnv    *string      `json:"token_env,omitempty"`
	ClearToken  bool         `json:"clear_token,omitempty"`
}

func (c accessChange) digest() string {
	raw, _ := json.Marshal(c)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

type accessCredentialOp struct {
	Name   string
	Value  string
	Delete bool
}

type accessEditResult struct {
	Summary []string
	Ops     []accessCredentialOp
}

type pendingAccessChange struct {
	Digest  string
	Summary []string
	Key     string
	Text    string
	At      time.Time
}

func parseAccessChange(a args) (accessChange, string, error) {
	target, err := parseAccessTarget(a["target"])
	if err != nil {
		return accessChange{}, "", err
	}
	change := accessChange{Target: target}
	if value, ok := a["endpoint"]; ok {
		trimmed := strings.TrimSpace(value)
		change.Endpoint = &trimmed
	}
	if value, ok := a["endpoint_env"]; ok {
		trimmed := strings.TrimSpace(value)
		change.EndpointEnv = &trimmed
	}
	if value, ok := a["token"]; ok {
		trimmed := strings.TrimSpace(value)
		change.Token = &trimmed
	}
	if value, ok := a["token_env"]; ok {
		trimmed := strings.TrimSpace(value)
		change.TokenEnv = &trimmed
	}
	if value, ok := a["clear_token"]; ok {
		switch strings.ToLower(strings.TrimSpace(value)) {
		case "", "false":
		case "true":
			change.ClearToken = true
		default:
			return accessChange{}, "", errors.New("clear_token 只能是 true 或 false")
		}
	}
	if change.Token != nil && change.ClearToken {
		return accessChange{}, "", errors.New("不能同时设置 Token 和清除 Token")
	}
	if change.Endpoint == nil && change.EndpointEnv == nil && change.Token == nil && change.TokenEnv == nil && !change.ClearToken {
		return accessChange{}, "", errors.New("至少提供一个要修改的字段：endpoint、endpoint_env、token、token_env 或 clear_token")
	}
	confirmation := strings.TrimSpace(a["confirmation"])
	if confirmation == "" {
		confirmation = "request"
	}
	if confirmation != "request" && confirmation != "user_confirmed" {
		return accessChange{}, "", errors.New("confirmation 只能是 request 或 user_confirmed")
	}
	return change, confirmation, nil
}

func (r *Engine) accessSettingsGetTool() tool.CoreTool {
	return spec("access_settings_get",
		"读取模型提供商和比赛接入（provider/api/sdk/mcp）的当前地址、地址环境变量名、Token 环境变量名，以及 Token 是否已配置、来自环境变量还是本地配置。只返回非敏感状态，绝不返回 Token/API Key 值。",
		nil, func(args) (any, error) {
			snapshot, err := r.accessSettingsSnapshot()
			if err != nil {
				return nil, err
			}
			return map[string]any{"settings": snapshot}, nil
		})
}

func (r *Engine) accessSettingsUpdateTool(direct bool, userText, turnKey string) tool.CoreTool {
	return spec("access_settings_update",
		"Main 修改模型提供商或比赛接入的地址、地址/Token 环境变量名或 Token。必须询问用户：首次调用传 confirmation=request（或省略），宿主只登记候选并返回摘要，尚未修改；向用户说明摘要并询问是否确认。只有收到下一条用户消息的明确同意后，才能用相同参数并传 confirmation=user_confirmed。Token 参数只写入本地凭据且永不回显；用户未主动提供 Token 时不要索要明文，可只改地址/变量名或请用户在设置界面填写 Token。",
		[]field{
			{name: "target", description: "provider:<id>、api:<id>、sdk:<id> 或 mcp:<id>"},
			{name: "endpoint", optional: true, description: "可选：新的地址。提供商 API 地址、比赛 API/ MCP/SDK 地址。"},
			{name: "endpoint_env", optional: true, description: "可选：新的地址环境变量名（SDK 不支持）。"},
			{name: "token", optional: true, description: "可选：新的 Token/API Key，只写入本地凭据且不会回显；仅在用户主动提供时使用。"},
			{name: "token_env", optional: true, description: "可选：新的 Token 环境变量名。"},
			{name: "clear_token", choices: []string{"true", "false"}, optional: true, description: "可选：true 清除本地 Token（非空环境变量仍优先）。"},
			{name: "confirmation", choices: []string{"request", "user_confirmed"}, optional: true, description: "首次请求传 request；收到用户明确同意后的下一轮传 user_confirmed。"},
		},
		func(a args) (any, error) {
			return r.accessSettingsUpdate(a, direct, userText, turnKey)
		})
}

func (r *Engine) accessSettingsUpdate(a args, direct bool, userText, turnKey string) (any, error) {
	change, confirmation, err := parseAccessChange(a)
	if err != nil {
		return nil, err
	}
	if confirmation == "request" {
		current, err := r.accessConfigForEdit()
		if err != nil {
			return nil, err
		}
		preview, err := editAccessConfig(&current, change)
		if err != nil {
			return nil, err
		}
		r.accessMu.Lock()
		r.pendingAccess = &pendingAccessChange{
			Digest: change.digest(), Summary: preview.Summary,
			Key: turnKey, Text: normalizeConfirmationText(userText), At: time.Now(),
		}
		r.accessMu.Unlock()
		return map[string]any{
			"status": "confirmation_required", "changed": false, "target": change.Target.key(),
			"summary": preview.Summary,
			"message": "尚未修改任何配置。请向用户明确说明上面列出的变更并询问是否确认；收到下一条用户消息的明确同意后，用相同参数并传 confirmation=user_confirmed。",
		}, nil
	}
	r.accessMu.Lock()
	pending := r.pendingAccess
	if pending == nil || pending.At.IsZero() || time.Since(pending.At) > accessConfirmationTTL || pending.Digest != change.digest() {
		r.accessMu.Unlock()
		return nil, errors.New("尚未发起这组配置变更的确认，或变更参数/确认已过期；请先用相同参数传 confirmation=request 并询问用户")
	}
	sameTurn := turnKey != "" && turnKey == pending.Key
	if turnKey == "" || pending.Key == "" {
		sameTurn = normalizeConfirmationText(userText) == pending.Text
	}
	if sameTurn {
		r.accessMu.Unlock()
		return nil, errors.New("不能在发起询问的同一轮里修改配置；请等待用户下一条明确确认")
	}
	if !direct || !ExplicitUserConfirmation(userText) {
		r.accessMu.Unlock()
		return nil, errors.New("当前用户消息没有明确同意这项配置变更；请先询问用户并等待回复")
	}
	r.pendingAccess = nil
	r.accessMu.Unlock()

	current, err := r.accessConfigForEdit()
	if err != nil {
		return nil, err
	}
	var result accessEditResult
	section := accessSection(change.Target.Kind)
	updated, err := settings.Update(current, section, func(next *settings.Config) error {
		var editErr error
		result, editErr = editAccessConfig(next, change)
		return editErr
	})
	if err != nil {
		return nil, err
	}
	for _, op := range result.Ops {
		if op.Delete {
			if _, err := settings.DeleteCredential(updated.Root, op.Name); err != nil {
				return nil, fmt.Errorf("配置已保存，但清除本地凭据 %s 失败：%w", op.Name, err)
			}
			continue
		}
		if err := settings.SetCredential(updated.Root, op.Name, op.Value); err != nil {
			return nil, fmt.Errorf("配置已保存，但写入本地凭据 %s 失败：%w", op.Name, err)
		}
	}
	r.mu.Lock()
	r.Config = updated
	r.mu.Unlock()
	snapshot, _ := r.accessSettingsSnapshot()
	return map[string]any{
		"status": "changed", "changed": true, "target": change.Target.key(),
		"summary": result.Summary, "settings": snapshot,
		"message": "配置已应用。使用该接入的平台操作会读取最新配置；若连接失败，再按真实错误核对环境变量与 Token。",
	}, nil
}

func (r *Engine) accessConfigForEdit() (settings.Config, error) {
	r.mu.Lock()
	cfg := r.Config
	r.mu.Unlock()
	latest, err := settings.Load(cfg.Root)
	if err != nil {
		return cfg, err
	}
	return latest, nil
}

func accessSection(kind string) string {
	switch kind {
	case "provider":
		return "providers"
	case settings.AccessAPI:
		return "api"
	case settings.AccessSDK:
		return "sdk"
	default:
		return "mcp"
	}
}

// editAccessConfig performs validation and mutation on a loaded configuration
// copy. Credential-store writes are returned as post-commit operations so the
// request/confirmation preview never touches disk.
func editAccessConfig(cfg *settings.Config, change accessChange) (accessEditResult, error) {
	result := accessEditResult{}
	switch change.Target.Kind {
	case "provider":
		id := change.Target.ID
		provider, ok := cfg.Providers[id]
		if !ok {
			return result, fmt.Errorf("提供商 %q 不存在", id)
		}
		oldRes, _ := cfg.ProviderKeyResolution(id)
		oldTokenEnv := settings.ProviderKeyEnv(provider, id)
		if change.Endpoint != nil {
			value := strings.TrimRight(strings.TrimSpace(*change.Endpoint), "/")
			if value == "" {
				return result, errors.New("endpoint 不能为空")
			}
			if provider.BaseURL != value {
				provider.BaseURL = value
				result.Summary = append(result.Summary, "地址: "+value)
			}
		}
		if change.EndpointEnv != nil {
			name := strings.TrimSpace(*change.EndpointEnv)
			if !settings.ValidEnvName(name) {
				return result, errors.New("endpoint_env 不是有效的环境变量名")
			}
			if provider.BaseURLEnv != name {
				provider.BaseURLEnv = name
				result.Summary = append(result.Summary, "地址变量名: "+name)
			}
		}
		if change.TokenEnv != nil {
			name := strings.TrimSpace(*change.TokenEnv)
			if !settings.ValidEnvName(name) {
				return result, errors.New("token_env 不是有效的环境变量名")
			}
			if provider.APIKeyEnv != name {
				provider.APIKeyEnv = name
				result.Summary = append(result.Summary, "Token 变量名: "+name)
			}
		}
		if change.Token != nil {
			if strings.TrimSpace(*change.Token) == "" {
				return result, errors.New("token 不能为空；如需清除请用 clear_token=true")
			}
			provider.APIKey = ""
			result.Ops = append(result.Ops, accessCredentialOp{Name: settings.ProviderKeyEnv(provider, id), Value: strings.TrimSpace(*change.Token)})
			result.Summary = append(result.Summary, "Token: 写入本地凭据（值不显示）")
		}
		if change.ClearToken {
			provider.APIKey = ""
			result.Ops = append(result.Ops, accessCredentialOp{Name: settings.ProviderKeyEnv(provider, id), Delete: true})
			result.Summary = append(result.Summary, "Token: 清除本地 Token（非空环境变量仍优先）")
		}
		if change.TokenEnv != nil && change.Token == nil && !change.ClearToken && oldRes.Source == "config" && oldRes.Value != "" {
			newName := settings.ProviderKeyEnv(provider, id)
			if newName != oldTokenEnv {
				result.Ops = append(result.Ops, accessCredentialOp{Name: newName, Value: oldRes.Value})
				result.Summary = append(result.Summary, "本地 Token 迁移到 "+newName)
			}
		}
		if err := provider.Validate(id); err != nil {
			return result, err
		}
		if settings.ProviderBaseURLEnv(provider, id) == settings.ProviderKeyEnv(provider, id) {
			return result, errors.New("地址环境变量名与 Token 环境变量名不能相同")
		}
		cfg.Providers[id] = provider
	case settings.AccessAPI:
		id := change.Target.ID
		profile, ok := cfg.APIs[id]
		if !ok {
			return result, fmt.Errorf("比赛 API %q 不存在", id)
		}
		oldRes, _ := cfg.APIToken(id)
		oldTokenEnv := profile.EffectiveTokenEnv(id)
		if change.Endpoint != nil {
			value := strings.TrimRight(strings.TrimSpace(*change.Endpoint), "/")
			if value == "" {
				return result, errors.New("endpoint 不能为空")
			}
			if profile.Endpoint != value {
				profile.Endpoint = value
				result.Summary = append(result.Summary, "地址: "+value)
			}
		}
		if change.EndpointEnv != nil {
			name := strings.TrimSpace(*change.EndpointEnv)
			if !settings.ValidEnvName(name) {
				return result, errors.New("endpoint_env 不是有效的环境变量名")
			}
			if profile.EndpointEnv != name {
				profile.EndpointEnv = name
				result.Summary = append(result.Summary, "地址变量名: "+name)
			}
		}
		if change.TokenEnv != nil {
			name := strings.TrimSpace(*change.TokenEnv)
			if !settings.ValidEnvName(name) {
				return result, errors.New("token_env 不是有效的环境变量名")
			}
			if profile.TokenEnv != name {
				profile.TokenEnv = name
				result.Summary = append(result.Summary, "Token 变量名: "+name)
			}
		}
		if change.Token != nil {
			if strings.TrimSpace(*change.Token) == "" {
				return result, errors.New("token 不能为空；如需清除请用 clear_token=true")
			}
			profile.Token = ""
			result.Ops = append(result.Ops, accessCredentialOp{Name: profile.EffectiveTokenEnv(id), Value: strings.TrimSpace(*change.Token)})
			result.Summary = append(result.Summary, "Token: 写入本地凭据（值不显示）")
		}
		if change.ClearToken {
			profile.Token = ""
			result.Ops = append(result.Ops, accessCredentialOp{Name: profile.EffectiveTokenEnv(id), Delete: true})
			result.Summary = append(result.Summary, "Token: 清除本地 Token（非空环境变量仍优先）")
		}
		if change.TokenEnv != nil && change.Token == nil && !change.ClearToken && oldRes.Source == "config" && oldRes.Value != "" {
			newName := profile.EffectiveTokenEnv(id)
			if newName != oldTokenEnv {
				result.Ops = append(result.Ops, accessCredentialOp{Name: newName, Value: oldRes.Value})
				result.Summary = append(result.Summary, "本地 Token 迁移到 "+newName)
			}
		}
		if err := profile.Validate(id); err != nil {
			return result, err
		}
		if profile.EffectiveEndpointEnv(id) == profile.EffectiveTokenEnv(id) {
			return result, errors.New("地址环境变量名与 Token 环境变量名不能相同")
		}
		cfg.APIs[id] = profile
	case settings.AccessMCP:
		id := change.Target.ID
		server, ok := cfg.Servers[id]
		if !ok {
			return result, fmt.Errorf("比赛 MCP %q 不存在", id)
		}
		if strings.TrimSpace(server.Command) != "" {
			return result, errors.New("本地命令型 MCP 由 mcp.toml 管理，不能用此工具修改")
		}
		oldRes, _ := cfg.ContestTokenResolution(id)
		oldTokenEnv := cfg.ContestTokenEnv(id)
		if change.Endpoint != nil {
			value := strings.TrimRight(strings.TrimSpace(*change.Endpoint), "/")
			if value == "" {
				return result, errors.New("endpoint 不能为空")
			}
			if server.URL != value {
				server.URL = value
				result.Summary = append(result.Summary, "地址: "+value)
			}
		}
		if change.EndpointEnv != nil {
			name := strings.TrimSpace(*change.EndpointEnv)
			if !settings.ValidEnvName(name) {
				return result, errors.New("endpoint_env 不是有效的环境变量名")
			}
			if server.URLEnv != name {
				server.URLEnv = name
				result.Summary = append(result.Summary, "地址变量名: "+name)
			}
		}
		if change.TokenEnv != nil {
			name := strings.TrimSpace(*change.TokenEnv)
			if !settings.ValidEnvName(name) {
				return result, errors.New("token_env 不是有效的环境变量名")
			}
			if server.TokenEnv != name {
				server.TokenEnv = name
				result.Summary = append(result.Summary, "Token 变量名: "+name)
			}
		}
		if change.Token != nil {
			if strings.TrimSpace(*change.Token) == "" {
				return result, errors.New("token 不能为空；如需清除请用 clear_token=true")
			}
			server.Token = ""
			result.Ops = append(result.Ops, accessCredentialOp{Name: mcpTokenEnv(server, id), Value: strings.TrimSpace(*change.Token)})
			result.Summary = append(result.Summary, "Token: 写入本地凭据（值不显示）")
		}
		if change.ClearToken {
			server.Token = ""
			result.Ops = append(result.Ops, accessCredentialOp{Name: mcpTokenEnv(server, id), Delete: true})
			result.Summary = append(result.Summary, "Token: 清除本地 Token（非空环境变量仍优先）")
		}
		if change.TokenEnv != nil && change.Token == nil && !change.ClearToken && oldRes.Source == "config" && oldRes.Value != "" {
			newName := mcpTokenEnv(server, id)
			if newName != oldTokenEnv {
				result.Ops = append(result.Ops, accessCredentialOp{Name: newName, Value: oldRes.Value})
				result.Summary = append(result.Summary, "本地 Token 迁移到 "+newName)
			}
		}
		if server.URL != "" && !settings.ValidContestEndpoint(server.URL) {
			return result, errors.New("比赛 MCP 地址须为 HTTPS（本机测试可用 HTTP），且不含凭据、查询或片段")
		}
		if mcpURLEnv(server, id) == mcpTokenEnv(server, id) {
			return result, errors.New("地址环境变量名与 Token 环境变量名不能相同")
		}
		cfg.Servers[id] = server
	case settings.AccessSDK:
		id := change.Target.ID
		sdk, ok := cfg.SDKs[id]
		if !ok {
			return result, fmt.Errorf("比赛 SDK %q 不存在", id)
		}
		if change.EndpointEnv != nil {
			return result, errors.New("SDK 目前只有本地地址，没有地址环境变量")
		}
		oldRes, _ := settings.ResolveSecret(cfg.Root, sdk.EffectiveTokenEnv(id))
		oldTokenEnv := sdk.EffectiveTokenEnv(id)
		if change.Endpoint != nil {
			value := strings.TrimRight(strings.TrimSpace(*change.Endpoint), "/")
			if value == "" {
				return result, errors.New("endpoint 不能为空")
			}
			if sdk.Endpoint != value {
				sdk.Endpoint = value
				result.Summary = append(result.Summary, "地址: "+value)
			}
		}
		if change.TokenEnv != nil {
			name := strings.TrimSpace(*change.TokenEnv)
			if !settings.ValidEnvName(name) {
				return result, errors.New("token_env 不是有效的环境变量名")
			}
			if sdk.TokenEnv != name {
				sdk.TokenEnv = name
				result.Summary = append(result.Summary, "Token 变量名: "+name)
			}
		}
		if change.Token != nil {
			if strings.TrimSpace(*change.Token) == "" {
				return result, errors.New("token 不能为空；如需清除请用 clear_token=true")
			}
			result.Ops = append(result.Ops, accessCredentialOp{Name: sdk.EffectiveTokenEnv(id), Value: strings.TrimSpace(*change.Token)})
			result.Summary = append(result.Summary, "Token: 写入本地凭据（值不显示）")
		}
		if change.ClearToken {
			result.Ops = append(result.Ops, accessCredentialOp{Name: sdk.EffectiveTokenEnv(id), Delete: true})
			result.Summary = append(result.Summary, "Token: 清除本地 Token（非空环境变量仍优先）")
		}
		if change.TokenEnv != nil && change.Token == nil && !change.ClearToken && oldRes.Source == "config" && oldRes.Value != "" {
			newName := sdk.EffectiveTokenEnv(id)
			if newName != oldTokenEnv {
				result.Ops = append(result.Ops, accessCredentialOp{Name: newName, Value: oldRes.Value})
				result.Summary = append(result.Summary, "本地 Token 迁移到 "+newName)
			}
		}
		if err := sdk.Validate(id); err != nil {
			return result, err
		}
		cfg.SDKs[id] = sdk
	default:
		return result, errors.New("不支持的配置目标")
	}
	if len(result.Summary) == 0 {
		return result, errors.New("请求的值与当前配置相同，没有实际变化")
	}
	return result, nil
}

func mcpURLEnv(server contest.Config, id string) string {
	if name := strings.TrimSpace(server.URLEnv); name != "" {
		return name
	}
	return settings.DefaultMCPBaseURLEnv(id)
}

func mcpTokenEnv(server contest.Config, id string) string {
	if name := strings.TrimSpace(server.TokenEnv); name != "" {
		return name
	}
	return settings.DefaultMCPTokenEnv(id)
}

func (r *Engine) accessSettingsSnapshot() ([]map[string]any, error) {
	cfg, err := r.accessConfigForEdit()
	if err != nil {
		return nil, err
	}
	out := []map[string]any{}
	providerIDs := make([]string, 0, len(cfg.Providers))
	for id := range cfg.Providers {
		providerIDs = append(providerIDs, id)
	}
	sort.Strings(providerIDs)
	for _, id := range providerIDs {
		p := cfg.Providers[id]
		base, baseErr := cfg.ProviderBaseURL(id)
		key, keyErr := cfg.ProviderKeyResolution(id)
		endpoint, source := p.BaseURL, ""
		if baseErr == nil {
			endpoint, source = base.Value, base.Source
		}
		out = append(out, map[string]any{
			"target": "provider:" + id, "kind": "provider", "id": id, "label": p.Label,
			"endpoint": endpoint, "endpoint_source": source,
			"endpoint_env": settings.ProviderBaseURLEnv(p, id),
			"token_env":    settings.ProviderKeyEnv(p, id),
			"token":        secretStatus(key, keyErr),
		})
	}
	apiIDs := make([]string, 0, len(cfg.APIs))
	for id := range cfg.APIs {
		apiIDs = append(apiIDs, id)
	}
	sort.Strings(apiIDs)
	for _, id := range apiIDs {
		profile := cfg.APIs[id]
		endpoint, endpointErr := cfg.APIEndpoint(id)
		token, tokenErr := cfg.APIToken(id)
		entry := map[string]any{
			"target": "api:" + id, "kind": "api", "id": id,
			"endpoint_env": profile.EffectiveEndpointEnv(id),
			"token_env":    profile.EffectiveTokenEnv(id),
			"endpoint":     profile.Endpoint, "endpoint_source": "config",
			"token": secretStatus(token, tokenErr),
		}
		if endpointErr == nil {
			entry["endpoint"], entry["endpoint_source"] = endpoint.Value, endpoint.Source
		}
		out = append(out, entry)
	}
	sdkIDs := make([]string, 0, len(cfg.SDKs))
	for id := range cfg.SDKs {
		sdkIDs = append(sdkIDs, id)
	}
	sort.Strings(sdkIDs)
	for _, id := range sdkIDs {
		sdk := cfg.SDKs[id]
		token, tokenErr := settings.ResolveSecret(cfg.Root, sdk.EffectiveTokenEnv(id))
		out = append(out, map[string]any{
			"target": "sdk:" + id, "kind": "sdk", "id": id,
			"endpoint": sdk.Endpoint, "endpoint_source": "config",
			"python": sdk.Python, "token_env": sdk.EffectiveTokenEnv(id),
			"token": secretStatus(token, tokenErr),
		})
	}
	mcpIDs := make([]string, 0, len(cfg.Servers))
	for id := range cfg.Servers {
		mcpIDs = append(mcpIDs, id)
	}
	sort.Strings(mcpIDs)
	for _, id := range mcpIDs {
		server := cfg.Servers[id]
		if strings.TrimSpace(server.Command) != "" {
			out = append(out, map[string]any{
				"target": "mcp:" + id, "kind": "mcp", "id": id, "command": server.Command,
				"note": "本地命令型 MCP，配置由 mcp.toml 管理",
			})
			continue
		}
		url, urlErr := cfg.ContestURLResolution(id)
		token, tokenErr := cfg.ContestTokenResolution(id)
		entry := map[string]any{
			"target": "mcp:" + id, "kind": "mcp", "id": id,
			"endpoint_env": cfg.ContestURLEnv(id), "token_env": cfg.ContestTokenEnv(id),
			"endpoint": server.URL, "endpoint_source": "config",
			"token": secretStatus(token, tokenErr),
		}
		if urlErr == nil {
			entry["endpoint"], entry["endpoint_source"] = url.Value, url.Source
		}
		out = append(out, entry)
	}
	return out, nil
}

func secretStatus(resolution settings.SecretResolution, err error) map[string]any {
	if err != nil {
		return map[string]any{"configured": false, "source": "error", "error": err.Error()}
	}
	return map[string]any{
		"configured": resolution.Value != "",
		"source":     resolution.Source,
	}
}
