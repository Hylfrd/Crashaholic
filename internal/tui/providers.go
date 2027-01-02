package tui

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/Hylfrd/Crashaholic/internal/settings"
	"github.com/gdamore/tcell/v2"
)

const providerPage = 4
const customAPI = "自定义模型 API"

var protocols = []string{"openai", "openai-responses", "anthropic"}

var roleNames = []string{"main", "triage", "command", "solver", "writeup", "gpt_helper", "gemini_helper"}

func protocolName(id string) string {
	switch id {
	case "openai":
		return "Chat Completions"
	case "openai-responses":
		return "Responses"
	case "anthropic":
		return "Anthropic"
	default:
		return id
	}
}
func effortName(v string) string {
	if v == "" {
		return "auto"
	}
	return v
}
func providerTitle(c settings.Config, id string) string {
	if label := c.Providers[id].Label; label != "" {
		return label
	}
	return id
}
func modelTitle(c settings.Config, id string) string {
	m := c.Models[id]
	if m.Name == "" {
		return id + "（未配置）"
	}
	if len(c.Providers) > 1 && m.ProviderID != "" {
		return providerTitle(c, m.ProviderID) + " / " + m.Name
	}
	return m.Name
}

func providerPreferences(c settings.Config, id string) []preference {
	p, ok := c.Providers[id]
	if !ok {
		return nil
	}
	count := 0
	for _, m := range c.Models {
		if m.ProviderID == id {
			count++
		}
	}
	addressResolution, addressErr := c.ProviderBaseURL(id)
	urlEnvName := settings.ProviderBaseURLEnv(p, id)
	tokenResolution, tokenErr := c.ProviderKeyResolution(id)
	localToken := p.APIKey
	if localToken == "" && tokenErr == nil && tokenResolution.Source == "config" {
		localToken = tokenResolution.Value
	}
	keyEnvName := settings.ProviderKeyEnv(p, id)
	return []preference{
		{label: "显示名称", value: p.Label, section: "providers", set: func(c *settings.Config, v string) error { p.Label = v; c.Providers[id] = p; return nil }},
		{label: "API 协议", value: p.Protocol, section: "providers", options: protocols, format: protocolName, hint: "更换协议后请核对密钥变量", set: func(c *settings.Config, v string) error {
			p.Protocol = v
			c.Providers[id] = p
			return nil
		}},
		{label: "地址", value: p.BaseURL, display: addressDisplay(addressResolution, addressErr), section: "providers", hint: "编辑写入本地配置；非空环境变量优先", set: func(c *settings.Config, v string) error {
			if err := checkURL(v); err != nil {
				return err
			}
			candidate := c.Providers[id]
			candidate.BaseURL = strings.TrimRight(strings.TrimSpace(v), "/")
			c.Providers[id] = candidate
			return nil
		}},
		{label: "地址变量名", section: "providers", value: urlEnvName, hint: "非空环境变量优先于本地地址", set: func(c *settings.Config, v string) error {
			name := strings.TrimSpace(v)
			if !settings.ValidEnvName(name) {
				return errors.New("请输入有效的地址环境变量名")
			}
			candidate := c.Providers[id]
			if name == settings.ProviderKeyEnv(candidate, id) {
				return errors.New("地址环境变量名不能与 Token 环境变量名相同")
			}
			candidate.BaseURLEnv = name
			c.Providers[id] = candidate
			return nil
		}},
		configuredSecretField("Token", "providers", localToken, secretDisplay(tokenResolution, tokenErr), "输入后保存到本地 config；非空环境变量优先", func(c *settings.Config, value string) {
			candidate := c.Providers[id]
			candidate.APIKey = value
			c.Providers[id] = candidate
		}),
		{label: "Token变量名", section: "providers", value: keyEnvName, hint: "非空环境变量优先于本地 Token", set: func(c *settings.Config, v string) error {
			name := strings.TrimSpace(v)
			if !settings.ValidEnvName(name) {
				return errors.New("请输入有效的 Token 环境变量名，例如 CTFAGENT_PROVIDER_OPENAI_API_KEY")
			}
			candidate := c.Providers[id]
			if name == settings.ProviderBaseURLEnv(candidate, id) {
				return errors.New("Token 环境变量名不能与地址环境变量名相同")
			}
			candidate.APIKeyEnv = name
			c.Providers[id] = candidate
			return nil
		}},
		{label: "获取模型列表", value: fmt.Sprintf("已配置 %d 个", count), action: func(a *app) { a.fetchModels(id) }},
		{label: "验证连接", display: "测试地址和 Token", action: func(a *app) { a.checkProvider(id) }},
	}
}
func (a *app) addProvider() {
	a.showEdit(preference{label: "添加模型提供商", options: []string{"deepseek", "openai", "anthropic", "kimi", customAPI}, value: "deepseek", submit: func(a *app, kind string) error {
		if kind == customAPI {
			a.showEdit(preference{label: "自定义提供商", hint: "输入提供商 ID 和 API 地址，用空格隔开", submit: func(a *app, v string) error {
				parts := strings.Fields(v)
				if len(parts) != 2 {
					return errors.New("请输入提供商名称和 API 地址，用空格分隔")
				}
				return a.createProvider(parts[0], settings.Provider{Label: parts[0], Protocol: "openai", BaseURL: parts[1]})
			}})
			return nil
		}
		return a.createProvider(kind, settings.Presets()[kind])
	}})
}

func (a *app) createProvider(id string, p settings.Provider) error {
	if p.BaseURLEnv == "" {
		p.BaseURLEnv = settings.DefaultProviderBaseURLEnv(id)
	}
	if p.APIKeyEnv == "" {
		p.APIKeyEnv = settings.DefaultProviderKeyEnv(id)
	}
	if err := p.Validate(id); err != nil {
		return err
	}
	cfg, e := settings.Update(a.cfg, "providers", func(c *settings.Config) error {
		if _, ok := c.Providers[id]; ok {
			return errors.New("提供商 ID 已存在")
		}
		c.Providers[id] = p
		return nil
	})
	if e != nil {
		return e
	}
	a.cfg = cfg
	a.prefs.profile = id
	a.prefs.row = 4
	a.note = "已添加 " + id + "，请填写 Token"
	return nil
}
func (a *app) showEdit(f preference) {
	a.prefs.filter = ""
	a.prefs.edit = &f
	a.draft = editor{}
	a.draft.text = []rune(f.value)
	a.draft.pos = len(a.draft.text)
}

// Fetching the directory is the only model-addition path. Every returned ID
// becomes immediately usable with defaults inherited from its provider. The
// dialog is display-only and never opens a per-model editor.
func (a *app) addFetchedModels(provider string, remote []string) {
	names := make([]string, 0, len(remote))
	seen := make(map[string]bool)
	for _, name := range remote {
		name = strings.TrimSpace(name)
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		names = append(names, name)
	}
	if len(names) == 0 {
		a.note = "此提供商暂无可用模型"
		return
	}
	cfg, err := settings.Update(a.cfg, "models", func(c *settings.Config) error {
		for _, name := range names {
			c.Models[provider+"/"+name] = settings.Model{
				ProviderID: provider, Name: name, Stream: true, Vision: true, Window: settings.DefaultWindowK,
			}
		}
		return nil
	})
	if err != nil {
		a.note = err.Error()
		return
	}
	a.cfg = cfg
	title := providerTitle(cfg, provider)
	a.showEdit(preference{
		label: "模型列表", options: names,
		format: func(name string) string { return title + " / " + name },
		submit: func(*app, string) error { return nil },
	})
	a.note = fmt.Sprintf("已获取并添加 %d 个模型", len(names))
}

type modelResponse struct {
	provider, note string
	ids            []string
	err            error
}

func (a *app) runQuery(label string, query func(context.Context) modelResponse) {
	ctx, cancel := context.WithTimeout(a.ctx, 45*time.Second)
	ch := make(chan modelResponse, 1)
	a.prefs.pending = ch
	a.prefs.cancel = cancel
	a.note = label + "…   Esc 取消"
	go func() { defer cancel(); ch <- query(ctx) }()
}
func (a *app) modelResponse(result modelResponse) {
	a.prefs.pending = nil
	a.prefs.cancel = nil
	a.note = result.note
	if result.err != nil {
		a.note = result.err.Error()
	}
	if result.err == nil && result.provider != "" {
		a.addFetchedModels(result.provider, result.ids)
	}
}
func (a *app) fetchModels(id string) {
	cfg := a.cfg
	a.runQuery("正在读取模型列表", func(ctx context.Context) modelResponse {
		ids, err := cfg.FetchModels(ctx, id)
		return modelResponse{provider: id, ids: ids, err: err}
	})
}

func (a *app) checkProvider(id string) {
	cfg := a.cfg
	a.runQuery("正在验证提供商连接", func(ctx context.Context) modelResponse {
		ids, err := cfg.FetchModels(ctx, id)
		if err != nil {
			return modelResponse{err: err}
		}
		return modelResponse{note: fmt.Sprintf("已连接 · %d 个模型", len(ids))}
	})
}
func (a *app) deleteProvider(id string) {
	if id == "" {
		return
	}
	a.showEdit(preference{label: "删除提供商 " + id + "？", value: "取消", options: []string{"取消", "确认删除"}, submit: func(a *app, v string) error {
		if v != "确认删除" {
			return nil
		}
		for roleName, role := range a.cfg.Agents {
			for _, profile := range role.RouteModels() {
				if model, ok := a.cfg.Models[profile]; ok && model.ProviderID == id {
					return fmt.Errorf("模型仍由角色 %s 使用，请先重新绑定", roleName)
				}
			}
		}
		cfg, err := settings.Update(a.cfg, "models", func(c *settings.Config) error {
			for modelID, model := range c.Models {
				if model.ProviderID == id {
					delete(c.Models, modelID)
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
		cfg, err = settings.Update(cfg, "providers", func(c *settings.Config) error {
			delete(c.Providers, id)
			return nil
		})
		if err != nil {
			return err
		}
		a.cfg = cfg
		ids := slices.Sorted(maps.Keys(cfg.Providers))
		next := ""
		if len(ids) > 0 {
			next = ids[0]
		}
		a.prefs = preferences{page: providerPage, profile: next}
		a.note = "已删除提供商 " + id
		return nil
	}})
}

func (a *app) deleteContest(id string) {
	if id == "" {
		return
	}
	a.showEdit(preference{label: "删除比赛 MCP " + id + "？", value: "取消", options: []string{"取消", "确认删除"}, submit: func(a *app, v string) error {
		if v != "确认删除" {
			return nil
		}
		cfg, err := settings.Update(a.cfg, "mcp", func(c *settings.Config) error {
			delete(c.Servers, id)
			return nil
		})
		if err != nil {
			return err
		}
		a.cfg = cfg
		ids := slices.Sorted(maps.Keys(cfg.Servers))
		next := ""
		if len(ids) > 0 {
			next = ids[0]
		}
		a.prefs = preferences{page: 3, profile: next}
		a.note = "已删除比赛 MCP " + id
		return nil
	}})
}

func (p *preferences) matches() []string {
	if p.filter == "" {
		return p.edit.options
	}
	var rows []string
	for _, v := range p.edit.options {
		if strings.Contains(strings.ToLower(p.edit.optionText(v)), strings.ToLower(p.filter)) {
			rows = append(rows, v)
		}
	}
	return rows
}
func (a *app) pickKey(e *tcell.EventKey) {
	p := &a.prefs
	before := p.filter
	switch e.Key() {
	case tcell.KeyRune:
		if p.edit.format == nil {
			p.filter += string(e.Rune())
		}
	case tcell.KeyBackspace, tcell.KeyBackspace2:
		if p.filter != "" {
			r := []rune(p.filter)
			p.filter = string(r[:len(r)-1])
		}
	}
	rows := p.matches()
	if len(rows) == 0 {
		a.draft = editor{}
		return
	}
	i := slices.Index(rows, string(a.draft.text))
	if before != p.filter || i < 0 {
		i = 0
	}
	switch e.Key() {
	case tcell.KeyUp, tcell.KeyLeft:
		i = (i + len(rows) - 1) % len(rows)
	case tcell.KeyDown, tcell.KeyRight, tcell.KeyTab:
		i = (i + 1) % len(rows)
	case tcell.KeyPgUp:
		i = max(0, i-8)
	case tcell.KeyPgDn:
		i = min(len(rows)-1, i+8)
	}
	a.draft.text = []rune(rows[i])
}
func (a *app) picker(x, w int) {
	p := &a.prefs
	rows := p.matches()
	i := max(0, slices.Index(rows, string(a.draft.text)))
	if p.edit.format != nil {
		w = min(40, w)
		x = (a.w - w) / 2
		y := (a.h - len(rows) - 4) / 2
		a.fill(x, y, w, len(rows)+4, panel)
		a.put(x+2, y+1, w-4, p.edit.label, mint, panel, true)
		for index, name := range rows {
			top := y + 3 + index
			bg := panel
			if i == index {
				bg = active
			}
			a.fill(x+1, top, w-2, 1, bg)
			if name == p.edit.value {
				a.put(x+2, top, 2, "✓", mint, bg, true)
			}
			a.put(x+5, top, w-6, p.edit.optionText(name), white, bg, false)
			a.hits = append(a.hits, hit{x + 1, top, w - 2, 1, func() { a.draft.text = []rune(name); a.configKey(tcell.NewEventKey(tcell.KeyEnter, 0, 0)) }})
		}
		a.footer("↑ ↓ 选择    Enter 保存    Esc 取消", text)
		return
	}
	n := min(10, a.h-9, len(rows))
	first := min(max(0, i-n/2), len(rows)-n)
	y := (a.h - n - 6) / 2
	a.fill(x, y, w, n+6, panel)
	a.put(x+2, y+1, w-4, p.edit.label+"    "+fmt.Sprint(len(rows))+" 项", mint, panel, true)
	a.put(x+2, y+2, w-4, "搜索  "+p.filter+"▏", text, panel, false)
	for k, name := range rows[first : first+n] {
		bg := panel
		if first+k == i {
			bg = active
		}
		a.fill(x+1, y+4+k, w-2, 1, bg)
		value := name
		if value == "" {
			value = "默认"
		}
		switch p.edit.label {
		case "选择提供商":
			value = providerTitle(a.cfg, name)
		case "模型", "选择模型":
			value = modelTitle(a.cfg, name)
		default:
			if p.edit.section == "agents" {
				value = modelTitle(a.cfg, name)
			}
		}
		a.put(x+3, y+4+k, w-6, value, white, bg, false)
		a.hits = append(a.hits, hit{x + 1, y + 4 + k, w - 2, 1, func() { a.draft.text = []rune(name); a.configKey(tcell.NewEventKey(tcell.KeyEnter, 0, 0)) }})
	}
	a.footer("↑ ↓ 选择    输入搜索    Enter 确认    Esc 取消", text)
}
