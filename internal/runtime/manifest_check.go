package runtime

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"

	"github.com/Hylfrd/Crashaholic/internal/contest"
	"github.com/Hylfrd/Crashaholic/internal/project"
)

// Keep local prose distinct from platform evidence. A platform challenge must
// arrive through challenge_from_observation with its original snapshot.
func (r *Runtime) checkLocalInput(server, text string, a args, files []project.Upload) error {
	if server == "" {
		return nil
	}
	var exists bool
	if err := r.P.DB.QueryRow(`SELECT EXISTS(SELECT 1 FROM challenges WHERE source=? AND external_id!='' AND name=? COLLATE NOCASE)`, server, a["name"]).Scan(&exists); err != nil {
		return err
	}
	if exists {
		return errors.New("已存在该平台题或草稿，请按题号核对原件，不要新建本地副本")
	}
	if len(files) == 0 && (strings.TrimSpace(a["description"]) == "" || !strings.Contains(text, a["description"])) {
		return errors.New("本地题面必须是本条用户消息中的原文。平台题请调用原生 MCP 后使用 challenge_from_observation，不要转述建题")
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
	if len(in.Environment) > 0 {
		m.Environment = "ready"
	}
	files := make([]contest.FileMetadata, 0, len(in.Files)+len(in.Attachments)+len(in.Images))
	for _, f := range in.Files {
		files = append(files, contest.FileMetadata{Name: f.Name, Bytes: f.Size, Digest: f.SHA256})
	}
	for name, data := range in.Attachments {
		sum := sha256.Sum256(data)
		files = append(files, contest.FileMetadata{Name: name, Bytes: int64(len(data)), Digest: hex.EncodeToString(sum[:])})
	}
	for name, data := range in.Images {
		sum := sha256.Sum256(data)
		files = append(files, contest.FileMetadata{Name: name, Bytes: int64(len(data)), Digest: hex.EncodeToString(sum[:])})
	}
	local := map[string]bool{}
	for _, source := range in.Provenance {
		if source.Layer == "local_supplement" {
			local[source.Name] = true
		}
	}
	return m.ValidateFiles(files, local)
}
