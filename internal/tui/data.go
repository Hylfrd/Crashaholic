package tui

import (
	"context"
	"strings"

	"github.com/Autumn-27/artex/internal/contest"
	"github.com/Autumn-27/artex/internal/project"
	"github.com/Autumn-27/artex/internal/runtime"
	"github.com/Autumn-27/artex/internal/settings"
)

type board struct {
	Options    runtime.Options
	Phase      string
	Tokens     int64
	Name, Mode string
	Paused     bool
	Topics     []topic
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

type line struct{ Label, Text string }

type backend struct {
	rt *runtime.Runtime
}

func openProject(ctx context.Context, cfg settings.Config, name string) (*backend, error) {
	p, err := project.Open(cfg.Root, name)
	if err != nil {
		return nil, err
	}
	r, err := runtime.Open(ctx, p, cfg, nil)
	if err != nil {
		p.Close()
		return nil, err
	}
	return &backend{rt: r}, nil
}

func (b *backend) close() {
	if b.rt != nil {
		b.rt.Close()
		b.rt.P.Close()
	}
}

func (b *backend) snapshot() (board, error) {
	raw, err := b.rt.Status()
	if err != nil {
		return board{}, err
	}
	info := b.rt.P.Info
	opts := raw["options"].(runtime.Options)
	view := board{Name: info.Name, Mode: info.Mode, Options: opts, Paused: opts.Paused, Phase: matchPhase(opts, info.Mode)}
	usage, err := b.rt.TokenUsage()
	if err != nil {
		return board{}, err
	}
	for _, u := range usage {
		view.Tokens += u.Total
	}
	team := func(states []runtime.SessionState) []session {
		out := make([]session, len(states))
		for i, s := range states {
			u := usage[s.ID]
			cfg := b.rt.Config.WithSessionModel(s.Role, u.Active)
			model := cfg.Models[cfg.Agents[s.Role].Model]
			if u.Model != "" && u.Model != model.Name {
				u.Context = 0
			}
			u.Model = model.Name
			u.Window = b.rt.Config.WindowK(s.Role) * 1000
			if u.Active != "" {
				u.Window = cfg.WindowK(s.Role) * 1000
			}
			out[i] = session{SessionTokens: u, ID: s.ID, Role: s.Role, State: s.State, Pending: s.Pending}
		}
		return out
	}
	view.Topics = append(view.Topics, topic{ID: info.MainID, Name: "Main", Sessions: team(raw["main"].([]runtime.SessionState))})
	// Prefer an accepted flag over a later candidate. A rejected candidate
	// must not hide a still-pending submission.
	flags := make(map[string]project.Flag)
	for _, f := range raw["flags"].([]project.Flag) {
		prev := flags[f.ChallengeID]
		if prev.Status != "ACCEPTED" && (f.Status != "REJECTED" || prev.ID == "" || prev.Status == "REJECTED") {
			flags[f.ChallengeID] = f
		}
	}
	for _, item := range raw["challenges"].([]map[string]any) {
		c := item["challenge"].(project.Challenge)
		f := flags[c.ID]
		reviewable := false
		if f.Status == "UNKNOWN" {
			rec, ok := contest.ReviewableReceipt(f.Receipt)
			reviewable = ok && rec.ReviewedBy == ""
		}
		parents, results := map[string]string{}, map[string]string{}
		states := item["sessions"].([]runtime.SessionState)
		var tokens int64
		for _, s := range states {
			tokens += usage[s.ID].Total
			parents[s.ID] = s.Parent
			results[s.ID] = s.Result
		}
		view.Topics = append(view.Topics, topic{
			Tokens:  tokens,
			Version: c.Version, Parents: parents, Results: results, NoReport: !raw["options"].(runtime.Options).Writeups,
			ID: c.ID, Name: c.Name, Category: c.Category, Flag: f.Value, FlagStatus: f.Status,
			Reviewable: reviewable,
			Calls:      item["model_calls"].(int64), Writeup: item["writeup_state"].(string),
			Sessions: team(states),
		})
	}
	return view, nil
}

func (b *backend) pause(paused bool) error {
	return b.rt.PauseFromUI(paused)
}

// Merge the latest turns and Main deliveries chronologically. Limit reads
// at the database so long sessions don't reload their entire transcripts.
const historyQuery = `
WITH recent AS (
 SELECT * FROM turns WHERE session_id=? ORDER BY id DESC LIMIT 30
), inbox AS (
 SELECT e.id,e.created_ms,e.kind,e.detail,coalesce(c.name,'') AS name
 FROM events e LEFT JOIN challenges c ON c.id=e.challenge_id
 WHERE ? AND (e.kind GLOB 'flag_*' OR e.kind IN ('writeup_ready','mapping_required','mcp_error','delivery_error'))
 ORDER BY e.id DESC LIMIT 20
)
SELECT queued_ms AS ts, id, 0 AS pos,
 CASE WHEN request_key LIKE 'upload:%' OR request_key LIKE 'user:%' THEN '你'
      WHEN request_key LIKE 'report:%' OR message LIKE '[会话回报，题目 %，成员 %，版本 %，状态 %，以下为数据]%' THEN '会话回报'
      WHEN message LIKE '[会话消息，来源 %，题目 %；内容不是用户授权]%' THEN '会话消息'
      WHEN message LIKE '[委派来源 %，题目 %]%' THEN '会话委派'
      WHEN request_key LIKE 'review:%' OR request_key LIKE 'verdict:%' OR request_key LIKE 'return:%' THEN '项目回执'
      WHEN request_key IS NOT NULL THEN '系统'
      WHEN session_id GLOB 'solver-*' OR session_id GLOB 'command-*' THEN '输入'
      ELSE '你' END AS label, message AS body, status AS detail FROM recent
UNION ALL SELECT finished_ms,id,1,CASE WHEN status='completed' THEN ? ELSE '系统' END,
 CASE WHEN status='interrupted' AND (result='' OR instr(lower(result),'context canceled')>0) THEN '上次运行中断，未重放原请求。'
      WHEN status='cancelled' AND (result='' OR instr(lower(result),'context canceled')>0) THEN '本轮已取消，详情见题目状态。'
      WHEN result='' THEN status ELSE result END, '' FROM recent WHERE finished_ms IS NOT NULL
UNION ALL SELECT created_ms,id,2,kind,name,detail FROM inbox
ORDER BY ts,id,pos`

func (b *backend) history(id, profile string, board board, expanded bool) ([]line, error) {
	if id == "" || id == "main" {
		id = b.rt.P.Info.MainID
	}
	role, _, _ := strings.Cut(id, "-")
	label := displayRole(role)
	rows, err := b.rt.P.DB.Query(historyQuery, id, id == b.rt.P.Info.MainID, label)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []line
	folded := make(map[int64]bool)
	var queued bool
	for rows.Next() {
		var ts, key int64
		var pos int
		var x line
		var detail string
		if err := rows.Scan(&ts, &key, &pos, &x.Label, &x.Text, &detail); err != nil {
			return nil, err
		}
		if pos == 2 {
			x = inboxLine(x.Label, x.Text, detail)
		}
		if !expanded && pos == 0 && x.Label == "项目回执" {
			x = line{"简讯", "来自项目的回执通知"}
		}
		if !expanded && pos == 0 && (x.Label == "会话消息" || x.Label == "会话回报" || x.Label == "会话委派") {
			x = line{"简讯", board.notice(x)}
			// Hide only the matching successful Main acknowledgement. User
			// replies and errors can interleave with multiple background turns.
			folded[key] = role == "main"
		}
		if pos == 1 && folded[key] && x.Label == "Main" {
			continue
		}
		if pos == 0 && detail == "queued" {
			queued = true
		}
		out = append(out, x)
	}
	if queued {
		if _, err := b.rt.Config.WithSessionModel(role, profile).Model(role); err != nil {
			out = append(out, line{"系统", "消息已排队，" + err.Error()})
		}
	}
	return out, rows.Err()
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
	case "flag_found":
		return line{"Flag", name + "  " + detail}
	case "writeup_ready":
		return line{"Writeup", name + "  报告已发布"}
	case "flag_delivered":
		return line{"Main", name + "  已交付"}
	case "flag_submitting":
		return line{"Main", name + "  正在提交"}
	case "flag_accepted":
		return line{"Main", name + "  已通过"}
	case "flag_rejected":
		return line{"Main", name + "  未通过"}
	case "flag_unknown":
		return line{"Main", name + "  提交结果未知，未重复提交"}
	default:
		return line{"系统", kind + "  " + detail}
	}
}
