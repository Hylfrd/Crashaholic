package runtime

import (
	"encoding/json"
	"errors"
	"strings"

	"github.com/Autumn-27/artex/internal/contest"
	"github.com/Autumn-27/artex/internal/project"
)

// In a platform project the local tool cannot serve as a fallback for a
// failed import. File-only uploads still support unnamed local documents.
func (r *Runtime) checkLocalInput(server, text string, a args, files []project.Upload) error {
	if server == "" {
		return nil
	}
	var exists bool
	if err := r.P.DB.QueryRow(`SELECT EXISTS(SELECT 1 FROM material_drafts WHERE server=? AND name=? COLLATE NOCASE
 UNION ALL SELECT 1 FROM challenges WHERE source=? AND external_id!='' AND name=? COLLATE NOCASE)`, server, a["name"], server, a["name"]).Scan(&exists); err != nil {
		return err
	}
	if exists {
		return errors.New("已存在该平台题或草稿，请按题号核对原件，不要新建本地副本")
	}
	if len(files) == 0 && (strings.TrimSpace(a["description"]) == "" || !strings.Contains(text, a["description"])) {
		return errors.New("本地题面必须是本条用户消息中的原文。平台选题请用 contest_import；缺件保留草稿，不要转述建题")
	}
	for _, file := range files {
		if err := r.P.DB.QueryRow(`SELECT EXISTS(SELECT 1 FROM material_drafts d, json_each(d.manifest,'$.files') f WHERE d.server=? AND json_extract(f.value,'$.name')=? AND json_extract(f.value,'$.state')='missing')`, server, file.Name).Scan(&exists); err != nil {
			return err
		}
		if exists && !strings.Contains(text, a["name"]) {
			return errors.New("附件与平台草稿的缺件同名，请核对 material_drafts 并使用 material_supplement")
		}
	}
	return nil
}

func checkManifest(in project.Input) error {
	if len(in.Manifest) == 0 {
		return nil
	}
	var m contest.Manifest
	if err := json.Unmarshal(in.Manifest, &m); err != nil {
		return err
	}
	return m.Validate(in.Attachments)
}
