package contest

import (
	"crypto/sha256"
	"fmt"
	"strings"
	"time"
)

// The manifest deliberately excludes URLs, credentials and ephemeral connection data.
type Manifest struct {
	Known       bool        `json:"files_known"`
	Files       []FileState `json:"files"`
	Environment string      `json:"environment,omitempty"`
}

type FileState struct {
	Name     string `json:"name"`
	Optional bool   `json:"optional,omitempty"`
	State    string `json:"state"`
	Bytes    int    `json:"bytes,omitempty"`
	Digest   string `json:"sha256,omitempty"`
	Reason   string `json:"reason,omitempty"`
}

func (m Manifest) Missing() []string {
	var out []string
	if !m.Known {
		out = append(out, "平台未确认附件清单")
	}
	for _, f := range m.Files {
		if !f.Optional && f.State != "verified" {
			out = append(out, f.Name+"："+f.Reason)
		}
	}
	if m.Environment == "pending" {
		out = append(out, "环境未就绪或缺少可用信息")
	}
	return out
}

func (m *Manifest) record(name string, optional bool, data []byte, err error) {
	f := FileState{Name: name, Optional: optional, State: "verified"}
	if err != nil {
		f.State = "missing"
		f.Reason = err.Error()
	} else {
		f.Bytes = len(data)
		f.Digest = fmt.Sprintf("%x", sha256.Sum256(data))
	}
	m.Files = append(m.Files, f)
}

// State is a receipt, not a request to create, start or renew anything.
func environment(parts []map[string]any) string {
	required := false
	var current map[string]any
	for _, part := range parts {
		if part["has_container"] == true || part["requires_instance"] == true || part["requires_environment"] == true {
			required = true
		}
		if obj, ok := part["active_instance"].(map[string]any); ok {
			current = obj
		}
	}
	if !required {
		return ""
	}
	switch strings.ToLower(field(current, "status", "state")) {
	case "running", "ready":
		if exp := field(current, "expires_at"); exp != "" {
			if t, err := time.Parse(time.RFC3339, exp); err != nil || !t.After(time.Now()) {
				return "pending"
			}
		}
		if rows, ok := current["endpoints"].([]any); ok {
			for _, row := range rows {
				ep, _ := row.(map[string]any)
				if field(ep, "url") != "" || (field(ep, "host") != "" && field(ep, "external_port", "port") != "") {
					return "ready"
				}
			}
		}
	}
	return "pending"
}

type PendingMaterials struct{ Missing []string }

func (p *PendingMaterials) Error() string { return strings.Join(p.Missing, "；") }

// Before publication, verify the exact files covered by this manifest.
func (m Manifest) Validate(files map[string][]byte) error {
	if gaps := m.Missing(); len(gaps) != 0 {
		return &PendingMaterials{Missing: gaps}
	}
	seen := make(map[string]bool)
	for _, f := range m.Files {
		if f.State != "verified" {
			continue
		}
		b, ok := files[f.Name]
		if seen[f.Name] || !ok || f.Bytes != len(b) || f.Digest != fmt.Sprintf("%x", sha256.Sum256(b)) {
			return fmt.Errorf("附件 %q 与已核对清单不一致", f.Name)
		}
		seen[f.Name] = true
	}
	if len(seen) != len(files) {
		return fmt.Errorf("包含清单外附件")
	}
	return nil
}
