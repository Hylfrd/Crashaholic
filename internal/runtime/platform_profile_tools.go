package runtime

import (
	"context"
	"encoding/json"

	"github.com/Autumn-27/norma/permission"
	"github.com/Autumn-27/norma/tool"
	"github.com/Hylfrd/Crashaholic/internal/project"
	"github.com/Hylfrd/Crashaholic/internal/settings"
)

func (r *Engine) platformProfileTools(server string, s project.Session) []tool.CoreTool {
	kind, _ := settings.SplitPlatformKey(server)
	if kind != settings.AccessAPI && kind != settings.AccessSDK {
		return nil
	}
	get := spec("platform_profile_get",
		"读取当前项目已经保存的平台接入描述。该描述只包含操作、schema、请求模板和语义绑定，不包含 Token、密码或其他凭据值。",
		nil, func(args) (any, error) {
			profile, ok, err := r.platformProfile(server)
			if err != nil {
				return nil, err
			}
			if !ok {
				return map[string]any{"server": server, "configured": false, "transport": transportForKind(kind)}, nil
			}
			return map[string]any{"server": server, "configured": true, "profile": profile}, nil
		})
	set := tool.Build(tool.Spec{
		Name:        "platform_profile_set",
		Description: "把平台文档编译成版本化 platform profile 对象并保存。先依据真实文档列出每个可调用操作及 JSON Schema，再写清 HTTP method/path/query/headers/body 模板或 Python factory/call 模板；$arg 表示输入字段，$connection 仅表示 endpoint/token，$secret 引用 credentials 中声明的环境变量。可同时声明 snapshot、submission、hint、progress 语义绑定。无法确认的内容不要猜；成功后项目自动重新发现工具。",
		Schema: map[string]any{
			"type": "object", "additionalProperties": false, "required": []any{"profile"},
			"properties": map[string]any{"profile": map[string]any{
				"type": "object", "additionalProperties": true,
				"description": "version=1；transport=当前接入类型；包含 tools 与可选 bindings。",
			}},
		},
		Permissions: func(context.Context, json.RawMessage, permission.Context) permission.Decision {
			return permission.Allowed()
		},
		Run: func(_ context.Context, raw json.RawMessage, _ *tool.ToolContext) (tool.Result, error) {
			var request struct {
				Profile json.RawMessage `json:"profile"`
			}
			if json.Unmarshal(raw, &request) != nil || len(request.Profile) == 0 {
				return tool.Errorf("platform profile 参数无效"), nil
			}
			profile, digest, err := parsePlatformProfile(server, request.Profile)
			if err != nil {
				return tool.Errorf(err.Error()), nil
			}
			if err := r.savePlatformProfile(server, profile, digest); err != nil {
				return tool.Errorf(err.Error()), nil
			}
			key := "platform-setup:profile-ready:" + server + ":" + digest
			message := "[平台接入描述已保存]\n宿主已经重新发现该平台的全部操作。请先用 discover_contest 查看真实方法、schema、只读标记和本轮可调用名称；若 profile 已声明 snapshot/submission/hint 绑定，核对完整性即可，缺少但能够从文档/schema 明确确认的能力再用绑定工具补全。不要调用真实平台变更来试探语义。"
			if _, err := r.enqueuePriority(s, message, key, 90); err != nil {
				return tool.Errorf(err.Error()), nil
			}
			r.signal()
			pulse(r.platformWake)
			bindings := map[string]bool{
				"snapshot": profile.Bindings.Snapshot != nil, "submission": profile.Bindings.Submission != nil,
				"hint": profile.Bindings.Hint != nil, "progress": profile.Bindings.Progress != nil,
			}
			return tool.Text(marshal(map[string]any{
				"server": server, "configured": true, "digest": digest,
				"tools": len(profile.Tools), "bindings": bindings,
				"message": "profile 已保存；已排入下一条 Main 回合用于核对自动接入状态。",
			})), nil
		},
	})
	tools := []tool.CoreTool{get, set}
	if kind == settings.AccessAPI {
		tools = append([]tool.CoreTool{r.platformProbeTool(server)}, tools...)
	}
	return tools
}

func transportForKind(kind string) string {
	if kind == settings.AccessSDK {
		return "python"
	}
	return "http"
}

func profilePrompt(server string) string {
	kind, _ := settings.SplitPlatformKey(server)
	if kind != settings.AccessAPI && kind != settings.AccessSDK {
		return ""
	}
	return `
当前平台通过声明式 profile 接入。若尚未发现平台操作，或用户提供了新的 API/SDK 文档，先完整阅读文档，再用 platform_profile_set 写入 version=1 的 profile：
- 没有文档时先调用 platform_probe。它只读取已配置端点上的标准 OpenAPI/Swagger 元数据，不携带 Token、不调用业务接口。根据真实 operations、参数、请求体、响应和安全方案生成 profile；GET 不自动等于只读。探测不到机器可读文档或仍有歧义时，明确向用户索要技术文档，不要猜接口。
- 用户上传文档时用 list_uploads 找到 upload_ref，再用 read_attachment 按页读取；不要把截断预览当作完整依据。
- 每个操作必须带真实 name、description、input_schema、annotations；readOnlyHint=true 只用于文档明确保证无副作用的操作。
- HTTP 操作用 call.http，Python 操作用 call.python 与 factory/constructor。模板中的 {"$arg":"字段名"} 读取模型输入，{"$connection":"endpoint|token"} 读取连接信息；自定义凭据先在 credentials 声明 name+环境变量，再用 {"$secret":"name"} 引用。不得把 Token 或环境变量值写入 profile。
- bindings.snapshot 通过一个只读列表操作驱动 Auto 接题，可用 hidden_path 识别仍在列表中但已隐藏的题；bindings.submission 声明 flag/题号字段及 accepted/rejected/duplicate 判定；bindings.hint 声明 Hint 与真实成本；bindings.progress 把真实返回字段映射到总数、正确数、完成和分数。
- 容量只能来自文档/机器元数据中的显式限制，或在实际启动返回配额/并发冲突后，根据当时已占用的真实环境数学习并调用 auto_configure；不得按平台名称或常见习惯猜容量。
- 文档不足以确定认证、字段或副作用时保持该绑定为空，并在 discover_contest 后按真实 schema 补全。不要按名称或常见字段猜测。
`
}

func (r *Engine) enqueueProfileSetup(server string) error {
	kind, _ := settings.SplitPlatformKey(server)
	if kind != settings.AccessAPI && kind != settings.AccessSDK {
		return nil
	}
	if _, ok, err := r.platformProfile(server); err != nil || ok {
		return err
	}
	main, err := r.P.Session(r.P.Info.MainID)
	if err != nil {
		return err
	}
	message := "[平台接入待配置]\n当前项目选择了 API/Python SDK 平台，但尚未保存 platform profile。HTTP API 先调用 platform_probe 读取标准 OpenAPI/Swagger；再结合用户已提供的 API/SDK 文档生成并调用 platform_profile_set。探针没有发现文档或信息不足以确定认证、字段或副作用时，明确向用户索要技术文档，不要猜接口。"
	_, err = r.enqueuePriority(main, message, "platform-setup:profile:"+server, 90)
	if err != nil {
		return err
	}
	r.signal()
	return nil
}
