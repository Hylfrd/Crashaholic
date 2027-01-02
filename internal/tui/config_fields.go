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
	remove                      func(*app)
	submit                      func(*app, string) error
	secret                      bool
	display                     string
	format                      func(string) string
	heading                     bool
}

func resolutionSource(source string) string {
	switch source {
	case "env":
		return "环境变量（优先）"
	case "config":
		return "本地配置"
	default:
		return "未设置"
	}
}

func addressDisplay(resolution settings.SecretResolution, err error) string {
	if err != nil {
		return "配置错误"
	}
	if resolution.Value == "" {
		return "未设置"
	}
	return resolution.Value + " · " + resolutionSource(resolution.Source)
}

func secretDisplay(resolution settings.SecretResolution, err error) string {
	if err != nil {
		return "格式错误"
	}
	if resolution.Value == "" {
		return "未设置"
	}
	return "已设置 · " + resolutionSource(resolution.Source)
}

func localCredentialField(root, name string) preference {
	resolution, err := settings.ResolveSecret(root, name)
	return preference{
		label: "Token", section: "credentials", secret: true, display: secretDisplay(resolution, err),
		hint: "输入后保存到本地 config；非空环境变量优先于本地配置",
		submit: func(a *app, value string) error {
			if err := settings.SetCredential(root, name, value); err != nil {
				return err
			}
			a.note = "本地 Token 已保存"
			return nil
		},
	}
}

func configuredSecretField(label, section, local, display, hint string, assign func(*settings.Config, string)) preference {
	return preference{
		label: label, section: section, secret: true, value: local, display: display, hint: hint,
		set: func(config *settings.Config, value string) error {
			assign(config, strings.TrimSpace(value))
			return nil
		},
	}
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
	case apiPage:
		return apiPreferences(c, profile)
	case sdkPage:
		return sdkPreferences(c, profile)
	case 3:
		srv, ok := c.Servers[profile]
		if !ok {
			return nil
		}
		if srv.Command != "" {
			return []preference{{label: "本地命令", value: srv.Command, hint: "在 mcp.toml 中修改命令及参数"}}
		}
		urlResolution, urlErr := c.ContestURLResolution(profile)
		endpoint := preference{label: "地址", section: "mcp", value: srv.URL, display: addressDisplay(urlResolution, urlErr), hint: "编辑写入本地配置；非空环境变量优先", set: func(c *settings.Config, v string) error {
			if !settings.ValidContestEndpoint(v) {
				return errors.New("请填写 HTTPS 地址（本机可用 HTTP），不含凭据、查询或片段")
			}
			candidate := c.Servers[profile]
			candidate.URL = strings.TrimRight(strings.TrimSpace(v), "/")
			c.Servers[profile] = candidate
			return nil
		}}
		urlEnvName := c.ContestURLEnv(profile)
		urlEnv := preference{label: "地址变量名", section: "mcp", value: urlEnvName, hint: "非空环境变量优先于本地地址", set: func(next *settings.Config, v string) error {
			name := strings.TrimSpace(v)
			if !settings.ValidEnvName(name) {
				return errors.New("请输入有效的地址环境变量名")
			}
			candidate := next.Servers[profile]
			other := settings.DefaultMCPTokenEnv(profile)
			if strings.TrimSpace(candidate.TokenEnv) != "" {
				other = candidate.TokenEnv
			}
			if name == other {
				return errors.New("地址环境变量名不能与 Token 环境变量名相同")
			}
			candidate.URLEnv = name
			next.Servers[profile] = candidate
			return nil
		}}
		tokenResolution, tokenErr := c.ContestTokenResolution(profile)
		localToken := srv.Token
		if localToken == "" && tokenErr == nil && tokenResolution.Source == "config" {
			localToken = tokenResolution.Value
		}
		token := configuredSecretField("Token", "mcp", localToken, secretDisplay(tokenResolution, tokenErr), "输入后保存到本地 config；非空环境变量优先", func(next *settings.Config, value string) {
			candidate := next.Servers[profile]
			candidate.Token = value
			next.Servers[profile] = candidate
		})
		tokenEnvName := c.ContestTokenEnv(profile)
		tokenEnv := preference{label: "Token变量名", section: "mcp", value: tokenEnvName, hint: "非空环境变量优先于本地 Token", set: func(next *settings.Config, v string) error {
			name := strings.TrimSpace(v)
			if !settings.ValidEnvName(name) {
				return errors.New("请输入有效的 Token 环境变量名，例如 COMPETITION_TOKEN")
			}
			candidate := next.Servers[profile]
			other := settings.DefaultMCPBaseURLEnv(profile)
			if strings.TrimSpace(candidate.URLEnv) != "" {
				other = candidate.URLEnv
			}
			if name == other {
				return errors.New("Token 环境变量名不能与地址环境变量名相同")
			}
			candidate.TokenEnv = name
			next.Servers[profile] = candidate
			return nil
		}}
		check := preference{label: "验证连接", display: "读取工具列表", action: func(a *app) { a.checkContest(c, profile) }}
		return []preference{endpoint, urlEnv, token, tokenEnv, check}
	}
	return nil
}

func rolePreferences(c settings.Config) []preference {
	choices := configuredModels(c)
	var fields []preference
	for _, role := range roleNames {
		r := c.Agents[role]
		model := preference{label: "Model", section: "agents", value: r.Model, display: modelTitle(c, r.Model), options: choices,
			set: func(c *settings.Config, v string) error {
				if c.Models[v].Name == "" {
					return errors.New("请先从提供商的模型列表选择模型")
				}
				current := c.Agents[role]
				for _, backup := range current.BackupModels {
					if backup == v {
						return errors.New("该模型已在备用模型列表中")
					}
				}
				current.Model = v
				c.Agents[role] = current
				return nil
			}}
		if len(choices) == 0 {
			model.action = func(a *app) { a.note = "请先从提供商的模型列表选择模型" }
		}
		effort := preference{label: "Reasoning Effort", section: "agents", value: r.Effort, format: effortName, options: []string{"", "minimal", "low", "medium", "high", "xhigh", "max"},
			set: func(c *settings.Config, v string) error {
				current := c.Agents[role]
				current.Effort = v
				c.Agents[role] = current
				return nil
			}}
		window := integer("Context", "agents", c.WindowK(role), 32, 1000, func(c *settings.Config, n int) {
			current := c.Agents[role]
			current.Window = n
			c.Agents[role] = current
		})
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
		insert := len(fields) - 2
		backupFields := make([]preference, 0, len(r.BackupModels)+1)
		for index, profile := range r.BackupModels {
			idx := index
			backupFields = append(backupFields, preference{
				label: fmt.Sprintf("备用模型 %d", idx+1), section: "agents", value: profile,
				display: modelTitle(c, profile), options: choices,
				set: func(c *settings.Config, v string) error {
					current := c.Agents[role]
					if v == current.Model {
						return errors.New("备用模型不能与主模型相同")
					}
					if idx >= len(current.BackupModels) {
						return errors.New("备用模型列表已变更，请重试")
					}
					for i, existing := range current.BackupModels {
						if i != idx && existing == v {
							return errors.New("该模型已在备用模型列表中")
						}
					}
					current.BackupModels = append([]string(nil), current.BackupModels...)
					current.BackupModels[idx] = v
					c.Agents[role] = current
					return nil
				},
				remove: func(a *app) { a.removeRoleBackup(role, idx) },
			})
		}
		backupFields = append(backupFields, preference{
			label: "添加备用模型", display: "＋ 选择模型",
			action: func(a *app) { a.addRoleBackup(role) },
		})
		fields = slices.Insert(fields, insert, backupFields...)
	}
	return fields
}

func configuredModels(c settings.Config) []string {
	choices := slices.Sorted(maps.Keys(c.Models))
	return slices.DeleteFunc(choices, func(v string) bool { return c.Models[v].Name == "" })
}

func (a *app) addRoleBackup(role string) {
	choices := configuredModels(a.cfg)
	blocked := map[string]bool{}
	r := a.cfg.Agents[role]
	for _, profile := range r.RouteModels() {
		blocked[profile] = true
	}
	choices = slices.DeleteFunc(choices, func(v string) bool { return blocked[v] })
	if len(choices) == 0 {
		a.note = "没有其他可用模型"
		return
	}
	a.showEdit(preference{
		label: displayRole(role) + " · 添加备用模型", options: choices,
		format: func(id string) string { return modelTitle(a.cfg, id) },
		submit: func(a *app, profile string) error {
			next, err := settings.Update(a.cfg, "agents", func(c *settings.Config) error {
				current := c.Agents[role]
				if profile == current.Model {
					return errors.New("备用模型不能与主模型相同")
				}
				for _, existing := range current.BackupModels {
					if existing == profile {
						return errors.New("该模型已在备用模型列表中")
					}
				}
				current.BackupModels = append(append([]string(nil), current.BackupModels...), profile)
				c.Agents[role] = current
				return nil
			})
			if err != nil {
				return err
			}
			a.cfg = next
			a.note = displayRole(role) + " 已添加备用模型"
			return nil
		},
	})
}

func (a *app) removeRoleBackup(role string, index int) {
	next, err := settings.Update(a.cfg, "agents", func(c *settings.Config) error {
		current := c.Agents[role]
		if index < 0 || index >= len(current.BackupModels) {
			return errors.New("备用模型列表已变更，请重试")
		}
		current.BackupModels = append([]string(nil), current.BackupModels...)
		current.BackupModels = append(current.BackupModels[:index], current.BackupModels[index+1:]...)
		c.Agents[role] = current
		return nil
	})
	if err != nil {
		a.note = err.Error()
		return
	}
	a.cfg = next
	a.note = displayRole(role) + " 已删除备用模型"
}

func (p *preferences) newEntry() preference {
	if p.page == apiPage || p.page == sdkPage {
		kind := settings.AccessAPI
		label := "新比赛 API"
		section := "api"
		if p.page == sdkPage {
			kind, label, section = settings.AccessSDK, "新比赛 SDK", "sdk"
		}
		return preference{label: label, section: section, set: func(c *settings.Config, v string) error {
			parts := strings.Fields(v)
			if len(parts) != 2 || !aliasName.MatchString(parts[0]) {
				return errors.New("请填写接入名称和地址")
			}
			if c.PlatformExists(settings.PlatformKey(kind, parts[0])) {
				return errors.New("接入名称已存在")
			}
			if !settings.ValidContestEndpoint(parts[1]) {
				return errors.New("请填写 HTTPS 地址（本机可用 HTTP），不含凭据、查询或片段")
			}
			switch kind {
			case settings.AccessAPI:
				c.APIs[parts[0]] = settings.APIConfig{
					Endpoint: parts[1], EndpointEnv: settings.DefaultAPIBaseURLEnv(parts[0]),
					TokenEnv: settings.DefaultAPITokenEnv(parts[0]),
				}
			case settings.AccessSDK:
				c.SDKs[parts[0]] = settings.SDKConfig{Python: "python3", Endpoint: parts[1]}
			}
			return nil
		}}
	}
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
		c.Servers[parts[0]] = contest.Config{
			URL: parts[1], URLEnv: settings.DefaultMCPBaseURLEnv(parts[0]),
			TokenEnv: settings.DefaultMCPTokenEnv(parts[0]),
		}
		return nil
	}}
}
