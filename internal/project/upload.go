package project

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/google/uuid"
)

const MaxUploadBytes = 128 << 20
const MaxFiles = 128

type Upload struct {
	Name string
	Data []byte
}

func (f Upload) Image() bool {
	switch http.DetectContentType(f.Data) {
	case "image/jpeg", "image/png", "image/gif", "image/webp":
		return true
	}
	return false
}
func uploadPath(s Session, id string) (string, error) {
	if _, e := uuid.Parse(id); e != nil || len(id) != 36 {
		return "", errors.New("invalid attachment id")
	}
	if s.Role == "main" {
		return filepath.Join(".incoming", id), nil
	}
	return filepath.Join("uploads", id), nil
}
func (p *Project) uploadRoot(s Session) (*os.Root, error) {
	if s.Role == "main" {
		return os.OpenRoot(p.Dir)
	}
	return os.OpenRoot(s.WorkDir)
}

// Stage a snapshot before publishing the queue entry. The queue key is the
// only capability used to retrieve a batch, never a path supplied by a model.
func (p *Project) Stage(s Session, files []Upload) (string, error) {
	if len(files) == 0 || len(files) > MaxFiles {
		return "", errors.New("附件数量超出限制")
	}
	id := uuid.NewString()
	dir, _ := uploadPath(s, id)
	root, e := p.uploadRoot(s)
	if e != nil {
		return "", e
	}
	defer root.Close()
	if e = root.MkdirAll(filepath.Dir(dir), 0700); e != nil {
		return "", e
	}
	if e = root.Mkdir(dir, 0700); e != nil {
		return "", e
	}
	ok := false
	defer func() {
		if !ok {
			root.RemoveAll(dir)
		}
	}()
	total := 0
	seen := map[string]bool{}
	for _, f := range files {
		key := strings.ToLower(f.Name)
		if !validLeaf(f.Name) || seen[key] {
			return "", fmt.Errorf("无效或重复的附件名 %q", f.Name)
		}
		seen[key] = true
		total += len(f.Data)
		if total > MaxUploadBytes {
			return "", errors.New("每条消息附件上限为 128 MiB")
		}
		if e = root.WriteFile(filepath.Join(dir, f.Name), f.Data, 0600); e != nil {
			return "", e
		}
	}
	ok = true
	return id, nil
}

func (p *Project) Discard(s Session, id string) error {
	dir, e := uploadPath(s, id)
	if e != nil {
		return e
	}
	root, e := p.uploadRoot(s)
	if e != nil {
		return e
	}
	defer root.Close()
	return root.RemoveAll(dir)
}

func (p *Project) Uploads(s Session, id string) ([]Upload, error) {
	dir, e := uploadPath(s, id)
	if e != nil {
		return nil, e
	}
	root, e := p.uploadRoot(s)
	if e != nil {
		return nil, e
	}
	defer root.Close()
	batch, e := root.OpenRoot(dir)
	if e != nil {
		return nil, e
	}
	defer batch.Close()
	entries, e := os.ReadDir(batch.Name())
	if e != nil {
		return nil, e
	}
	if len(entries) == 0 || len(entries) > MaxFiles {
		return nil, errors.New("附件批次为空或超出限制")
	}
	var out []Upload
	remaining := int64(MaxUploadBytes)
	for _, entry := range entries {
		if !validLeaf(entry.Name()) || !entry.Type().IsRegular() {
			return nil, errors.New("无效的附件类型")
		}
		f, e := batch.Open(entry.Name())
		if e != nil {
			return nil, e
		}
		data, e := io.ReadAll(io.LimitReader(f, remaining+1))
		f.Close()
		if e != nil {
			return nil, e
		}
		remaining -= int64(len(data))
		if remaining < 0 {
			return nil, errors.New("附件超过 128 MiB")
		}
		out = append(out, Upload{entry.Name(), data})
	}
	return out, nil
}
