package tui

import (
	"errors"
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/Autumn-27/artex/internal/contest"
	"github.com/Autumn-27/artex/internal/settings"
)

// Build fields from the live typed config. Setters only touch a fresh
// settings copy; editing and cancelling never mutate the active config.
type preference struct {
	label, value, hint, section string
	options                     []string
	set                         func(*settings.Config, string) error
	action                      func(*app)
	submit                      func(*app, string) error
	secret                      bool
	display                     string
	format                      func(string) string
}

func (f preference) optionText(value string) string {
	if f.format != nil {
		return f.format(value)
	}
	return value
}

func integer(label, section string, value, min, max int, assign func(*settings.Config, int)) preference {
	return preference{label: label, section: section, value: strconv.Itoa(value), hint: fmt.Sprintf("整数   %d — %d", min, max),
		set: func(c *settings.Config, v string) error {
			n, err := strconv.Atoi(v)
			if err != nil || n < min || n > max {
				return fmt.Errorf("请输入 %d 到 %d 之间的整数", min, max)
			}
			assign(c, n)
			return nil
		}}
}
func toggle(label, section string, on bool, assign func(*settings.Config, bool)) preference {
	values := []string{"关闭", "开启"}
	value := values[0]
	if on {
		value = values[1]
	}
	return preference{label: label, section: section, value: value, options: values, set: func(c *settings.Config, v string) error {
		assign(c, v == values[1])
		return nil
	}}
}

var envName = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z_0-9]*$`)
var aliasName = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)

func checkURL(v string) error {
	u, e := url.Parse(v)
	if e != nil || u.Hostname() == "" || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") || u.RawQuery != "" || u.Fragment != "" {
		return errors.New("请输入 HTTP(S) 地址，不含账号、密码、查询或片段")
	}
	return nil
}
func credential(label, section, key string, assign func(*settings.Config, string)) preference {
	return preference{label: label, section: section, value: key, hint: "只填写环境变量名。留空表示无需密钥。", set: func(c *settings.Config, v string) error {
		if v != "" && !envName.MatchString(v) {
			return errors.New("只允许环境变量名，请勿填写密钥")
		}
		assign(c, v)
		return nil
	}}
}
func (p *preferences) fields(c settings.Config) []preference {
	profile := p.profile
	switch p.page {
	case 0:
		l := c.Limits
		parallel := integer("项目并发上限", "settings", l.Parallel, 1, settings.MaxParallelSessions, func(c *settings.Config, v int) { c.Limits.Parallel = v })
		parallel.hint = "所有题目合计能同时运行多少个会话。Main 不占名额。"
		solvers := integer("每题 Solver 上限", "settings", l.Solvers, 1, 4, func(c *settings.Config, v int) { c.Limits.Solvers = v })
		solvers.hint = "单题最多同时运行几个 Solver，仍受项目并发上限限制。"
		return []preference{parallel, solvers,
			integer("轮询间隔（秒）", "settings", l.Poll, 1, 86400, func(c *settings.Config, v int) { c.Limits.Poll = v }),
			toggle("NOA", "settings", l.Noa, func(c *settings.Config, v bool) { c.Limits.Noa = v }),
		}
	case 1:
		r := c.Agents[profile]
		choices := slices.Sorted(maps.Keys(c.Models))
		choices = slices.DeleteFunc(choices, func(v string) bool { return c.Models[v].Name == "" })
		model := preference{label: "模型", section: "agents", value: r.Model, display: modelTitle(c, r.Model), options: choices, hint: "按 Enter 选择模型", set: func(c *settings.Config, v string) error {
			if c.Models[v].Name == "" {
				return errors.New("请先在提供商里添加模型")
			}
			r.Model = v
			c.Agents[profile] = r
			return nil
		}}
		mode := r.Thinking
		if mode == "" {
			mode = "auto"
		}
		window := integer("上下文", "agents", c.WindowK(profile), 32, 1000, func(c *settings.Config, n int) { r.Window = n; c.Agents[profile] = r })
		window.display = window.value + "K"
		window.hint = "单位 K，范围 32–1000。接近上限时自动压缩历史"
		prev := window.set
		window.set = func(c *settings.Config, v string) error {
			return prev(c, strings.TrimSuffix(strings.ToLower(strings.TrimSpace(v)), "k"))
		}
		effort := preference{label: "思考强度", section: "agents", value: r.Effort, display: effortName(r.Effort), options: []string{"", "minimal", "low", "medium", "high", "xhigh", "max"}, hint: "默认由模型决定。可用档位取决于所选模型", set: func(c *settings.Config, v string) error {
			r.Effort = v
			if r.Thinking == "" {
				r.Thinking = "auto"
			}
			c.Agents[profile] = r
			return nil
		}}
		if mode == "disabled" {
			effort = preference{label: "思考强度", value: "—", hint: "开启思考后可调"}
		}
		return []preference{model,
			preference{label: "思考模式", section: "agents", value: mode, display: thinkingName(mode), options: []string{"auto", "enabled", "disabled"}, hint: "自动沿用模型默认设置", set: func(c *settings.Config, v string) error { r.Thinking = v; c.Agents[profile] = r; return nil }},
			effort, window,
			integer("最大轮次", "agents", r.Turns, 1, 1000000, func(c *settings.Config, n int) { r.Turns = n; c.Agents[profile] = r }),
			integer("超时（秒）", "agents", r.Timeout, 1, 604800, func(c *settings.Config, n int) { r.Timeout = n; c.Agents[profile] = r }),
			preference{label: "追加指令", section: "agents", value: r.Instructions, set: func(c *settings.Config, v string) error { r.Instructions = v; c.Agents[profile] = r; return nil }},
		}
	case 2:
		return modelPreferences(c, profile)
	case providerPage:
		return providerPreferences(c, profile)
	case 3:
		srv, ok := c.Servers[profile]
		if !ok {
			return nil
		}
		endpoint := preference{label: "MCP 地址", section: "mcp", value: srv.URL, set: func(c *settings.Config, v string) error {
			if err := checkURL(v); err != nil {
				return err
			}
			if srv.URL != v {
				srv.TokenEnv = ""
				srv.FileOrigins = nil
			}
			srv.URL = v
			c.Servers[profile] = srv
			return nil
		}}
		if srv.Command != "" {
			return []preference{{label: "本地命令", value: srv.Command, hint: "在 mcp.toml 中修改命令及参数"}}
		}
		display := "未设置"
		if saved, err := c.HasContestToken(profile); err != nil {
			display = "请重新设置"
		} else if saved {
			display = "已设置"
		}
		token := preference{label: "Token", display: display, secret: true, hint: "输入 Token，留空回车清除", submit: func(a *app, v string) error {
			next, err := c.SetContestToken(profile, v)
			if err != nil {
				return err
			}
			a.cfg = next
			a.note = "Token 已保存"
			if v == "" {
				a.note = "Token 已清除"
			}
			return nil
		}}
		origins := preference{label: "附件来源", section: "mcp", value: strings.Join(srv.FileOrigins, " "), hint: "额外允许的 HTTPS 来源，空格分隔", set: func(c *settings.Config, v string) error {
			items := strings.Fields(v)
			for _, item := range items {
				if !contest.ValidFileOrigin(item) {
					return fmt.Errorf("仅填写 https://域名，可带端口")
				}
			}
			srv.FileOrigins = items
			c.Servers[profile] = srv
			return nil
		}}
		return []preference{endpoint, token, origins}
	}
	return nil
}

func (p *preferences) newEntry() preference {
	if p.page == 2 {
		return preference{label: "新模型配置名", section: "models", hint: "字母、数字、下划线或短横线", set: func(c *settings.Config, v string) error {
			if !aliasName.MatchString(v) {
				return errors.New("请填写 1 至 64 位配置名")
			}
			if _, used := c.Models[v]; used {
				return errors.New("模型配置已存在")
			}
			c.Models[v] = settings.Model{Provider: "openai", Stream: true, Vision: true, Window: settings.DefaultWindowK}
			return nil
		}}
	}
	return preference{label: "新 MCP 服务", section: "mcp", hint: "名称和网址以空格分隔，例如 game https://ctf.example/mcp", set: func(c *settings.Config, v string) error {
		parts := strings.Fields(v)
		if len(parts) != 2 || !aliasName.MatchString(parts[0]) {
			return errors.New("请填写服务名称和网址")
		}
		if _, used := c.Servers[parts[0]]; used {
			return errors.New("服务已存在")
		}
		if err := checkURL(parts[1]); err != nil {
			return err
		}
		c.Servers[parts[0]] = contest.Config{URL: parts[1]}
		return nil
	}}
}
