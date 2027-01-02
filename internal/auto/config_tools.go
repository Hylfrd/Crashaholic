package auto

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Autumn-27/norma/tool"
	"github.com/Hylfrd/Crashaholic/internal/runtime"
)

func (r *Runtime) configTools(core *runtime.Engine) []tool.CoreTool {
	return []tool.CoreTool{
		runtime.NewTool(
			"auto_config_get",
			"读取 Auto 项目的全部运行配置：当前时间、平台候选与当前绑定、时区、起止时间及可读格式、运行窗口状态、Writeup/搜索/Helper 开关、自动接题上限、容器容量和租约时长。",
			nil,
			func(runtime.ToolArgs) (any, error) { return r.autoConfigSnapshot(core) },
		),
	}
}

type pendingAutoConfig struct {
	Digest  string
	Summary []string
	Key     string
	Text    string
	At      time.Time
}

func autoConfigDigest(a runtime.ToolArgs) string {
	keys := make([]string, 0, len(a))
	for key := range a {
		if key != "confirmation" {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, key := range keys {
		parts = append(parts, key+"="+a[key])
	}
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:])
}

func autoConfigSummary(a runtime.ToolArgs) []string {
	keys := make([]string, 0, len(a))
	for key := range a {
		if key != "confirmation" && strings.TrimSpace(a[key]) != "" {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, key := range keys {
		out = append(out, key+"="+a[key])
	}
	return out
}

func normalizeAutoConfirmText(text string) string {
	return strings.Join(strings.Fields(strings.ToLower(strings.TrimSpace(text))), " ")
}

func (r *Runtime) autoConfigureTool(core *runtime.Engine, direct bool, userText, turnKey string) tool.CoreTool {
	return runtime.NewTool(
		"auto_configure",
		"Main 修改 Auto 项目运行配置，但修改前必须询问用户。首次调用传 confirmation=request（或省略）：宿主只校验并登记变更、返回摘要，不修改任何设置；向用户说明摘要并询问是否确认。收到下一条用户消息的明确同意后，用相同参数并传 confirmation=user_confirmed 才会应用。可改平台、时区、开始/结束时间、Writeup、网络搜索、GPT/Gemini Helper、自动接题上限、容器容量/租约秒数，以及启动或停止项目。只改传入字段；时间支持 RFC3339 或按项目时区解释的 YYYY-MM-DD HH:MM。",
		[]runtime.ToolField{
			runtime.TextField("server", "可选：available_platforms 中的平台接入 ID；传 none 表示清空。", true),
			runtime.TextField("timezone", "可选：IANA 时区，例如 Asia/Shanghai。", true),
			runtime.TextField("start", "可选：RFC3339 或 YYYY-MM-DD HH:MM，按当前/新时区解释。", true),
			runtime.TextField("end", "可选：RFC3339 或 YYYY-MM-DD HH:MM，按当前/新时区解释。", true),
			runtime.OptionalChoiceField("clear_schedule", "可选：true 时清空开始和结束时间。", "true", "false"),
			runtime.OptionalChoiceField("writeups", "可选：true/false。", "true", "false"),
			runtime.OptionalChoiceField("web_search", "可选：true/false。", "true", "false"),
			runtime.OptionalChoiceField("gpt_helper", "可选：true/false。", "true", "false"),
			runtime.OptionalChoiceField("gemini_helper", "可选：true/false。", "true", "false"),
			runtime.IntegerField("auto_max_challenges", fmt.Sprintf("可选：自动接题在办上限，1-%d。", MaxAutoChallenges), 1, MaxAutoChallenges, true),
			runtime.IntegerField("container_capacity", "可选：容器并发容量；0 表示尚未配置/禁用分配。只按平台显式限制或真实配额冲突学习，不能按平台名称猜。", 0, 9_007_199_254_740_991, true),
			runtime.IntegerField("container_lease_seconds", "可选：容器租约秒数；0 表示不按时间自动过期。", 0, 9_007_199_254_740_991, true),
			runtime.OptionalChoiceField("run_state", "可选：keep 不额外启停，start 启动，stop 停止。", "keep", "start", "stop"),
			runtime.OptionalChoiceField("confirmation", "首次请求传 request；收到用户明确同意后的下一轮传 user_confirmed。", "request", "user_confirmed"),
		},
		func(a runtime.ToolArgs) (any, error) {
			confirmation := strings.TrimSpace(a["confirmation"])
			if confirmation == "" {
				confirmation = "request"
			}
			if confirmation == "request" {
				if _, err := r.autoConfigure(core, a, false); err != nil {
					return nil, err
				}
				summary := autoConfigSummary(a)
				if len(summary) == 0 {
					return nil, errors.New("没有指定要修改的 Auto 配置字段")
				}
				r.configMu.Lock()
				r.pendingConfig = &pendingAutoConfig{
					Digest: autoConfigDigest(a), Summary: summary,
					Key: turnKey, Text: normalizeAutoConfirmText(userText), At: time.Now(),
				}
				r.configMu.Unlock()
				return map[string]any{
					"status": "confirmation_required", "changed": false, "summary": summary,
					"message": "尚未修改任何 Auto 设置。请向用户明确说明上面列出的变更并询问是否确认；收到下一条用户消息的明确同意后，用相同参数并传 confirmation=user_confirmed。",
				}, nil
			}
			if confirmation != "user_confirmed" {
				return nil, errors.New("confirmation 只能是 request 或 user_confirmed")
			}
			r.configMu.Lock()
			pending := r.pendingConfig
			if pending == nil || pending.At.IsZero() || time.Since(pending.At) > 10*time.Minute || pending.Digest != autoConfigDigest(a) {
				r.configMu.Unlock()
				return nil, errors.New("尚未发起这组 Auto 配置变更的确认，或变更参数/确认已过期；请先用相同参数传 confirmation=request 并询问用户")
			}
			sameTurn := turnKey != "" && turnKey == pending.Key
			if turnKey == "" || pending.Key == "" {
				sameTurn = normalizeAutoConfirmText(userText) == pending.Text
			}
			if sameTurn {
				r.configMu.Unlock()
				return nil, errors.New("不能在发起询问的同一轮里修改 Auto 配置；请等待用户下一条明确确认")
			}
			if !direct || !runtime.ExplicitUserConfirmation(userText) {
				r.configMu.Unlock()
				return nil, errors.New("当前用户消息没有明确同意这项 Auto 配置变更；请先询问用户并等待回复")
			}
			r.pendingConfig = nil
			r.configMu.Unlock()
			result, err := r.autoConfigure(core, a, true)
			if err != nil {
				return nil, err
			}
			if out, ok := result.(map[string]any); ok {
				out["status"], out["changed"], out["summary"] = "changed", true, pending.Summary
			}
			return result, nil
		})
}

func (r *Runtime) autoConfigSnapshot(core *runtime.Engine) (map[string]any, error) {
	o, err := core.Options()
	if err != nil {
		return nil, err
	}
	maxEnv, leaseMS, err := core.EnvironmentPolicy()
	if err != nil {
		return nil, err
	}
	locationName := o.Zone
	if locationName == "" {
		locationName = "Asia/Shanghai"
	}
	loc, err := time.LoadLocation(locationName)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	start, end := "", ""
	if o.Start > 0 {
		start = time.UnixMilli(o.Start).In(loc).Format(time.RFC3339)
	}
	if o.End > 0 {
		end = time.UnixMilli(o.End).In(loc).Format(time.RFC3339)
	}
	var remaining any
	if o.End > 0 {
		left := o.End - now.UnixMilli()
		if left < 0 {
			left = 0
		}
		remaining = left
	}
	policy, err := readPolicy(core.P.DB)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"now_ms": now.UnixMilli(), "now_local": now.In(loc).Format(time.RFC3339),
		"server": o.Server, "available_platforms": core.PlatformKeys(),
		"timezone": locationName, "start": start, "end": end,
		"start_ms": o.Start, "end_ms": o.End, "remaining_ms": remaining,
		"in_window": core.OpenForOptions(o), "paused": o.Paused, "manual_start": o.ManualStart,
		"writeups": o.Writeups, "web_search": o.WebSearch,
		"gpt_helper": o.GPTHelper, "gemini_helper": o.GeminiHelper,
		"auto_max_challenges": policy.MaxActiveChallenges,
		"container_capacity":  maxEnv, "container_lease_ms": leaseMS,
		"container_lease_seconds":        leaseMS / 1000,
		"container_capacity_configured":  maxEnv > 0,
		"container_lease_expiry_enabled": leaseMS > 0,
	}, nil
}

func (r *Runtime) autoConfigure(core *runtime.Engine, a runtime.ToolArgs, apply bool) (any, error) {
	before, err := core.Options()
	if err != nil {
		return nil, err
	}
	after := before
	zone := after.Zone
	if zone == "" {
		zone = "Asia/Shanghai"
	}
	if value := strings.TrimSpace(a["timezone"]); value != "" {
		zone = value
	}
	loc, err := time.LoadLocation(zone)
	if err != nil {
		return nil, errors.New("timezone 不是有效的 IANA 时区")
	}
	after.Zone = zone
	if value := strings.TrimSpace(a["server"]); value != "" {
		if strings.EqualFold(value, "none") {
			after.Server = ""
		} else {
			after.Server = value
		}
	}
	clearSchedule, err := optionalBool(a["clear_schedule"])
	if err != nil {
		return nil, err
	}
	clearScheduleValue := clearSchedule != nil && *clearSchedule
	if clearScheduleValue && (strings.TrimSpace(a["start"]) != "" || strings.TrimSpace(a["end"]) != "") {
		return nil, errors.New("clear_schedule=true 时不能再传 start 或 end")
	}
	if clearScheduleValue {
		after.Start, after.End = 0, 0
	}
	if value := strings.TrimSpace(a["start"]); value != "" {
		after.Start, err = parseAutoConfigTime(value, loc)
		if err != nil {
			return nil, errors.New("start 格式无效")
		}
	}
	if value := strings.TrimSpace(a["end"]); value != "" {
		after.End, err = parseAutoConfigTime(value, loc)
		if err != nil {
			return nil, errors.New("end 格式无效")
		}
	}
	for _, item := range []struct {
		key string
		dst *bool
	}{
		{"writeups", &after.Writeups}, {"web_search", &after.WebSearch},
		{"gpt_helper", &after.GPTHelper}, {"gemini_helper", &after.GeminiHelper},
	} {
		value, parseErr := optionalBool(a[item.key])
		if parseErr != nil {
			return nil, parseErr
		}
		if value != nil {
			*item.dst = *value
		}
	}
	autoMax := 0
	if text := strings.TrimSpace(a["auto_max_challenges"]); text != "" {
		autoMax, err = strconv.Atoi(text)
		if err != nil || autoMax < 1 || autoMax > MaxAutoChallenges {
			return nil, fmt.Errorf("auto_max_challenges 必须在 1-%d", MaxAutoChallenges)
		}
	}
	maxEnv, leaseMS, err := core.EnvironmentPolicy()
	if err != nil {
		return nil, err
	}
	envChanged := false
	if text := strings.TrimSpace(a["container_capacity"]); text != "" {
		value, parseErr := strconv.ParseInt(text, 10, 64)
		if parseErr != nil || value < 0 {
			return nil, errors.New("container_capacity 必须是非负整数")
		}
		maxEnv, envChanged = value, true
	}
	if text := strings.TrimSpace(a["container_lease_seconds"]); text != "" {
		value, parseErr := strconv.ParseInt(text, 10, 64)
		if parseErr != nil || value < 0 {
			return nil, errors.New("container_lease_seconds 必须是非负整数")
		}
		leaseMS, envChanged = value*1000, true
	}
	runState := strings.TrimSpace(a["run_state"])
	if runState == "" {
		runState = "keep"
	}
	if runState != "keep" && runState != "start" && runState != "stop" {
		return nil, errors.New("run_state 只能是 keep、start 或 stop")
	}
	if !apply {
		return map[string]any{"valid": true}, nil
	}
	if after != before {
		if err := core.SaveOptions(before, after); err != nil {
			return nil, err
		}
	}
	if autoMax != 0 {
		if r.coordinator != nil {
			if _, err := r.coordinator.SetMaxActive(autoMax); err != nil {
				return nil, err
			}
		} else if _, err := writePolicy(core.P.DB, autoMax); err != nil {
			return nil, err
		}
	}
	if envChanged {
		if err := core.ConfigureEnvironmentPolicy(maxEnv, leaseMS); err != nil {
			return nil, err
		}
	}
	if runState == "start" {
		if err := core.PauseFromUI(false); err != nil {
			return nil, err
		}
	} else if runState == "stop" {
		if err := core.PauseFromUI(true); err != nil {
			return nil, err
		}
	}
	r.WakeAuto()
	return r.autoConfigSnapshot(core)
}

func optionalBool(value string) (*bool, error) {
	value = strings.TrimSpace(strings.ToLower(value))
	if value == "" {
		return nil, nil
	}
	if value != "true" && value != "false" {
		return nil, errors.New("布尔字段只能是 true 或 false")
	}
	result := value == "true"
	return &result, nil
}

func parseAutoConfigTime(value string, loc *time.Location) (int64, error) {
	if parsed, err := time.Parse(time.RFC3339, value); err == nil {
		return parsed.UnixMilli(), nil
	}
	parsed, err := time.ParseInLocation("2006-01-02 15:04", value, loc)
	if err != nil {
		return 0, err
	}
	return parsed.UnixMilli(), nil
}
