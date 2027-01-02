package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Autumn-27/norma/tool"
	"github.com/Hylfrd/Crashaholic/internal/contest"
)

type platformBindingGuard struct {
	tool.CoreTool
	runtime *Engine
	server  string
	method  string
	version string
}

func (g *platformBindingGuard) Call(ctx context.Context, raw json.RawMessage, tc *tool.ToolContext) (tool.Result, error) {
	if g.version != "" && g.runtime.platformVersion(g.server) != g.version {
		return tool.Errorf("平台接入描述已更新，请在下一条 Main 回合重新 discover_contest 后再调用"), nil
	}
	if submission, bound, err := g.runtime.submissionBinding(g.server); err == nil && bound && submission.Method == g.method {
		return tool.Errorf("该方法已绑定为 Flag 提交接口，请调用 submit_flag；原始方法不再允许重复执行"), nil
	}
	if hint, bound, err := g.runtime.hintBinding(g.server); err == nil && bound && hint.Method == g.method {
		return tool.Errorf("该方法已绑定为 Hint 接口，请调用 redeem_hint"), nil
	}
	return g.CoreTool.Call(ctx, raw, tc)
}

func (r *Engine) bindEventSourceTool(server string, discovery contest.Discovery) tool.CoreTool {
	return spec("bind_event_source",
		"为没有原生 sync_events 的平台绑定只读题目列表操作。method 必须明确声明 readOnlyHint=true；items_path/id_path/name_path/difficulty_path/hidden_path/next_path 都是返回 JSON Pointer，空字符串表示根对象。arguments_json 是该只读操作的基础参数；存在分页时写 next_path 和 cursor_argument。绑定后 Engine 会轮询并自动生成本地事件，不再需要同名的专用适配器。",
		[]field{
			{name: "method"},
			{name: "arguments_json", optional: true},
			{name: "items_path", optional: true},
			{name: "id_path"},
			{name: "name_path", optional: true},
			{name: "difficulty_path", optional: true},
			{name: "hidden_path", optional: true},
			{name: "next_path", optional: true},
			{name: "cursor_argument", optional: true},
		}, func(a args) (any, error) {
			return r.bindEventSource(server, discovery, a)
		})
}

func (r *Engine) enqueuePlatformSourceSetup(server string) error {
	main, err := r.P.Session(r.P.Info.MainID)
	if err != nil {
		return err
	}
	message := "[平台接入待绑定]\n当前平台没有原生事件流，也没有可用的题目快照绑定。请用本轮只读工具核对真实 schema：选择一个明确声明 readOnlyHint=true 且非破坏性的题目列表操作，调用 bind_event_source 设置 items_path、id_path、name_path 和真实分页字段。若文档/profile 已明确给出这些字段，直接绑定；无法确认时报告缺失信息，不要猜，也不要调用变更接口。"
	_, err = r.enqueuePriority(main, message, "platform-setup:source:"+server, 85)
	if err == nil {
		r.signal()
	}
	return err
}

func (r *Engine) bindEventSource(server string, discovery contest.Discovery, a args) (any, error) {
	method := strings.TrimSpace(a["method"])
	def, ok := findContestTool(discovery, method)
	if !ok {
		return nil, errors.New("当前平台工具清单中没有该方法")
	}
	if def.Annotations["readOnlyHint"] != true || def.Annotations["destructiveHint"] == true {
		return nil, errors.New("题目快照必须绑定明确声明 readOnlyHint=true 且非破坏性的操作")
	}
	argsText := strings.TrimSpace(a["arguments_json"])
	if argsText == "" {
		argsText = "{}"
	}
	if len(argsText) > 64<<10 {
		return nil, errors.New("arguments_json 不能超过 64 KiB")
	}
	arguments, err := decodeObject(argsText)
	if err != nil {
		return nil, errors.New("arguments_json 必须是 JSON 对象")
	}
	idPath := strings.TrimSpace(a["id_path"])
	if idPath == "" {
		return nil, errors.New("id_path 不能为空")
	}
	paths := map[string]string{
		"items_path": strings.TrimSpace(a["items_path"]), "id_path": idPath,
		"name_path":       strings.TrimSpace(a["name_path"]),
		"difficulty_path": strings.TrimSpace(a["difficulty_path"]),
		"hidden_path":     strings.TrimSpace(a["hidden_path"]),
		"next_path":       strings.TrimSpace(a["next_path"]),
	}
	for label, path := range paths {
		if path == "" {
			continue
		}
		if _, err := pointerTokens(path); err != nil {
			return nil, fmt.Errorf("%s 必须是 JSON Pointer", label)
		}
	}
	nextPath := paths["next_path"]
	cursorArgument := strings.TrimSpace(a["cursor_argument"])
	if nextPath != "" {
		if cursorArgument == "" {
			return nil, errors.New("next_path 需要 cursor_argument")
		}
		if err := validateInputPointer(def, "/"+cursorArgument, "cursor_argument"); err != nil {
			return nil, err
		}
	} else if cursorArgument != "" {
		return nil, errors.New("cursor_argument 只应与 next_path 一起设置")
	}
	covered := map[string]bool{}
	for key := range arguments {
		covered[key] = true
	}
	if cursorArgument != "" {
		covered[cursorArgument] = true
	}
	if err := validateRequiredInputCoverage(def, covered, "snapshot"); err != nil {
		return nil, err
	}
	rawArgs, _ := json.Marshal(arguments)
	now := time.Now().UnixMilli()
	if _, err := r.P.DB.Exec(`INSERT INTO platform_sources
 (server,method,arguments,items_path,id_path,name_path,difficulty_path,hidden_path,next_path,cursor_argument,updated_ms)
 VALUES(?,?,?,?,?,?,?,?,?,?,?)
 ON CONFLICT(server) DO UPDATE SET method=excluded.method,arguments=excluded.arguments,
 items_path=excluded.items_path,id_path=excluded.id_path,name_path=excluded.name_path,
 difficulty_path=excluded.difficulty_path,hidden_path=excluded.hidden_path,next_path=excluded.next_path,
 cursor_argument=excluded.cursor_argument,updated_ms=excluded.updated_ms`,
		server, method, string(rawArgs), paths["items_path"], paths["id_path"], paths["name_path"],
		paths["difficulty_path"], paths["hidden_path"], nextPath, cursorArgument, now); err != nil {
		return nil, err
	}
	r.signal()
	pulse(r.platformWake)
	return map[string]any{
		"server": server, "method": method, "bound": true,
		"items_path": paths["items_path"], "id_path": idPath,
		"name_path": paths["name_path"], "difficulty_path": paths["difficulty_path"],
		"hidden_path": paths["hidden_path"],
		"next_path":   nextPath, "cursor_argument": cursorArgument,
		"message": "已绑定只读题目快照；Engine 会先生成全量事件，之后只发送变化项和消失项。",
	}, nil
}
