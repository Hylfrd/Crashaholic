package tui

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/Hylfrd/Crashaholic/internal/autonomy"
	"github.com/Hylfrd/Crashaholic/internal/contest"
	"github.com/Hylfrd/Crashaholic/internal/project"
	"github.com/Hylfrd/Crashaholic/internal/runtime"
	"github.com/Hylfrd/Crashaholic/internal/service"
	"github.com/Hylfrd/Crashaholic/internal/settings"
)

type board struct {
	Options    runtime.Options
	Summary    runtime.ProjectUsage
	Auto       *autoBoard
	Phase      string
	Name, Mode string
	Paused     bool
	Topics     []topic
}

func (b board) active() bool {
	if b.Auto != nil {
		return b.Auto.Phase == "running"
	}
	return b.Options.InWindow(b.Mode)
}

type autoBoard struct {
	Provider              string
	Phase                 string
	Error                 string
	DeadlineMS            int64
	RemainingSeconds      int64
	Score                 int
	TotalScore            int
	CorrectFlags          int
	TotalFlags            int
	HintsUsed             int
	ActiveEnvironments    int
	RunningWorkers        int
	MaxEnvironments       int
	MaxSolvers            int
	DefaultCompletionRule string
	DefaultHintLimit      int
}

type autoTopic struct {
	Completed        bool
	ProviderComplete bool
	CompletionRule   string
	FlagCount        int
	CorrectFlagCount int
	Score            int
	TotalScore       int
	HintLimit        int
	HintsUsed        int
	ContainerStatus  string
	Addresses        []string
}

type topic struct {
	Tokens                                        int64
	SolverLimit                                   int
	ID, Name, Category, Flag, FlagStatus, Writeup string
	TaskState                                     string
	Calls                                         int64
	Version                                       int
	Parents, Results                              map[string]string
	NoReport                                      bool
	Reviewable                                    bool
	Unlinked                                      bool
	Sessions                                      []session
	Environment                                   *project.EnvironmentSlot
	Checkpoint                                    project.CommandCheckpointSummary
	Auto                                          *autoTopic
}

type session struct {
	runtime.SessionTokens
	ID, Role, State string
	Pending         int
	ExecutionMode   string
}

type line struct {
	Label, Text   string
	sessionID     string
	action        historyAction
	tool          toolActivity
	messageKey    int64
	messageOpen   bool
	messageAck    bool
	messageNotice bool
	messageLabel  string
	messageText   string
	messageFold   string
}

type historyAction struct {
	Kind, TargetID, Copy, Filename string
}

func actionFromHistory(row service.HistoryEntry) historyAction {
	return historyAction{
		Kind: row.ActionKind, TargetID: row.ActionTargetID,
		Copy: row.ActionCopy, Filename: row.ActionFilename,
	}
}

type backend struct {
	client service.Client
	id     string
	cfg    settings.Config
}

func (b *backend) call(q service.Request, dst any) error {
	q.Project = b.id
	return b.client.Call(q, dst)
}

func (b *backend) exportArtifact(id string) (project.ArtifactDownload, error) {
	var out project.ArtifactDownload
	err := b.call(service.Request{Action: "artifact-export", ArtifactID: id}, &out)
	return out, err
}

func (b *backend) exportArtifactPath(sessionID, path string) (project.ArtifactDownload, error) {
	var out project.ArtifactDownload
	err := b.call(service.Request{
		Action: "artifact-export", ArtifactPath: path,
		Command: service.Command{Session: sessionID},
	}, &out)
	return out, err
}

func (b *backend) snapshot() (board, error) {
	var encoded json.RawMessage
	if err := b.call(service.Request{Action: "snapshot"}, &encoded); err != nil {
		return board{}, err
	}
	var header struct {
		Project project.Info `json:"project"`
	}
	if err := json.Unmarshal(encoded, &header); err != nil {
		return board{}, err
	}
	if header.Project.Mode == "auto" {
		return autoSnapshot(encoded)
	}
	var raw struct {
		Project    project.Info
		Options    runtime.Options
		Usage      map[string]runtime.SessionTokens
		Summary    runtime.ProjectUsage `json:"summary"`
		Main       []runtime.SessionState
		Flags      []project.Flag
		Challenges []struct {
			Challenge        project.Challenge
			TaskState        string `json:"task_state"`
			Sessions         []runtime.SessionState
			ModelCalls       int64                            `json:"model_calls"`
			WriteupState     string                           `json:"writeup_state"`
			SubmissionStatus string                           `json:"submission_status"`
			EnvironmentSlot  *project.EnvironmentSlot         `json:"environment_slot"`
			Checkpoint       project.CommandCheckpointSummary `json:"checkpoint"`
		}
	}
	if err := json.Unmarshal(encoded, &raw); err != nil {
		return board{}, err
	}
	info, opts, usage := raw.Project, raw.Options, raw.Usage
	view := board{Name: info.Name, Mode: info.Mode, Options: opts, Summary: raw.Summary, Paused: opts.Paused}
	phase := service.ProjectState{Info: info, Options: opts}
	team := func(states []runtime.SessionState) []session {
		out := make([]session, len(states))
		for i, s := range states {
			if s.State == "running" {
				phase.Running++
			}
			phase.Queued += s.Pending
			u := usage[s.ID]
			if u.Role == "" && usage != nil {
				u.Role = s.Role
				usage[s.ID] = u
			}
			cfg := b.cfg.WithSessionModel(s.Role, u.Active)
			model := cfg.Models[cfg.Agents[s.Role].Model]
			if u.Model != "" && u.Model != model.Name {
				u.Context = 0
			}
			u.Model = model.Name
			u.Window = b.cfg.WindowK(s.Role) * 1000
			if u.Active != "" {
				u.Window = cfg.WindowK(s.Role) * 1000
			}
			out[i] = session{SessionTokens: u, ID: s.ID, Role: s.Role, State: s.State, Pending: s.Pending,
				ExecutionMode: s.ExecutionMode}
		}
		return out
	}
	view.Topics = append(view.Topics, topic{ID: info.MainID, Name: "Main", Sessions: team(raw.Main)})
	// Prefer an accepted flag over a later candidate. A rejected candidate
	// must not hide a still-pending submission.
	flags := make(map[string]project.Flag)
	for _, f := range raw.Flags {
		prev := flags[f.ChallengeID]
		if prev.Status != "ACCEPTED" && (f.Status != "REJECTED" || prev.ID == "" || prev.Status == "REJECTED") {
			flags[f.ChallengeID] = f
		}
	}
	for _, item := range raw.Challenges {
		c := item.Challenge
		f := flags[c.ID]
		reviewable := false
		if f.Status == "UNKNOWN" {
			rec, ok := contest.ReviewableReceipt(f.Receipt)
			reviewable = ok && rec.ReviewedBy == ""
		}
		parents, results := map[string]string{}, map[string]string{}
		states := item.Sessions
		var tokens int64
		var limit int
		for _, s := range states {
			tokens += usage[s.ID].Total
			limit = max(limit, s.SolverLimit)
			parents[s.ID] = s.Parent
			results[s.ID] = s.Result
			if s.Result == "" {
				if s.CurrentScope != "" {
					results[s.ID] = s.CurrentScope
				} else if s.InitialScope != "" {
					results[s.ID] = s.InitialScope
				}
			}
		}
		view.Topics = append(view.Topics, topic{
			Tokens: tokens, SolverLimit: limit,
			Version: c.Version, Parents: parents, Results: results, NoReport: !opts.Writeups,
			ID: c.ID, Name: c.Name, Category: c.Category, Flag: f.Value, FlagStatus: f.Status,
			Reviewable: reviewable, Unlinked: item.SubmissionStatus == "unlinked",
			Calls: item.ModelCalls, Writeup: item.WriteupState, TaskState: item.TaskState,
			Sessions: team(states), Environment: item.EnvironmentSlot, Checkpoint: item.Checkpoint,
		})
	}
	if view.Summary.Sessions == 0 && len(usage) > 0 {
		view.Summary = runtime.SummarizeSessions(usage)
	}
	view.Phase = phase.State()
	return view, nil
}

func autoSnapshot(encoded json.RawMessage) (board, error) {
	var raw struct {
		Project    project.Info
		Auto       autonomy.Status
		Challenges []autonomy.ChallengeProgress
		Sessions   []autonomy.SessionRecord
	}
	if err := json.Unmarshal(encoded, &raw); err != nil {
		return board{}, err
	}
	status := raw.Auto
	view := board{
		Name: raw.Project.Name, Mode: raw.Project.Mode, Phase: autoPhase(status.Phase),
		Auto: &autoBoard{
			Provider: status.Provider, Phase: status.Phase, Error: status.LastError,
			DeadlineMS:       status.DeadlineMS,
			RemainingSeconds: status.RemainingSeconds,
			Score:            status.Score, TotalScore: status.TotalPossibleScore,
			CorrectFlags: status.CorrectFlags, TotalFlags: status.TotalFlags,
			HintsUsed: status.HintsUsed, ActiveEnvironments: status.ActiveEnvironments,
			RunningWorkers:  status.RunningWorkers,
			MaxEnvironments: status.MaxEnvironments, MaxSolvers: status.MaxSolvers,
			DefaultCompletionRule: status.DefaultCompletionRule,
			DefaultHintLimit:      status.DefaultHintLimit,
		},
	}
	convert := func(record autonomy.SessionRecord) session {
		return session{ID: record.ID, Role: record.Role, State: autoSessionState(record.Status), Pending: record.Pending}
	}
	mainSessions := []session{}
	byChallenge := map[string][]session{}
	for _, record := range raw.Sessions {
		if record.Role == "main" {
			mainSessions = append(mainSessions, convert(record))
			continue
		}
		byChallenge[record.ChallengeID] = append(byChallenge[record.ChallengeID], convert(record))
	}
	mainID := raw.Project.MainID
	if len(raw.Sessions) > 0 && raw.Sessions[0].Role == "main" {
		mainID = raw.Sessions[0].ID
	}
	view.Topics = append(view.Topics, topic{ID: mainID, Name: "Main", Sessions: mainSessions})
	for _, challenge := range raw.Challenges {
		accepted := max(challenge.CorrectFlagCount, challenge.AcceptedFlags)
		complete := autoComplete(challenge, accepted)
		taskState := "idle"
		switch {
		case complete:
			taskState = "complete"
		case challenge.ContainerStatus == "pending":
			taskState = "environment_starting"
		}
		for _, solver := range byChallenge[challenge.ExternalID] {
			if solver.State == "running" || solver.State == "queued" {
				taskState = "running"
				break
			}
		}
		name := challenge.Name
		if name == "" {
			name = challenge.ExternalID
		}
		category := strings.TrimSpace(challenge.Difficulty)
		if category == "" {
			category = status.Provider
		}
		view.Topics = append(view.Topics, topic{
			ID: challenge.ExternalID, Name: name, Category: category, TaskState: taskState,
			NoReport: true, Sessions: byChallenge[challenge.ExternalID],
			Auto: &autoTopic{
				Completed: complete, ProviderComplete: challenge.IsCompleted,
				CompletionRule: challenge.CompletionRule, FlagCount: challenge.FlagCount,
				CorrectFlagCount: accepted, Score: challenge.CumulativeScore, TotalScore: challenge.TotalScore,
				HintLimit: challenge.HintLimit, HintsUsed: challenge.HintsUsed,
				ContainerStatus: challenge.ContainerStatus,
				Addresses:       append([]string(nil), challenge.Addresses...),
			},
		})
	}
	return view, nil
}

func autoComplete(challenge autonomy.ChallengeProgress, accepted int) bool {
	known := max(accepted, challenge.CorrectFlagCount)
	switch challenge.CompletionRule {
	case "any":
		return known > 0 || challenge.IsCompleted
	case "all":
		return challenge.FlagCount > 0 && known >= challenge.FlagCount
	default:
		return challenge.IsCompleted
	}
}

func autoPhase(phase string) string {
	switch phase {
	case "prepared":
		return "待开始"
	case "running":
		return "运行中"
	case "completed":
		return "已完成"
	case "deadline":
		return "已到时"
	case "stopped":
		return "已停止"
	case "failed":
		return "失败"
	default:
		return phase
	}
}

func autoSessionState(status string) string {
	switch status {
	case "queued", "running", "completed", "failed":
		return status
	default:
		return "idle"
	}
}

func (b *backend) history(id, profile string, board board, expanded bool, messageFold ...map[int64]bool) ([]line, turnProgress, error) {
	role, _, _ := strings.Cut(id, "-")
	var rows []service.HistoryEntry
	if err := b.call(service.Request{Action: "history", Command: service.Command{Session: id}}, &rows); err != nil {
		return nil, turnProgress{}, err
	}
	out, progress := renderHistory(rows, role, board, expanded, messageFold...)
	if progress.queued > 0 {
		if _, err := b.cfg.WithSessionModel(role, profile).Model(role); err != nil {
			out = append(out, line{Label: "系统", Text: "消息已排队，" + err.Error()})
		}
	}
	return out, progress, nil
}

func renderHistory(rows []service.HistoryEntry, role string, board board, expanded bool, messageFold ...map[int64]bool) ([]line, turnProgress) {
	var out []line
	notices := make(map[int64]bool)
	hidden := make(map[int64]bool)
	overrides := map[int64]bool(nil)
	if len(messageFold) > 0 {
		overrides = messageFold[0]
	}
	messageOpen := func(key int64) bool {
		if open, ok := overrides[key]; ok {
			return open
		}
		return expanded
	}
	var progress turnProgress
	for _, row := range rows {
		key, pos, detail := row.ID, row.Position, row.Detail
		x := line{Label: row.Label, Text: row.Text, sessionID: row.SessionID, action: actionFromHistory(row)}
		if pos == 3 {
			progress.update(row)
			continue
		}
		if pos == 4 {
			if key == progress.id {
				progress.retry = ""
			}
			if hidden[key] {
				continue
			}
			progress.actions++
			id := row.ActivityID
			x.tool = toolActivity{
				turn: key, id: id, state: detail, elapsed: toolDuration(row),
				instruction: row.Instruction, result: row.Result,
			}
		}
		if pos == 7 {
			x.Text = "重试 " + detail + "  " + row.Text
			if key == progress.id && row.StartedMS >= progress.startedMS {
				progress.retry = detail
			}
		}
		if pos == 5 {
			// These are actual dispatch/attachment receipts, not model replies
			// or the internal receipt-review instruction at position zero.
			x.Label = "项目进度"
		}
		if pos == 2 {
			x = inboxLine(x.Label, x.Text, detail)
			x.sessionID = row.SessionID
			x.action = actionFromHistory(row)
			if x.action.Kind == project.ActionCopyFlag && row.EventKind != "flag_found" && x.action.Copy != "" {
				x.Text += "  " + x.action.Copy
			}
		}
		if pos == 0 && (x.Label == "项目回执" || x.Label == "会话消息" || x.Label == "会话回报" || x.Label == "会话委派" || x.Label == "系统") {
			notice := x.Label != "系统"
			if notice {
				notices[key] = true
			}
			original := x
			x.messageKey, x.messageNotice, x.messageOpen = key, notice, messageOpen(key)
			x.messageLabel, x.messageText = original.Label, original.Text
			if !x.messageOpen {
				x.Label = "简讯"
				if notice && original.Label == "项目回执" {
					x.Text = "来自项目的回执通知"
				} else if notice {
					x.Text = board.notice(original)
				} else {
					x.Text = systemNotice(original.Text)
				}
				x.messageFold = x.Text
				// Hide only the matching successful Main acknowledgement and
				// internal tool activity. User replies and errors can interleave
				// with multiple background turns.
				if notice {
					hidden[key] = role == "main"
				}
			}
		}
		if pos == 1 && notices[key] && x.Label == "Main" {
			// Keep the acknowledgement in memory so a click can reveal or
			// hide it immediately, but hide it while the parent notice is
			// folded in Main. User replies and errors stay untouched.
			x.messageKey, x.messageAck = key, true
			x.messageOpen = messageOpen(key) || role != "main"
		}
		if pos == 0 && detail == "queued" {
			progress.queued++
		}
		if pos == 0 && detail == "running" {
			progress.id, progress.startedMS = key, row.StartedMS
			progress.folded = x.Label == "简讯" && role == "main"
		}
		// Inline delivery is not execution. Keep its acknowledgement on
		// the original message, not as a separate assistant response.
		if pos == 0 && x.Label == "你" {
			switch detail {
			case "queued":
				x.Label = "你 · 已排队"
			case "running":
				x.Label = "你 · 处理中"
			case "delivered":
				x.Label = "你 · 已送达"
			}
		}
		out = append(out, x)
	}
	return out, progress
}

func systemNotice(text string) string {
	lines := strings.Split(strings.TrimSpace(text), "\n")
	if len(lines) == 0 {
		return "系统消息"
	}
	header := strings.TrimSpace(lines[0])
	if strings.HasPrefix(header, "[自动接题批次 ") && strings.HasSuffix(header, "]") {
		id := strings.TrimSuffix(strings.TrimPrefix(header, "[自动接题批次 "), "]")
		if len(id) > 8 {
			id = id[:8] + "…"
		}
		count := 0
		for _, line := range lines[1:] {
			if strings.HasPrefix(strings.TrimSpace(line), "- external_id=") {
				count++
			}
		}
		if count > 0 {
			return fmt.Sprintf("自动接题批次 %s · %d 道题", id, count)
		}
		return "自动接题批次 " + id
	}
	if strings.HasPrefix(header, "[") {
		if end := strings.IndexByte(header, ']'); end > 1 {
			header = header[1:end]
		}
	}
	if header == "" {
		return "系统消息"
	}
	return header
}

func (b board) notice(l line) string {
	header, _, _ := strings.Cut(l.Text, "\n")
	prefix := map[string]string{"会话消息": "[会话消息，来源 ", "会话回报": "，成员 ", "会话委派": "[委派来源 "}[l.Label]
	_, tail, _ := strings.Cut(header, prefix)
	id, _, _ := strings.Cut(tail, "，")
	sender := "其他会话"
	for i, t := range b.Topics {
		for j, s := range t.Sessions {
			if s.ID != id || id == "" {
				continue
			}
			sender = memberName(t, j)
			if i != 0 {
				sender += " / " + strings.Join(strings.Fields(t.Name), " ")
			}
		}
	}
	kind := strings.TrimPrefix(l.Label, "会话")
	if strings.Contains(header, "，状态 blocked，") {
		kind = "回报（受阻）"
	}
	return "来自 " + sender + " 的" + kind
}

func displayRole(role string) string {
	if role == "" {
		return "系统"
	}
	switch role {
	case "gpt_helper":
		return "GPT Helper"
	case "gemini_helper":
		return "Gemini Helper"
	}
	return strings.ToUpper(role[:1]) + role[1:]
}

func inboxLine(kind, name, detail string) line {
	switch kind {
	case "flag_found":
		return line{Label: "Flag", Text: name + "  " + detail}
	case "writeup_ready":
		return line{Label: "Writeup", Text: name + "  报告已发布"}
	case "flag_delivered":
		return line{Label: "Main", Text: name + "  已保存，尚未提交平台"}
	case "flag_submitting":
		return line{Label: "Main", Text: name + "  正在提交"}
	case "flag_accepted":
		return line{Label: "Main", Text: name + "  已通过"}
	case "flag_rejected":
		return line{Label: "Main", Text: name + "  未通过"}
	case "flag_unknown":
		return line{Label: "Main", Text: name + "  提交结果未知，未重复提交"}
	default:
		return line{Label: "系统", Text: kind + "  " + detail}
	}
}
