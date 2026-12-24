package project

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Upload is a streamed input file. Production callers set Path. Data remains
// available for small in-process callers and tests; it is never used by the TUI
// or service paths.
type Upload struct {
	Name    string `json:"name"`
	Path    string `json:"path,omitempty"`
	Data    []byte `json:"data,omitempty"`
	Size    int64  `json:"size,omitempty"`
	SHA256  string `json:"sha256,omitempty"`
	IsImage bool   `json:"image,omitempty"`
}

func (f Upload) Image() bool {
	if f.IsImage {
		return true
	}
	if f.Path != "" {
		return uploadImagePath(f.Path)
	}
	return isImageData(f.Data)
}

func isImageData(data []byte) bool {
	switch http.DetectContentType(data) {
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

type sniffWriter struct {
	head [512]byte
	n    int
}

func (w *sniffWriter) Write(b []byte) (int, error) {
	if w.n < len(w.head) {
		w.n += copy(w.head[w.n:], b)
	}
	return len(b), nil
}

// Stage streams every source file into a persistent upload batch. There is no
// application byte or file-count ceiling; the filesystem is the limit.
func (p *Project) Stage(s Session, files []Upload) (string, error) {
	if len(files) == 0 {
		return "", errors.New("附件批次为空")
	}
	id := uuid.NewString()
	dir, _ := uploadPath(s, id)
	root, err := p.uploadRoot(s)
	if err != nil {
		return "", err
	}
	defer root.Close()
	if err = root.MkdirAll(filepath.Dir(dir), 0700); err != nil {
		return "", err
	}
	stage := dir + ".partial"
	if err = root.Mkdir(stage, 0700); err != nil {
		return "", err
	}
	ok := false
	defer func() {
		if !ok {
			_ = root.RemoveAll(stage)
		}
	}()
	seen := map[string]bool{}
	type staged struct {
		Name, SHA256 string
		Size         int64
		Image        bool
	}
	list := make([]staged, 0, len(files))
	buf := make([]byte, 1<<20)
	for _, upload := range files {
		key := strings.ToLower(upload.Name)
		if !validLeaf(upload.Name) || seen[key] {
			return "", fmt.Errorf("无效或重复的附件名 %q", upload.Name)
		}
		seen[key] = true
		var src io.ReadCloser
		if upload.Path != "" {
			st, err := os.Lstat(upload.Path)
			if err != nil {
				return "", err
			}
			if !st.Mode().IsRegular() {
				return "", fmt.Errorf("附件 %q 不是普通文件", upload.Name)
			}
			if upload.Size != 0 && upload.Size != st.Size() {
				return "", fmt.Errorf("附件 %q 在读取前发生变化", upload.Name)
			}
			src, err = os.Open(upload.Path)
			if err != nil {
				return "", err
			}
		} else if upload.Data != nil {
			src = io.NopCloser(bytes.NewReader(upload.Data))
		} else {
			return "", fmt.Errorf("附件 %q 缺少内容", upload.Name)
		}
		dst, err := root.OpenFile(filepath.Join(stage, upload.Name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			src.Close()
			return "", err
		}
		h := sha256.New()
		sniff := &sniffWriter{}
		writers := []io.Writer{dst, h}
		if !upload.IsImage {
			writers = append(writers, sniff)
		}
		size, copyErr := io.CopyBuffer(io.MultiWriter(writers...), src, buf)
		if err := errors.Join(copyErr, src.Close(), dst.Sync(), dst.Close()); err != nil {
			return "", err
		}
		sum := hex.EncodeToString(h.Sum(nil))
		if upload.Size != 0 && upload.Size != size {
			return "", fmt.Errorf("附件 %q 大小发生变化", upload.Name)
		}
		if upload.SHA256 != "" && !strings.EqualFold(upload.SHA256, sum) {
			return "", fmt.Errorf("附件 %q 校验值不一致", upload.Name)
		}
		image := upload.IsImage || isImageData(sniff.head[:sniff.n])
		list = append(list, staged{Name: upload.Name, SHA256: sum, Size: size, Image: image})
	}
	tx, err := p.DB.Begin()
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	if _, err = tx.Exec("INSERT INTO upload_batches(id,session_id,created_ms,consumed_ms) VALUES(?,?,?,0)", id, s.ID, time.Now().UnixMilli()); err != nil {
		return "", err
	}
	for i, f := range list {
		if _, err = tx.Exec("INSERT INTO upload_files(batch_id,idx,name,size,sha256,image) VALUES(?,?,?,?,?,?)",
			id, i, f.Name, f.Size, f.SHA256, f.Image); err != nil {
			return "", err
		}
	}
	// A same-directory rename publishes the complete set of files at once.
	if err = os.Rename(filepath.Join(root.Name(), stage), filepath.Join(root.Name(), dir)); err != nil {
		return "", err
	}
	stage = dir
	if err = tx.Commit(); err != nil {
		return "", err
	}
	ok = true
	return id, nil
}

func (p *Project) Discard(s Session, id string) error {
	dir, err := uploadPath(s, id)
	if err != nil {
		return err
	}
	root, err := p.uploadRoot(s)
	if err != nil {
		return err
	}
	defer root.Close()
	if _, err = p.DB.Exec("DELETE FROM upload_batches WHERE id=? AND session_id=?", id, s.ID); err != nil {
		return err
	}
	return root.RemoveAll(dir)
}

// Only a committed upload for this session can be referenced.
func (p *Project) Uploads(s Session, id string) ([]Upload, error) {
	if id == "" {
		return nil, errors.New("missing upload_ref")
	}
	batches, err := p.uploads(s, id)
	if err != nil {
		return nil, err
	}
	if len(batches) != 1 {
		return nil, errors.New("upload_ref 不存在或已失效")
	}
	return batches[0].Files, nil
}

func uploadImagePath(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	var head [512]byte
	n, _ := io.ReadFull(f, head[:])
	return isImageData(head[:n])
}

type UploadBatchInfo struct {
	ID         string   `json:"upload_ref"`
	CreatedMS  int64    `json:"created_ms"`
	Consumed   bool     `json:"consumed"`
	TotalBytes int64    `json:"total_bytes"`
	Files      []Upload `json:"files"`
}

// ListUploads only exposes batches published by Stage's transaction.
func (p *Project) ListUploads(s Session) ([]UploadBatchInfo, error) {
	return p.uploads(s, "")
}

func (p *Project) uploads(s Session, id string) ([]UploadBatchInfo, error) {
	rows, err := p.DB.Query(`SELECT b.id,b.created_ms,b.consumed_ms!=0,f.name,f.size,f.sha256,f.image
 FROM upload_batches b JOIN upload_files f ON f.batch_id=b.id
 WHERE b.session_id=? AND (?='' OR b.id=?)
 ORDER BY b.created_ms DESC,b.id,f.idx`, s.ID, id, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	base := p.Dir
	if s.Role != "main" {
		base = s.WorkDir
	}
	var batches []UploadBatchInfo
	var dir string
	for rows.Next() {
		var batch UploadBatchInfo
		var f Upload
		if err := rows.Scan(&batch.ID, &batch.CreatedMS, &batch.Consumed, &f.Name, &f.Size, &f.SHA256, &f.IsImage); err != nil {
			return nil, err
		}
		if len(batches) == 0 || batches[len(batches)-1].ID != batch.ID {
			dir, err = uploadPath(s, batch.ID)
			if err != nil {
				return nil, err
			}
			batches = append(batches, batch)
		}
		f.Path = filepath.Join(base, dir, f.Name)
		b := &batches[len(batches)-1]
		b.Files = append(b.Files, f)
		b.TotalBytes += f.Size
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if id != "" && len(batches) > 0 {
		for _, f := range batches[0].Files {
			st, err := os.Lstat(f.Path)
			if err != nil || !st.Mode().IsRegular() || st.Size() != f.Size {
				return nil, fmt.Errorf("上传附件 %q 已损坏或丢失", f.Name)
			}
		}
	}
	return batches, nil
}

func (p *Project) MarkUploadConsumed(id string) {
	_, _ = p.DB.Exec("UPDATE upload_batches SET consumed_ms=? WHERE id=? AND consumed_ms=0", time.Now().UnixMilli(), id)
}
