# 项目运行与终端控制

在 Ubuntu 的安装目录运行 `./ctfagent`。同一数据根目录只允许一个后台服务。已启动时，新终端连接该服务；首次启动时，程序自行拉起服务。服务持有项目锁、数据库、轮次队列和临时预览。关闭终端不等于停止服务；关闭 WSL、系统重启或进程异常退出都会停止它。

| 操作 | 影响 |
| --- | --- |
| 首页 Esc | 只退出客户端，正在运行的项目继续 |
| 项目内 P | 切换该项目，不影响其他项目 |
| 首页选中已暂停项目后按 Delete，或在项目设置按 Ctrl+D | 核对项目名，Y 确认永久删除，Enter 或 Esc 取消 |
| 首页 X → Y | 停止该目录的后台和所有项目，退出当前界面；Enter、Esc 取消 |
| `./ctfagent service status` | 查看 PID、项目状态、执行轮次与排队消息，不启动服务 |
| `./ctfagent service stop` | 有序停止后台，保留记录 |
| `./ctfagent service start` | 启动或复用后台，不打开界面 |

“执行”统计运行中的会话轮次；“排队”统计待处理消息，同一会话可能有多条。二者都不是进程数。停止后台后，正在执行的轮次记为中断，不重放原请求。排队消息保留，重新启用项目后可以继续处理。后台冷启动时项目暂停；重新打开界面不会改变已经运行的项目。

## 运行策略

- 手动项目：向 Main 发送有效消息或附件时自动恢复。单独暂停、取消的题目不随之恢复。打开项目、读取状态、内部通知都不会开启项目。
- 自动项目：S 设置项目服务和完整起止时间，保存后按 P 启用赛程。未开始时待命，结束后停止调度。修改赛程或服务后需再次启用。Main 仍可答复用户，发消息不启用赛程。后台重启后也需按 P。
- 手动和自动项目均可登记本地材料。外部平台原件由对应适配器维护。本地交付与平台确认分开计数。查询目录不代表已导入，发送消息不代表对方已执行。
- 界面显示实际的等待时间、当前工具名和已经收到的公开回复。非流式模型只在回复到达时显示正文。H 切换内部消息的展开状态。

## Main 的边界

项目配置属于用户。Main 的概览与详情分开：`project_status`、`project_usage`、`conversation_list`、`conversation_get`、`session_list`、`session_status`、`session_history`、`project_events`、`inbox` 和 `delivery_history`。列表默认从最新一条开始，续页传 `next_before` 到 `before`。历史仅提供用户消息、交接和回复，不包含隐藏推理。

直接用户轮提供 `conversation_create`、`conversation_update`、`conversation_control`。Main 的文件接口按题号读取 source 和 shared。项目启停、赛程、模型、并发和工具配置不作为 Main 管理工具提供。项目 MCP 按本轮来源、运行窗口及平台可用方法动态装配；提交及回执仍由既有交付流程管理。

## 比赛 MCP

首页按 S → 比赛 MCP，选择 HTTP 服务后直接编辑 Token，回车保存，留空回车清除。输入以圆点显示。Token 绑定当前地址，单独保存在 config/private，不写入 mcp.toml，也不读取 HTTP 服务旧的环境变量。更换地址后需要重新填写。

## 消息、平台与赛程

同一 Main 的用户对话正在执行时，文字追问可以在下一次模型请求边界追加。没有后续请求或响应中断时，未确认的消息仍在队列中。上传批次不并入前一轮；内部回报也不会取得用户轮的工具。界面中的“已送达”仅表示模型已接收。收件箱按事件编号持久化已读标记；`inbox(filter="unread")` 只查询，`inbox_ack(event_id=…)` 确认单条，不影响其他题目。

手动及自动项目绑定 MCP 后都可查目录。读取 `discover_contest` 可以区分平台列出的工具、本轮可用别名、未开放原因、适配问题和连接失败。对指定题号的导入与普通目录查询分开；手动项目保存来源不会自动授权平台交付。

自动项目进入有效赛程后，即使没有本地题目，也会按设置间隔检查明确声明只读的目录和公开公告。首次非空快照及后续变化通知 Main；重复结果不唤醒模型。查询失败保留上次成功快照，持续故障不重复发相同通知。S 面板显示检查时间、变化时间和异常。`platform_updates` 读取本地快照，不发起网络请求。仅汇报变化的轮次没有外部操作工具，目录变化不会直接创建题目。

## 代码入口

| 位置 | 职责 |
| --- | --- |
| `internal/service` | 单实例、客户端连接、生命周期和进程状态 |
| `internal/runtime/policy.go` | 运行窗口、P 键、赛程和项目设置 |
| `internal/runtime/intake.go`、`sessions.go` | 材料版本、会话创建及停止 |
| `internal/runtime/messages.go`、`mailbox.go`、`live_mail.go` | 持久化消息、已读记录和请求边界投递 |
| `internal/runtime/scheduler.go` | 优先级、并发限制、启动轮次 |
| `internal/runtime/main_tools.go`、`main_reads.go` | Main 的管理能力与分页读取 |
| `internal/contest/observe.go`、`internal/runtime/watch.go` | 只读目录和公告、持久化快照、变化通知 |
| `internal/runtime/competition.go`、`delivery.go`、`receipt.go` | 交付记录、回执、版本校验与报告 |
