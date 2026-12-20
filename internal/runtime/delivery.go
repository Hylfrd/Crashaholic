package runtime

import (
	"errors"
	"fmt"
	"strings"

	"github.com/Autumn-27/artex/internal/project"
)

// Inbox is a durable Main view over the same committed records that drive
// delivery. Never append to an in-flight model's JSONL from another writer.
func (r *Runtime) Inbox(after int64) ([]project.Event, error) {
	rows, err := r.P.DB.Query(`SELECT id,created_ms,kind,challenge_id,session_id,detail
 FROM events WHERE id>? AND (kind LIKE 'flag\_%' ESCAPE '\' OR kind IN
 ('writeup_ready','mapping_required','mcp_error','delivery_error'))
 ORDER BY id LIMIT 200`, after)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []project.Event{}
	for rows.Next() {
		var v project.Event
		if err = rows.Scan(&v.ID, &v.CreatedMS, &v.Kind, &v.ChallengeID, &v.SessionID, &v.Detail); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

type SessionState struct {
	ID      string `json:"id"`
	Role    string `json:"role"`
	Parent  string `json:"parent_id,omitempty"`
	Version int    `json:"source_version"`
	State   string `json:"state"`
	Result  string `json:"result,omitempty"`
	Pending int    `json:"pending"`
}

func (r *Runtime) team(id string) ([]SessionState, error) {
	rows, err := r.P.DB.Query(`SELECT s.id,role,coalesce(parent_id,''),version,coalesce(t.status,'idle'),substr(coalesce(t.result,''),1,2000),
 (SELECT count(*) FROM turns WHERE session_id=s.id AND status='queued')
 FROM sessions s LEFT JOIN turns t ON t.id=(SELECT id FROM turns WHERE session_id=s.id ORDER BY status='running' DESC,id DESC LIMIT 1)
 WHERE coalesce(s.challenge_id,'')=? ORDER BY s.rowid`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SessionState{}
	for rows.Next() {
		var st SessionState
		if err = rows.Scan(&st.ID, &st.Role, &st.Parent, &st.Version, &st.State, &st.Result, &st.Pending); err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	return out, rows.Err()
}

func (r *Runtime) Status() (map[string]any, error) {
	cs, err := r.P.Challenges()
	if err != nil {
		return nil, err
	}
	flags, err := r.P.Flags()
	if err != nil {
		return nil, err
	}
	opts, err := r.Options()
	if err != nil {
		return nil, err
	}
	main, err := r.team("")
	if err != nil {
		return nil, err
	}
	items := []map[string]any{}
	for _, c := range cs {
		team, err := r.team(c.ID)
		if err != nil {
			return nil, err
		}
		var path string
		err = r.P.DB.QueryRow("SELECT coalesce((SELECT detail FROM events WHERE challenge_id=? AND kind='writeup_ready' ORDER BY id DESC LIMIT 1),'')", c.ID).Scan(&path)
		if err != nil {
			return nil, err
		}
		var calls int64
		if err = r.P.DB.QueryRow("SELECT coalesce(sum(calls),0) FROM usage WHERE challenge_id=?", c.ID).Scan(&calls); err != nil {
			return nil, err
		}
		wp := "not_started"
		for _, st := range team {
			if st.Role == "writeup" {
				wp = st.State
			}
		}
		if path != "" {
			wp = "delivered"
		}
		items = append(items, map[string]any{"challenge": c, "sessions": team, "writeup": path, "writeup_state": wp, "model_calls": calls})
	}
	return map[string]any{"project": r.P.Info, "main": main, "options": opts, "challenges": items, "flags": flags}, nil
}

func (r *Runtime) Delegate(id, role, msg string) (project.Session, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var child project.Session
	parent, e := r.P.Session(id)
	if e != nil {
		return child, e
	}
	if strings.TrimSpace(msg) == "" || len(msg) > 1<<20 {
		return child, errors.New("invalid assignment")
	}
	if !(parent.Role == "triage" && (role == "command" || role == "solver") || parent.Role == "command" && role == "solver") {
		return child, errors.New("invalid delegation")
	}
	list, e := r.P.Sessions(parent.ChallengeID)
	if e != nil {
		return child, e
	}
	active := 0
	for _, s := range list {
		if s.ParentID == id && s.Role == role && s.Version == parent.Version {
			active++
		}
	}
	if active >= 6 || role == "command" && active > 0 {
		return child, errors.New("delegation limit reached")
	}
	c, e := r.P.Challenge(parent.ChallengeID)
	if e != nil {
		return child, e
	}
	if parent.Version != c.Version {
		return child, errors.New("source changed, refresh before delegation")
	}
	child, e = r.P.NewSession(parent.ChallengeID, id, role)
	if e != nil {
		return child, e
	}
	if e = r.mainEvent("delegated", child, marshal(map[string]string{"parent": id, "role": role})); e != nil {
		return child, e
	}
	_, e = r.enqueue(child, msg, "")
	return child, e
}

func (r *Runtime) Report(sid, value string) (project.Flag, bool, error) {
	s, e := r.P.Session(sid)
	if e != nil || s.Role != "solver" || len(value) > 4096 {
		return project.Flag{}, false, errors.New("a solver and a bounded candidate are required")
	}
	f, newFlag, e := r.P.ReportFlag(sid, value)
	if e != nil {
		return f, false, e
	}
	// The flag_found event is the durable notification in Main's inbox.
	if r.P.Info.Mode == "manual" && newFlag {
		e = r.P.SetFlagStatus(f.ID, "DELIVERED", "main inbox")
		if e == nil {
			f.Status = "DELIVERED"
		}
	}
	pulse(r.network)
	return f, newFlag, e
}

func (r *Runtime) deliverLocal() error {
	flags, e := r.P.Flags()
	if e != nil {
		return e
	}
	opts, e := r.Options()
	if e != nil {
		return e
	}
	if opts.Paused {
		return nil
	}
	for _, f := range flags {
		if r.P.Info.Mode == "manual" && f.Status == "FOUND" {
			if e := r.P.SetFlagStatus(f.ID, "DELIVERED", "main inbox"); e != nil {
				return e
			}
		}
		if !opts.Writeups || f.Status == "REJECTED" {
			continue
		}
		if r.P.Info.Mode == "auto" && f.Status != "ACCEPTED" {
			continue
		}
		if err := r.writeup(f); err != nil {
			return err
		}
	}
	return nil
}
func (r *Runtime) writeup(f project.Flag) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	key := "writeup:" + f.ID
	var seen int
	if err := r.P.DB.QueryRow("SELECT count(*) FROM turns WHERE request_key=?", key).Scan(&seen); err != nil || seen > 0 {
		return err
	}
	s, err := r.P.NewSession(f.ChallengeID, f.SessionID, "writeup")
	if err != nil {
		return err
	}
	msg := fmt.Sprintf("整理本题报告。Solver %s 报告的候选值为 %q，状态为 %s。仅引用已保存的依据，使用 publish_writeup。", f.SessionID, f.Value, f.Status)
	_, err = r.enqueue(s, msg, key)
	return err
}
