package tui

import (
	"strings"

	"github.com/Autumn-27/artex/internal/contest"
	"github.com/Autumn-27/artex/internal/project"
	"github.com/Autumn-27/artex/internal/runtime"
	"github.com/Autumn-27/artex/internal/service"
	"github.com/Autumn-27/artex/internal/settings"
)

type board struct {
	Options    runtime.Options
	Watch      *platformWatch
	Phase      string
	Tokens     int64
	Name, Mode string
	Paused     bool
	Topics     []topic
}

type platformWatch struct {
	Enabled       bool   `json:"enabled"`
	LastCheckedMS int64  `json:"last_checked_ms"`
	LastChangedMS int64  `json:"last_changed_ms"`
	Items         int    `json:"items"`
	Error         string `json:"error"`
}

type topic struct {
	Tokens                                        int64
	ID, Name, Category, Flag, FlagStatus, Writeup string
	Calls                                         int64
	Version                                       int
	Parents, Results                              map[string]string
	NoReport                                      bool
	Reviewable                                    bool
	Sessions                                      []session
}

type session struct {
	runtime.SessionTokens
	ID, Role, State string
	Pending         int
}

type line struct {
	Label, Text string
	tool        toolActivity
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

func (b *backend) snapshot() (board, error) {
	var raw struct {
		Project    project.Info
		Options    runtime.Options
		Watch      *platformWatch `json:"platform_watch"`
		Usage      map[string]runtime.SessionTokens
		Main       []runtime.SessionState
		Flags      []project.Flag
		Challenges []struct {
			Challenge    project.Challenge
			Sessions     []runtime.SessionState
			ModelCalls   int64  `json:"model_calls"`
			WriteupState string `json:"writeup_state"`
		}
	}
	if err := b.call(service.Request{Action: "snapshot"}, &raw); err != nil {
		return board{}, err
	}
	info, opts, usage := raw.Project, raw.Options, raw.Usage
	view := board{Name: info.Name, Mode: info.Mode, Options: opts, Paused: opts.Paused, Phase: matchPhase(opts, info.Mode)}
	if info.Mode == "auto" {
		view.Watch = raw.Watch
	}
	for _, u := range usage {
		view.Tokens += u.Total
	}
	team := func(states []runtime.SessionState) []session {
		out := make([]session, len(states))
		for i, s := range states {
			u := usage[s.ID]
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
			out[i] = session{SessionTokens: u, ID: s.ID, Role: s.Role, State: s.State, Pending: s.Pending}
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
		for _, s := range states {
			tokens += usage[s.ID].Total
			parents[s.ID] = s.Parent
			results[s.ID] = s.Result
		}
		view.Topics = append(view.Topics, topic{
			Tokens:  tokens,
			Version: c.Version, Parents: parents, Results: results, NoReport: !opts.Writeups,
			ID: c.ID, Name: c.Name, Category: c.Category, Flag: f.Value, FlagStatus: f.Status,
			Reviewable: reviewable,
			Calls:      item.ModelCalls, Writeup: item.WriteupState,
			Sessions: team(states),
		})
	}
	return view, nil
}

func (b *backend) pause(paused bool) error {
	action := "resume"
	if paused {
		action = "pause"
	}
	return b.call(service.Request{Action: action}, nil)
}

func (b *backend) history(id, profile string, board board, expanded bool) ([]line, turnProgress, error) {
	role, _, _ := strings.Cut(id, "-")
	var rows []service.HistoryEntry
	if err := b.call(service.Request{Action: "history", Command: service.Command{Session: id}}, &rows); err != nil {
		return nil, turnProgress{}, err
	}
	out, progress := renderHistory(rows, role, board, expanded)
	if progress.queued > 0 {
		if _, err := b.cfg.WithSessionModel(role, profile).Model(role); err != nil {
			out = append(out, line{Label: "系统", Text: "消息已排队，" + err.Error()})
		}
	}
	return out, progress, nil
}

func renderHistory(rows []service.HistoryEntry, role string, board board, expanded bool) ([]line, turnProgress) {
	var out []line
	folded := make(map[int64]bool)
	var progress turnProgress
	for i, row := range rows {
		key, pos, detail := row.ID, row.Position, row.Detail
		x := line{Label: row.Label, Text: row.Text}
		if pos == 3 {
			progress.update(row)
			continue
		}
		if pos == 4 {
			if folded[key] {
				continue
			}
			progress.actions++
			id := row.ActivityID
			if id == 0 {
				// Older service builds did not identify individual activities.
				id = int64(i + 1)
			}
			x.tool = toolActivity{turn: key, id: id, state: detail, elapsed: toolDuration(row), execution: row.Execution}
		}
		if pos == 5 {
			// These are actual dispatch/attachment receipts, not model replies
			// or the internal receipt-review instruction at position zero.
			x.Label = "项目进度"
		}
		if pos == 2 {
			x = inboxLine(x.Label, x.Text, detail)
		}
		if !expanded && pos == 0 && x.Label == "项目回执" {
			x = line{Label: "简讯", Text: "来自项目的回执通知"}
			folded[key] = role == "main"
		}
		if !expanded && pos == 0 && (x.Label == "会话消息" || x.Label == "会话回报" || x.Label == "会话委派") {
			x = line{Label: "简讯", Text: board.notice(x)}
			// Hide only the matching successful Main acknowledgement. User
			// replies and errors can interleave with multiple background turns.
			folded[key] = role == "main"
		}
		if pos == 1 && folded[key] && x.Label == "Main" {
			continue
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
		kind = "回报（待补充）"
	}
	return "来自 " + sender + " 的" + kind
}

func displayRole(role string) string {
	if role == "" {
		return "系统"
	}
	return strings.ToUpper(role[:1]) + role[1:]
}

func inboxLine(kind, name, detail string) line {
	switch kind {
	case "platform_update":
		return line{Label: "平台动态", Text: detail}
	case "platform_error":
		return line{Label: "平台检查异常", Text: detail}
	case "platform_recovered":
		return line{Label: "平台检查恢复", Text: detail}
	case "flag_found":
		return line{Label: "Flag", Text: name + "  " + detail}
	case "writeup_ready":
		return line{Label: "Writeup", Text: name + "  报告已发布"}
	case "flag_delivered":
		return line{Label: "Main", Text: name + "  已交付本地，未确认平台判定"}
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
