package contest

import (
	"encoding/json"
	"strings"
)

// Receipt is local evidence recorded from one observed MCP call. Runtime never
// derives its verdict from method names or response field names.
type Receipt struct {
	Status         string `json:"status"`
	ID             string `json:"id,omitempty"`
	Message        string `json:"message,omitempty"`
	Unresolved     string `json:"unresolved,omitempty"`
	Feedback       string `json:"feedback,omitempty"`
	ObservationRef string `json:"observation_ref,omitempty"`
	ReviewedBy     string `json:"reviewed_by,omitempty"`
	Evidence       string `json:"evidence,omitempty"`
}

// Retain missing replies for reconciliation, but never present a local
// transport error or a recovery note as evidence from the platform.
func ReviewableReceipt(raw string) (Receipt, bool) {
	var r Receipt
	if json.Unmarshal([]byte(raw), &r) != nil || r.Status != "unknown" {
		return Receipt{}, false
	}
	if r.Feedback == "平台已返回回执，结果见 observation_ref" || r.Message != "" && r.Message == r.Feedback {
		r.Unresolved, r.Feedback = r.Feedback, ""
	}
	if len(r.Feedback) > 4096 || strings.TrimSpace(r.Feedback) == "" {
		r.Feedback = ""
		if r.Unresolved == "" {
			r.Unresolved = "没有可直接判定的反馈，请核对原始回执或平台记录"
		}
	}
	return r, true
}
