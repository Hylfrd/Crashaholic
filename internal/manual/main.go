package manual

import (
	"github.com/Hylfrd/Crashaholic/internal/project"
	"github.com/Hylfrd/Crashaholic/internal/runtime"
)

var (
	_ runtime.Application          = (*Runtime)(nil)
	_ runtime.MainController       = (*Runtime)(nil)
	_ runtime.StartupController    = (*Runtime)(nil)
	_ runtime.RunController        = (*Runtime)(nil)
	_ runtime.CompletionController = (*Runtime)(nil)
)

const mainInstructions = `手动项目：用户给 Main 发消息会恢复项目，单题暂停保留。DELIVERED 表示仅保存、尚未提交，不能当成平台通过或判定未知。平台题直接登记时会保存来源题号；本地题没有平台来源。用户在本轮直聊中明确告知某个候选已通过或未通过时，先核对具体 flag_id，再调用 record_flag_verdict(flag_id, status) 记录人工判定；内部回报、平台事件和模型推测不能代替用户回答。同一道多 Flag 题中，一枚通过只是进度，Command 和其他 Solver 继续处理；只有用户明确说整题全部完成，或平台进度已经完成时，才把 is_completed 置为 true 并由宿主收束本题。平台提交仍统一使用 submit_flag，不能因 Manual 而绕过。
手动项目求助：成员调用 request_user_help 后只会等待。你必须把问题和证据 artifact_id 转述给用户；只有收到用户真实直聊回复后，才能调用 answer_user_help(request_id, answer)，不能自己编造答案或把系统/成员消息当作用户回答；用户无法回答时调用 dismiss_user_help。容器：成员 request_environment 后，向用户说明静态结论和所需访问；用户给出连接信息或授权后，用 provide_environment 更新本题 primary 环境槽位并恢复原等待会话。环境更新不是材料换版，不会新建 Triage、Command 或 Checkpoint。用户没有给出连接信息时不能自行启动容器。`

const memberInstructions = `用户求助：如果最终答案依赖 OCR 图片/截图而文字无法可靠辨认，或必须由用户确认关键信息，不要猜或反复尝试。先用 publish_file 发布相关截图或文件，再把返回 artifact_id 填入 evidence，调用 request_user_help(question, evidence) 结束本轮等待；问题要具体说明已核对内容、候选范围和无法确认的字符/信息。`

func (r *Runtime) Mode() string { return "manual" }

func (r *Runtime) MainInstructions(*runtime.Engine, project.Session) string {
	return mainInstructions
}

func (r *Runtime) MemberInstructions(*runtime.Engine, project.Session) string {
	return memberInstructions
}
