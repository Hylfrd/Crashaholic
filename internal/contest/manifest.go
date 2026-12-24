package contest

import (
	"crypto/sha256"
	"fmt"
	"strings"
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
	Bytes    int64  `json:"bytes,omitempty"`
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
	switch m.Environment {
	case "reported":
		out = append(out, "平台报告环境已运行，尚未确认会话收到环境信息")
	case "pending":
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
		f.Bytes = int64(len(data))
		f.Digest = fmt.Sprintf("%x", sha256.Sum256(data))
	}
	m.Files = append(m.Files, f)
}

type FileMetadata struct {
	Name   string
	Bytes  int64
	Digest string
}

type PendingMaterials struct{ Missing []string }

func (p *PendingMaterials) Error() string { return strings.Join(p.Missing, "；") }

// Before publication, verify the exact files covered by this manifest.
func (m Manifest) Validate(files map[string][]byte) error {
	meta := make([]FileMetadata, 0, len(files))
	for name, data := range files {
		meta = append(meta, FileMetadata{Name: name, Bytes: int64(len(data)), Digest: fmt.Sprintf("%x", sha256.Sum256(data))})
	}
	return m.ValidateFiles(meta, nil)
}

// ValidateFiles verifies every platform file and permits explicitly recorded
// local supplement files to coexist without pretending they are platform
// originals.
func (m Manifest) ValidateFiles(files []FileMetadata, localExtras map[string]bool) error {
	if gaps := m.Missing(); len(gaps) != 0 {
		return &PendingMaterials{Missing: gaps}
	}
	seen := make(map[string]bool)
	for _, f := range m.Files {
		if f.State != "verified" {
			continue
		}
		found := false
		for _, actual := range files {
			if actual.Name == f.Name && actual.Bytes == f.Bytes && actual.Digest == f.Digest {
				found = true
				break
			}
		}
		if seen[f.Name] || !found {
			if seen[f.Name] {
				return fmt.Errorf("已核对清单包含重复附件 %q", f.Name)
			}
			return fmt.Errorf("附件 %q 与已核对清单不一致", f.Name)
		}
		seen[f.Name] = true
	}
	extraCount := 0
	for _, actual := range files {
		if seen[actual.Name] {
			continue
		}
		if !localExtras[actual.Name] {
			return fmt.Errorf("包含清单外附件")
		}
		extraCount++
	}
	verified := 0
	for _, f := range m.Files {
		if f.State != "verified" {
			continue
		}
		verified++
	}
	if verified+extraCount != len(files) {
		return fmt.Errorf("附件清单存在重复或未核对项")
	}
	return nil
}
