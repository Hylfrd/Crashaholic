package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/Autumn-27/artex/agent"
	"github.com/Autumn-27/artex/internal/contest"
	"github.com/Autumn-27/artex/internal/project"
	"github.com/Autumn-27/norma/tool"
)

// A draft is a record of the last material inspection, not a challenge.
// Keep metadata and the original statement, not links or partial file blobs.
// Retrying always rechecks the platform rather than mixing revisions.
const draftSchema = `
CREATE TABLE IF NOT EXISTS material_drafts (
 server TEXT NOT NULL, external_id TEXT NOT NULL, name TEXT NOT NULL,
 statement TEXT NOT NULL, manifest TEXT NOT NULL, reason TEXT NOT NULL,
 updated_ms INTEGER NOT NULL, PRIMARY KEY(server,external_id)
);`

func (r *Runtime) progress(id, message string) {
	message = agent.RedactResearchText(strings.Join(strings.Fields(message), " "))
	if len([]rune(message)) > 400 {
		message = string([]rune(message)[:399]) + "…"
	}
	_ = r.P.Emit("progress", id, r.P.Info.MainID, message)
}

func (r *Runtime) draftList(a args) (any, error) {
	o, err := r.Options()
	if err != nil {
		return nil, err
	}
	return r.feed(a, `SELECT rowid,json_object('server',server,'external_id',external_id,'name',substr(name,1,160),
 'missing',substr(reason,1,1000),'updated_ms',updated_ms) FROM material_drafts WHERE server=? AND rowid<?`, o.Server)
}

func (r *Runtime) saveDraft(ctx context.Context, server string, v contest.Challenge, reason string) error {
	b, err := json.Marshal(v.Manifest)
	if err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.live(server) {
		return errors.New("比赛未运行或来源已变更")
	}
	_, err = r.P.DB.ExecContext(ctx, `INSERT INTO material_drafts(server,external_id,name,statement,manifest,reason,updated_ms)
 VALUES(?,?,?,?,?,?,?) ON CONFLICT(server,external_id) DO UPDATE SET name=excluded.name,statement=excluded.statement,
 manifest=excluded.manifest,reason=excluded.reason,updated_ms=excluded.updated_ms`, server, v.ID, v.Name, v.Description, string(b), reason, time.Now().UnixMilli())
	return err
}

func (r *Runtime) supplement(files []project.Upload, batch string, owner project.Session) tool.CoreTool {
	return ctxSpec("material_supplement", "为指定平台草稿补入本条用户消息中的同名附件。重新核对平台原件，缺件仍不派发。", fields("external_id"), func(ctx context.Context, a args) (any, error) {
		o, err := r.Options()
		if err != nil {
			return nil, err
		}
		var raw []byte
		if err = r.P.DB.QueryRow("SELECT manifest FROM material_drafts WHERE server=? AND external_id=?", o.Server, a["external_id"]).Scan(&raw); err != nil {
			return nil, errors.New("未找到对应平台草稿")
		}
		var m contest.Manifest
		if err = json.Unmarshal(raw, &m); err != nil {
			return nil, err
		}
		uploads := map[string][]byte{}
		for _, f := range m.Files {
			for _, u := range files {
				if f.Name == u.Name && f.State == "missing" {
					uploads[f.Name] = u.Data
				}
			}
		}
		if len(uploads) == 0 {
			return nil, errors.New("当前消息没有匹配清单的缺失文件")
		}
		result, err := r.importBatch(ctx, args{"server": o.Server, "external_ids": a["external_id"]}, uploads)
		if rows, ok := result.([]importResult); ok && len(rows) == 1 && rows[0].LocalID != "" && rows[0].Error == "" && len(uploads) == len(files) {
			if e := r.P.Discard(owner, batch); e != nil {
				r.mainEvent("cleanup_error", owner, e.Error())
			}
		}
		return result, err
	})
}
