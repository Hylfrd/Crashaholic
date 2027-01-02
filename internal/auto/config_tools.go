package auto

import (
	"errors"
	"fmt"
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
			"读取 Auto 项目的全部运行配置：当前时间、平台候选与当前绑定、时区、起止时间及可读格式、运行窗口状态、Writeup/搜索/Helper 开关、自动接题上限、容器容量、兼容租约时长和两轮动态调度的第一轮单容器时长。",
			nil,
			func(runtime.ToolArgs) (any, error) { return r.autoConfigSnapshot(core) },
		),
		runtime.NewTool(
			"auto_configure",
			"Main 自主修改 Auto 项目运行配置；不需要用户确认。可改平台、时区、开始/结束时间、Writeup、网络搜索、GPT/Gemini Helper、自动接题上限、容器容量、兼容租约秒数和第一轮单容器分钟数，以及直接启动或停止项目。first_round_minutes>0 启用两轮动态容器；0 关闭并保留旧 lease 行为。只改传入字段；时间支持 RFC3339 或按项目时区解释的 YYYY-MM-DD HH:MM。",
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
				runtime.IntegerField("first_round_minutes", "可选：两轮动态容器的第一轮单容器分钟数；0 表示关闭动态机制并沿用兼容租约。", 0, 1440, true),
				runtime.OptionalChoiceField("run_state", "可选：keep 不额外启停，start 启动，stop 停止。", "keep", "start", "stop"),
			},
			func(a runtime.ToolArgs) (any, error) { return r.autoConfigure(core, a) },
		),
	}
}

func (r *Runtime) autoConfigSnapshot(core *runtime.Engine) (map[string]any, error) {
	o, err := core.Options()
	if err != nil {
		return nil, err
	}
	maxEnv, leaseMS, firstRoundMS, err := core.EnvironmentPolicySettings()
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
		"first_round_ms":                 firstRoundMS,
		"first_round_seconds":            firstRoundMS / 1000,
		"first_round_minutes":            firstRoundMS / 60000,
		"container_capacity_configured":  maxEnv > 0,
		"container_lease_expiry_enabled": leaseMS > 0,
		"first_round_enabled":            firstRoundMS > 0,
	}, nil
}

func (r *Runtime) autoConfigure(core *runtime.Engine, a runtime.ToolArgs) (any, error) {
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
	maxEnv, leaseMS, firstRoundMS, err := core.EnvironmentPolicySettings()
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
	if text := strings.TrimSpace(a["first_round_minutes"]); text != "" {
		value, parseErr := strconv.ParseInt(text, 10, 64)
		if parseErr != nil || value < 0 || value > 1440 {
			return nil, errors.New("first_round_minutes 必须在 0-1440 之间")
		}
		firstRoundMS, envChanged = value*60_000, true
	}
	runState := strings.TrimSpace(a["run_state"])
	if runState == "" {
		runState = "keep"
	}
	if runState != "keep" && runState != "start" && runState != "stop" {
		return nil, errors.New("run_state 只能是 keep、start 或 stop")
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
		if err := core.ConfigureEnvironmentPolicySettings(maxEnv, leaseMS, firstRoundMS); err != nil {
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
