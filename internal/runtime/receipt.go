package runtime

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/Autumn-27/norma/tool"
	"github.com/Hylfrd/Crashaholic/internal/contest"
	"github.com/Hylfrd/Crashaholic/internal/project"
)

type pendingReceipt struct {
	FlagID          string `json:"flag_id"`
	ChallengeID     string `json:"challenge_id"`
	Feedback        string `json:"platform_feedback"`
	Unresolved      string `json:"unresolved,omitempty"`
	ObservationRef  string `json:"observation_ref,omitempty"`
	PreviousVersion bool   `json:"previous_version"`
}

// A substring is not sufficient: it may omit a negation. Allow the
// complete reply or a complete string field inside a JSON reply.
func quotedFeedback(raw, quote string) bool {
	if quote == "" || len(quote) > 4096 {
		return false
	}
	if strings.TrimSpace(raw) == quote {
		return true
	}
	var data any
	if json.Unmarshal([]byte(raw), &data) != nil {
		return false
	}
	var contains func(any) bool
	contains = func(value any) bool {
		switch v := value.(type) {
		case string:
			return strings.TrimSpace(v) == quote
		case map[string]any:
			for _, part := range v {
				if contains(part) {
					return true
				}
			}
		case []any:
			for _, part := range v {
				if contains(part) {
					return true
				}
			}
		}
		return false
	}
	return contains(data)
}

// The durable turn key prevents a pending or unrecognized reply from
// triggering a new model call every time the scheduler ticks.
func (r *Runtime) requestReview(f project.Flag) error {
	if rec, ok := contest.ReviewableReceipt(f.Receipt); !ok || rec.ReviewedBy != "" {
		return nil
	}
	key := "review:" + f.ID
	var seen bool
	if err := r.P.DB.QueryRow("SELECT EXISTS(SELECT 1 FROM turns WHERE request_key=?)", key).Scan(&seen); err != nil || seen {
		return err
	}
	main, err := r.P.Session(r.P.Info.MainID)
	if err != nil {
		return err
	}
	msg := fmt.Sprintf("[回执复核] 题目 %s 的候选 %s 提交结果未明。用 review_receipt 的 list 核对平台反馈或原始回执；unresolved 是本地说明，不能作为判定证据。无明确平台判定时保留 unknown，不要重复提交。", f.ChallengeID, f.ID)
	_, err = r.enqueue(main, msg, key)
	return err
}

func (r *Runtime) receiptTool() tool.CoreTool {
	return spec("review_receipt", "只复核本项目已提交但未识别的回执。list 查看摘要、observation_ref 和原文；必要时用 read_observation 读取完整返回。accepted/rejected 需 flag_id 和完整判定原文 evidence。unknown 保留未决，不重交。", []field{
		choice("action", "list", "accepted", "rejected", "unknown"),
		{name: "flag_id", optional: true}, {name: "evidence", optional: true},
	}, r.reviewReceipt)
}

// Only Main receives this tool. It can interpret platform evidence, not
// supply a flag, resubmit a request, or override an existing verdict.
func (r *Runtime) reviewReceipt(a args) (any, error) {
	flags, err := r.P.DeliveryFlags()
	if err != nil {
		return nil, err
	}
	list := []pendingReceipt{}
	for _, f := range flags {
		if f.Status != "UNKNOWN" || a["flag_id"] != "" && f.ID != a["flag_id"] {
			continue
		}
		rec, ok := contest.ReviewableReceipt(f.Receipt)
		if !ok {
			continue
		}
		switch a["action"] {
		case "list":
			var previous bool
			if err := r.P.DB.QueryRow("SELECT NOT EXISTS(SELECT 1 FROM current_flags WHERE id=?)", f.ID).Scan(&previous); err != nil {
				return nil, err
			}
			list = append(list, pendingReceipt{f.ID, f.ChallengeID, rec.Feedback, rec.Unresolved, rec.ObservationRef, previous})
			continue
		case "unknown":
			if a["flag_id"] == "" {
				return nil, errors.New("请指定 flag_id")
			}
			// Retain the evidence for later inspection, but don't present an
			// inconclusive review as if Main hadn't read it yet.
			rec.ReviewedBy = "main"
			res, err := r.P.DB.Exec("UPDATE flags SET receipt=? WHERE id=? AND status='UNKNOWN' AND receipt=?", marshal(rec), f.ID, f.Receipt)
			if err != nil {
				return nil, err
			}
			if n, err := res.RowsAffected(); err != nil || n != 1 {
				return nil, errors.New("回执已更新，请重新查询")
			}
			return map[string]string{"flag_id": f.ID, "status": "UNKNOWN"}, nil
		case "accepted", "rejected":
			evidence := strings.TrimSpace(a["evidence"])
			if a["flag_id"] == "" || !quotedFeedback(rec.Feedback, evidence) {
				return nil, errors.New("请指定 flag_id，引用该笔平台回执的判定原文")
			}
			rec.Status, rec.ReviewedBy, rec.Evidence = a["action"], "main", evidence
			status := strings.ToUpper(rec.Status)
			if err := r.P.SetFlagStatus(f.ID, status, marshal(rec)); err != nil {
				return nil, err
			}
			pulse(r.network)
			return map[string]string{"flag_id": f.ID, "status": status, "reviewed_by": "main"}, nil
		}
	}
	if a["action"] == "list" {
		return list, nil
	}
	return nil, errors.New("该候选不在可复核列表，请重新查询最新状态")
}
