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

	"github.com/Hylfrd/Crashaholic/internal/contest"
	"github.com/Hylfrd/Crashaholic/internal/settings"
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
	heading                     bool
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

var aliasName = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)

func checkURL(v string) error {
	u, e := url.Parse(v)
	if e != nil || u.Hostname() == "" || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") || u.RawQuery != "" || u.Fragment != "" {
		return errors.New("请输入 HTTP(S) 地址，不含账号、密码、查询或片段")
	}
	return nil
}
func (p *preferences) fields(c settings.Config) []preference {
	profile := p.profile
	switch p.page {
	case 0:
		l := c.Limits
		parallel := integer("项目并发上限", "settings", l.Parallel, 1, settings.MaxParallelSessions, func(c *settings.Config, v int) { c.Limits.Parallel = v })
		solvers := integer("每题 Solver 并发上限", "settings", l.Solvers, 1, 4, func(c *settings.Config, v int) { c.Limits.Solvers = v })
		return []preference{parallel, solvers,
			{label: "连接代理", section: "settings", value: l.Proxy, hint: "模型、目录和搜索共用。支持 HTTP、HTTPS、SOCKS5，留空直连", set: func(c *settings.Config, v string) error { c.Limits.Proxy = v; return nil }},
		}
	case 1:
		return rolePreferences(c)
	case providerPage:
		return providerPreferences(c, profile)
	case searchPage:
		return searchPreferences(c)
	case benchmarkPage:
		return benchmarkPreferences(c)
	case 3:
		srv, ok := c.Servers[profile]
		if !ok {
			return nil
		}
		endpoint := preference{label: "MCP 地址", section: "mcp", value: srv.URL, set: func(c *settings.Config, v string) error {
			if !settings.ValidContestEndpoint(v) {
				return errors.New("请填写 HTTPS 地址（本机可用 HTTP），不含凭据、查询或片段")
			}
			if srv.URL != v {
				srv.TokenEnv = ""
			}
			srv.URL = v
			c.Servers[profile] = srv
			return nil
		}}
		if srv.Command != "" {
			return []preference{{label: "本地命令", value: srv.Command, hint: "在 mcp.toml 中修改命令及参数"}}
		}
		display := "未设置"
		if method, err := c.ContestAuthMethod(profile); err != nil {
			display = "请重新设置"
		} else if method == "OAuth" {
			display = "使用 OAuth"
		} else if method == "Token" {
			display = "已设置"
		}
		token := preference{label: "Token", display: display, secret: true, hint: "输入 Token；留空回车将清除当前凭据（含 OAuth）", submit: func(a *app, v string) error {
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
		oauth := preference{label: "OAuth", display: "在浏览器中授权", action: func(a *app) { a.startContestAuthorization(profile, c.AuthorizeContestWithProgress, openContestBrowser) }}
		check := preference{label: "验证连接", display: "读取工具列表", action: func(a *app) { a.checkContest(c, profile) }}
		return []preference{endpoint, token, oauth, check}
	}
	return nil
}

func benchmarkPreferences(c settings.Config) []preference {
	b := c.Benchmark
	tokenState := "未设置"
	if b.BaseURL != "" {
		if token, err := settings.ReadBenchmarkToken(c.Root, b.BaseURL); err != nil {
			tokenState = "请重新设置"
		} else if token != "" {
			tokenState = "已安全保存"
		}
	}
	return []preference{
		{label: "Provider", section: "benchmark", value: b.Provider, options: []string{settings.BenchmarkProviderTSecBench},
			format: func(string) string { return "TSecBench REST API" },
			set: func(c *settings.Config, v string) error {
				c.Benchmark.Provider = v
				return nil
			}},
		{label: "服务地址", section: "benchmark", value: b.BaseURL, hint: "BENCHMARK_BASE_URL；须为 HTTPS，本机测试可用 loopback HTTP",
			set: func(c *settings.Config, v string) error {
				c.Benchmark.BaseURL = v
				return nil
			}},
		{label: "BENCHMARK_TOKEN", display: tokenState, secret: true, hint: "输入新 Token 保存到私密凭据；留空回车清除。地址变化后需重设",
			submit: func(a *app, v string) error {
				if err := settings.SetBenchmarkToken(c.Root, c.Benchmark.BaseURL, v); err != nil {
					return err
				}
				if strings.TrimSpace(v) == "" {
					a.note = "评测 Token 已清除"
				} else {
					a.note = "评测 Token 已保存到 config/private"
				}
				return nil
			}},
		{label: "截止时间", section: "benchmark", value: b.Deadline, hint: "RFC3339，例如 2026-12-31T23:59:59+08:00；留空不设本地截止",
			set: func(c *settings.Config, v string) error {
				c.Benchmark.Deadline = v
				return nil
			}},
		integer("环境并发上限", "benchmark", b.MaxEnvironments, 1, 20, func(c *settings.Config, v int) {
			c.Benchmark.MaxEnvironments = v
		}),
		integer("Solver 并发上限", "benchmark", b.MaxSolvers, 1, 20, func(c *settings.Config, v int) {
			c.Benchmark.MaxSolvers = v
		}),
		{label: "默认 Flag 完成规则", section: "benchmark", value: b.DefaultCompletionRule, options: []string{"provider", "any", "all"},
			hint: "provider=平台完成；any=任一 Accepted；all=达到 flag_count",
			set: func(c *settings.Config, v string) error {
				c.Benchmark.DefaultCompletionRule = v
				return nil
			}},
		integer("默认 Hint 上限", "benchmark", b.DefaultHintLimit, 0, 1000, func(c *settings.Config, v int) {
			c.Benchmark.DefaultHintLimit = v
		}),
		integer("快照同步间隔", "benchmark", b.PollSeconds, 2, 3600, func(c *settings.Config, v int) {
			c.Benchmark.PollSeconds = v
		}),
	}
}

func rolePreferences(c settings.Config) []preference {
	choices := slices.Sorted(maps.Keys(c.Models))
	choices = slices.DeleteFunc(choices, func(v string) bool { return c.Models[v].Name == "" })
	var fields []preference
	for _, role := range roleNames {
		r := c.Agents[role]
		model := preference{label: "Model", section: "agents", value: r.Model, display: modelTitle(c, r.Model), options: choices,
			set: func(c *settings.Config, v string) error {
				if c.Models[v].Name == "" {
					return errors.New("请先从提供商的模型列表选择模型")
				}
				r.Model = v
				c.Agents[role] = r
				return nil
			}}
		if len(choices) == 0 {
			model.action = func(a *app) { a.note = "请先从提供商的模型列表选择模型" }
		}
		effort := preference{label: "Reasoning Effort", section: "agents", value: r.Effort, format: effortName, options: []string{"", "minimal", "low", "medium", "high", "xhigh", "max"},
			set: func(c *settings.Config, v string) error {
				r.Effort = v
				c.Agents[role] = r
				return nil
			}}
		window := integer("Context", "agents", c.WindowK(role), 32, 1000, func(c *settings.Config, n int) { r.Window = n; c.Agents[role] = r })
		window.display = window.value + "K"
		window.hint = "单位 K，范围 32–1000。接近上限时自动压缩历史"
		save := window.set
		window.set = func(c *settings.Config, v string) error { return save(c, strings.TrimSuffix(strings.ToLower(v), "k")) }
		fields = append(fields, preference{label: displayRole(role), heading: true})
		if role == "gpt_helper" || role == "gemini_helper" {
			state := "关闭"
			if r.IsEnabled() {
				state = "开启"
			}
			fields = append(fields, preference{
				label: "启用", display: state,
				action: func(a *app) {
					next, err := settings.Update(a.cfg, "agents", func(c *settings.Config) error {
						current := c.Agents[role]
						enabled := !current.IsEnabled()
						current.Enabled = &enabled
						c.Agents[role] = current
						return nil
					})
					if err != nil {
						a.note = err.Error()
						return
					}
					a.cfg = next
					if next.Agents[role].IsEnabled() {
						a.note = displayRole(role) + " 已开启"
					} else {
						a.note = displayRole(role) + " 已关闭"
					}
				},
			})
		}
		fields = append(fields, model, effort, window)
	}
	return fields
}

func (p *preferences) newEntry() preference {
	return preference{label: "新比赛 MCP", section: "mcp", hint: "粘贴单个 mcpServers JSON，或输入 名称 网址", set: func(c *settings.Config, v string) error {
		parts := strings.Fields(v)
		if len(parts) != 2 || !aliasName.MatchString(parts[0]) {
			return errors.New("请填写服务名称和网址")
		}
		if _, used := c.Servers[parts[0]]; used {
			return errors.New("服务已存在")
		}
		if !settings.ValidContestEndpoint(parts[1]) {
			return errors.New("请填写 HTTPS 地址（本机可用 HTTP），不含凭据、查询或片段")
		}
		c.Servers[parts[0]] = contest.Config{URL: parts[1]}
		return nil
	}}
}
