package tui

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/Autumn-27/artex/internal/settings"
	"github.com/gdamore/tcell/v2"
)

const providerPage = 4
const customAPI = "自定义模型 API"

var protocols = []string{"openai", "openai-responses", "anthropic"}

var roleNames = []string{"main", "triage", "command", "solver", "writeup"}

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

func modelPreferences(c settings.Config, id string) []preference {
	m, ok := c.Models[id]
	if !ok {
		return nil
	}
	out := []preference{
		{label: "模型 ID", section: "models", value: m.Name, set: func(c *settings.Config, v string) error {
			if v == "" || strings.ContainsAny(v, "\r\n\t") {
				return errors.New("请填写模型 ID")
			}
			m.Name = v
			c.Models[id] = m
			return nil
		}},
	}
	proto := m.Protocol
	if proto == "" {
		proto = c.Providers[m.ProviderID].Protocol
	}
	out = append(out, preference{label: "请求协议", section: "models", value: proto, options: protocols, format: protocolName, hint: "只影响这个模型", set: func(c *settings.Config, v string) error { m.Protocol = v; c.Models[id] = m; return nil }})
	return append(out, preference{label: "验证连接", value: "Enter 运行", hint: "向该模型发送请求并验证工具调用", action: func(a *app) { a.testProfile(id) }})
}

func providerPreferences(c settings.Config, id string) []preference {
	p, ok := c.Providers[id]
	if !ok {
		return nil
	}
	key, err := settings.ReadCredential(c.Root, id, p.Endpoint())
	status := "未填写"
	if err != nil {
		status = "请重新设置"
	} else if key != "" {
		status = "已单独保存"
	}
	count := 0
	for _, m := range c.Models {
		if m.ProviderID == id {
			count++
		}
	}
	return []preference{
		{label: "显示名称", value: p.Label, section: "providers", set: func(c *settings.Config, v string) error { p.Label = v; c.Providers[id] = p; return nil }},
		{label: "API 协议", value: p.Protocol, section: "providers", options: protocols, format: protocolName, hint: "更换协议后需重新配置凭据", set: func(c *settings.Config, v string) error {
			p.Protocol = v
			c.Providers[id] = p
			return nil
		}},
		{label: "API 地址", value: p.BaseURL, section: "providers", hint: "修改协议或地址后需重新设置本地密钥", set: func(c *settings.Config, v string) error {
			if err := checkURL(v); err != nil {
				return err
			}
			p.BaseURL = v
			c.Providers[id] = p
			return nil
		}},
		{label: "API 密钥", display: status, secret: true, hint: "输入新密钥，保存到 config/private。留空并回车清除已存密钥", submit: func(a *app, v string) error {
			if v == "" {
				return settings.DeleteCredential(c.Root, id)
			}
			return settings.SaveCredential(c.Root, id, p.Endpoint(), v)
		}},
		{label: "模型列表", value: fmt.Sprintf("已配置 %d 个", count), action: func(a *app) { a.fetchModels(id) }},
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
	a.prefs.row = 3
	a.note = "已添加 " + id + "，请确认协议并配置密钥"
	return nil
}
func (a *app) showEdit(f preference) {
	a.prefs.filter = ""
	a.prefs.edit = &f
	a.draft = editor{}
	a.draft.text = []rune(f.value)
	a.draft.pos = len(a.draft.text)
}

// The provider directory can be unavailable or omit an already configured model.
// Keep saved profiles selectable and only persist the selected new model.
func (a *app) chooseModel(provider string, remote []string) {
	saved := map[string]string{}
	for _, id := range slices.Sorted(maps.Keys(a.cfg.Models)) {
		m := a.cfg.Models[id]
		if m.ProviderID != provider {
			continue
		}
		name := m.Name
		if _, exists := saved[name]; exists || name == "" {
			name = id
		}
		saved[name] = id
	}
	items := slices.Sorted(maps.Keys(saved))
	for _, name := range remote {
		if _, exists := saved[name]; !exists {
			items = append(items, name)
		}
	}
	if len(items) == 0 {
		if a.note == "" {
			a.note = "此提供商暂无可用模型"
		}
		return
	}
	a.showEdit(preference{label: "模型列表", value: items[0], options: items, submit: func(a *app, name string) error {
		id, exists := saved[name]
		if !exists {
			if !slices.Contains(remote, name) {
				return errors.New("请选择目录中的模型")
			}
			id = provider + "/" + name
			cfg, err := settings.Update(a.cfg, "models", func(c *settings.Config) error {
				if _, exists := c.Models[id]; exists {
					return errors.New("同名模型配置已存在，请重新打开模型列表")
				}
				c.Models[id] = settings.Model{ProviderID: provider, Name: name, Stream: true, Vision: true, Window: settings.DefaultWindowK}
				return nil
			})
			if err != nil {
				return err
			}
			a.cfg = cfg
			a.note = "已添加 " + name
		}
		a.prefs = preferences{page: 2, profile: id, parent: provider}
		return nil
	}})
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
	if result.provider != "" {
		a.chooseModel(result.provider, result.ids)
	}
}
func (a *app) fetchModels(id string) {
	cfg := a.cfg
	a.runQuery("正在读取模型列表", func(ctx context.Context) modelResponse {
		ids, err := cfg.FetchModels(ctx, id)
		return modelResponse{provider: id, ids: ids, err: err}
	})
}
func (a *app) testProfile(id string) {
	cfg, e := a.cfg.Profile(id)
	if e != nil {
		a.note = e.Error()
		return
	}
	a.runQuery("正在验证模型与工具回传", func(ctx context.Context) modelResponse {
		d, e := settings.CheckModel(ctx, cfg)
		return modelResponse{err: e, note: fmt.Sprintf("模型与工具回传已验证   %d ms", d.Milliseconds())}
	})
}
func (a *app) deleteModel() {
	id := a.prefs.profile
	if id == "" {
		return
	}
	a.showEdit(preference{label: "删除 " + id + "？", value: "取消", options: []string{"取消", "确认删除"}, submit: func(a *app, v string) error {
		if v != "确认删除" {
			return nil
		}
		cfg, err := settings.Update(a.cfg, "models", func(c *settings.Config) error { delete(c.Models, id); return nil })
		if err != nil {
			return err
		}
		a.cfg = cfg
		a.prefs = preferences{page: providerPage, profile: a.prefs.parent}
		a.note = "已删除 " + id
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
