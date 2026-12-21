package runtime

import (
	"context"
	"errors"
	"strings"

	"github.com/Autumn-27/artex/internal/contest"
	"github.com/Autumn-27/norma/tool"
)

// Link a local project record without rewriting immutable source metadata.
// Only the existing delivery worker sends the stored answer. Main never
// supplies a replacement value, nor does an upgrade opt old records in.
func (r *Runtime) platformLink(server string, client *contest.Client) tool.CoreTool {
	return ctxSpec("link_platform_challenge", "按用户的核验要求关联本地题号与平台题号，关联后自动提交本题候选。已有本地交付需同时传入其 flag_id。", []field{
		{name: "challenge_id", description: "本地题号"},
		{name: "external_id", description: "从当前平台查到的真实题号"},
		{name: "flag_id", optional: true, description: "仅用于用户明确要求提交的已有本地交付记录"},
	}, func(ctx context.Context, a args) (any, error) {
		if !r.live(server) {
			return nil, errors.New("项目已暂停或来源已变更")
		}
		id := a["challenge_id"]
		external := strings.TrimSpace(a["external_id"])
		if external == "" || len(external) > 256 {
			return nil, errors.New("平台题号无效")
		}
		ch, err := r.P.Challenge(id)
		if err != nil {
			return nil, err
		}
		if err = client.VerifyTarget(ctx, external, ch.Name); err != nil {
			return nil, err
		}
		r.mu.Lock()
		defer r.mu.Unlock()
		o, err := r.Options()
		if err != nil {
			return nil, err
		}
		if o.Server != server || !o.connectedWindow(r.P.Info.Mode) || r.P.Info.Mode != "manual" {
			return nil, errors.New("项目已暂停或来源已变更")
		}
		tx, err := r.P.DB.BeginTx(ctx, nil)
		if err != nil {
			return nil, err
		}
		defer tx.Rollback()
		var old, flag, status string
		err = tx.QueryRowContext(ctx, `SELECT coalesce(t.external_id,''),coalesce(f.id,''),coalesce(f.status,'')
 FROM challenges c LEFT JOIN platform_targets t ON t.challenge_id=c.id
 LEFT JOIN current_flags f ON f.challenge_id=c.id WHERE c.id=? AND c.version=? AND c.name=?`, id, ch.Version, ch.Name).Scan(&old, &flag, &status)
		if err != nil {
			return nil, err
		}
		if old != "" {
			if old != external {
				return nil, errors.New("本题已关联其他平台题号")
			}
			return "已关联，未重新提交", nil
		}
		if flag != a["flag_id"] || (flag != "" && status != "DELIVERED") {
			return nil, errors.New("请用 conversation_get 核对当前交付；只能指定现有 DELIVERED 记录进行首次核验")
		}
		if _, err = tx.ExecContext(ctx, "INSERT INTO platform_targets(challenge_id,server,external_id) VALUES(?,?,?)", id, server, external); err != nil {
			return nil, errors.New("无法关联，请检查平台题号是否已绑定其他本地题目")
		}
		if err = tx.Commit(); err != nil {
			return nil, err
		}
		pulse(r.network)
		return map[string]string{"server": server, "external_id": external, "challenge_id": id, "status": "已关联，平台判定以提交回执为准"}, nil
	})
}
