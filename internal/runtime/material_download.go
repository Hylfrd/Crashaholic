package runtime

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Autumn-27/norma/tool"
	"github.com/Hylfrd/Crashaholic/internal/contest"
	"github.com/Hylfrd/Crashaholic/internal/project"
	"github.com/google/uuid"
)

const materialSchema = `
CREATE TABLE IF NOT EXISTS material_batches(
 id TEXT PRIMARY KEY,server TEXT NOT NULL,external_id TEXT NOT NULL,
 payload TEXT NOT NULL,status TEXT NOT NULL DEFAULT 'pending',error TEXT NOT NULL DEFAULT '',
 created_ms INTEGER NOT NULL,updated_ms INTEGER NOT NULL);
CREATE UNIQUE INDEX IF NOT EXISTS material_batches_active
 ON material_batches(server,external_id) WHERE status IN ('pending','running');
CREATE TABLE IF NOT EXISTS material_downloads(
 batch_id TEXT NOT NULL REFERENCES material_batches(id) ON DELETE CASCADE,
 idx INTEGER NOT NULL,name TEXT NOT NULL,target TEXT NOT NULL,url TEXT NOT NULL DEFAULT '',
 bytes_total INTEGER NOT NULL DEFAULT 0,bytes_done INTEGER NOT NULL DEFAULT 0,
 sha256 TEXT NOT NULL DEFAULT '',image INTEGER NOT NULL DEFAULT 0,
 status TEXT NOT NULL DEFAULT 'pending',error TEXT NOT NULL DEFAULT '',
 updated_ms INTEGER NOT NULL,PRIMARY KEY(batch_id,idx),UNIQUE(batch_id,name));
`

type materialInputFile struct {
	Name   string
	URL    string
	Image  bool
	Data   []byte `json:"-"`
	Size   int64
	SHA256 string
}

type materialBatchPayload struct {
	Server      string          `json:"server"`
	ExternalID  string          `json:"external_id"`
	Name        string          `json:"name"`
	Category    string          `json:"category,omitempty"`
	Difficulty  string          `json:"difficulty,omitempty"`
	Description string          `json:"description"`
	Environment json.RawMessage `json:"environment,omitempty"`
	Hints       []string        `json:"hints,omitempty"`
	FilesHash   string          `json:"files_hash,omitempty"`
}

func hashFilePath(path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.CopyBuffer(h, f, make([]byte, 1<<20))
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

// queueMaterialBatch persists the registration and all attachment sources
// before starting workers. The model receives a batch id immediately instead
// of waiting inside a tool call for a multi-gigabyte transfer.
func (r *Runtime) queueMaterialBatch(payload materialBatchPayload, files []materialInputFile) (string, error) {
	for i := range files {
		f := &files[i]
		if !validRegisteredFileName(f.Name) {
			return "", fmt.Errorf("附件名称无效：%s", f.Name)
		}
		f.URL = strings.TrimSpace(f.URL)
		if f.URL == "" {
			f.Size = int64(len(f.Data))
			if f.SHA256 == "" {
				f.SHA256 = fmt.Sprintf("%x", sha256.Sum256(f.Data))
			}
		}
	}
	payload.FilesHash = fmt.Sprintf("%x", sha256.Sum256([]byte(marshal(files))))
	rawPayload, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	id := uuid.NewString()
	dir := filepath.Join(r.P.Dir, ".material-incoming", id)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	ok := false
	defer func() {
		if !ok {
			_ = os.RemoveAll(dir)
		}
	}()
	// Keep filenames and sidecars disjoint and disk writes outside the
	// transaction that serializes active batches for a challenge.
	for i, f := range files {
		if f.URL == "" {
			if err := os.WriteFile(filepath.Join(dir, fmt.Sprint(i)), f.Data, 0600); err != nil {
				return "", err
			}
		}
	}
	now := time.Now().UnixMilli()
	tx, err := r.P.DB.Begin()
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	var existing, previous string
	err = tx.QueryRow(`SELECT id,payload FROM material_batches
 WHERE server=? AND external_id=? AND status IN ('pending','running')`, payload.Server, payload.ExternalID).Scan(&existing, &previous)
	if err == nil {
		if previous != string(rawPayload) {
			return "", fmt.Errorf("同题批次 %s 仍在处理，材料已变更，未覆盖；请在原批次结束后重新登记", existing)
		}
		return existing, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	if _, err = tx.Exec(`INSERT INTO material_batches(id,server,external_id,payload,status,created_ms,updated_ms)
 VALUES(?,?,?,?,'pending',?,?)`, id, payload.Server, payload.ExternalID, string(rawPayload), now, now); err != nil {
		return "", err
	}
	for i, file := range files {
		target := filepath.Join(dir, fmt.Sprint(i))
		status := "ready"
		if file.URL != "" {
			target += ".part"
			status = "pending"
		}
		if _, err = tx.Exec(`INSERT INTO material_downloads
 (batch_id,idx,name,target,url,bytes_total,bytes_done,sha256,image,status,updated_ms)
 VALUES(?,?,?,?,?,?,?,?,?,?,?)`, id, i, file.Name, target, file.URL, file.Size, file.Size, file.SHA256, file.Image, status, now); err != nil {
			return "", err
		}
	}
	if err = tx.Commit(); err != nil {
		return "", err
	}
	ok = true
	r.wg.Add(1)
	go r.runMaterialBatch(id)
	return id, nil
}

func (r *Runtime) recoverMaterialBatches() error {
	rows, err := r.P.DB.Query("SELECT id FROM material_batches WHERE status IN ('pending','running')")
	if err != nil {
		return err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, id := range ids {
		r.wg.Add(1)
		go r.runMaterialBatch(id)
	}
	return nil
}

// A resumed window has a fresh context even when P is pressed twice before
// a blocked request returns. Cancellation of the old window is not a retry.
func (r *Runtime) materialWindow(server string) (context.Context, error) {
	for r.ctx.Err() == nil {
		r.mu.Lock()
		ctx := r.windowCtx
		r.mu.Unlock()
		if ctx != nil && ctx.Err() == nil {
			o, err := r.Options()
			if err != nil {
				return nil, err
			}
			if o.Server != server {
				return nil, errors.New("项目平台已变更，未继续下载旧平台附件")
			}
			if o.InWindow(r.P.Info.Mode) {
				return ctx, nil
			}
		}
		select {
		case <-r.ctx.Done():
			return nil, r.ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
	return nil, r.ctx.Err()
}

type materialDownloadRow struct {
	Index, Image  int
	Name, Target  string
	URL           string
	Total, Done   int64
	SHA256        string
	Status, Error string
}

func (r *Runtime) loadMaterialDownloads(batchID string) ([]materialDownloadRow, error) {
	rows, err := r.P.DB.Query(`SELECT idx,name,target,url,bytes_total,bytes_done,sha256,image,status,error
 FROM material_downloads WHERE batch_id=? ORDER BY idx`, batchID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []materialDownloadRow
	for rows.Next() {
		var row materialDownloadRow
		if err := rows.Scan(&row.Index, &row.Name, &row.Target, &row.URL, &row.Total, &row.Done, &row.SHA256, &row.Image, &row.Status, &row.Error); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

func (r *Runtime) runMaterialBatch(batchID string) {
	defer r.wg.Done()
	var raw string
	if err := r.P.DB.QueryRow("SELECT payload FROM material_batches WHERE id=?", batchID).Scan(&raw); err != nil {
		r.finishMaterialBatchError(batchID, err.Error())
		return
	}
	var payload materialBatchPayload
	if json.Unmarshal([]byte(raw), &payload) != nil {
		r.finishMaterialBatchError(batchID, "保存的登记参数无效")
		return
	}
	if err := r.processMaterialBatch(batchID, payload); err != nil {
		if r.ctx.Err() != nil {
			_, _ = r.P.DB.Exec("UPDATE material_batches SET status='pending',updated_ms=? WHERE id=?", time.Now().UnixMilli(), batchID)
		} else {
			r.finishMaterialBatchError(batchID, err.Error())
		}
		return
	}
	if _, err := r.P.DB.Exec("UPDATE material_batches SET status='complete',error='',updated_ms=? WHERE id=?", time.Now().UnixMilli(), batchID); err != nil {
		r.finishMaterialBatchError(batchID, err.Error())
		return
	}
	_ = r.P.Emit("material_ready", "", r.P.Info.MainID, batchID)
}

func (r *Runtime) processMaterialBatch(batchID string, payload materialBatchPayload) error {
	server := payload.Server
	if _, err := r.materialWindow(server); err != nil {
		return err
	}
	if _, err := r.P.DB.Exec("UPDATE material_batches SET status='running',error='',updated_ms=? WHERE id=?", time.Now().UnixMilli(), batchID); err != nil {
		return err
	}
	rows, err := r.loadMaterialDownloads(batchID)
	if err != nil {
		return err
	}

	var wg sync.WaitGroup
	sem := make(chan struct{}, 4)
	failures := make([]error, len(rows))
	for i, row := range rows {
		if row.Status == "complete" || row.Status == "ready" {
			continue
		}
		if row.URL == "" {
			failures[i] = fmt.Errorf("%s: 缺少来源", row.Name)
			continue
		}
		sem <- struct{}{}
		wg.Go(func() {
			defer func() { <-sem }()
			if err := r.downloadMaterialFile(batchID, server, row); err != nil {
				failures[i] = fmt.Errorf("%s: %w", row.Name, err)
			}
		})
	}
	wg.Wait()
	if err := errors.Join(failures...); err != nil {
		return err
	}
	rows, err = r.loadMaterialDownloads(batchID)
	if err != nil {
		return err
	}
	files := make([]project.FileRef, 0, len(rows))
	manifest := contest.Manifest{Known: true, Files: []contest.FileState{}}
	for _, row := range rows {
		st, err := os.Lstat(row.Target)
		if err != nil || !st.Mode().IsRegular() || st.Size() != row.Total {
			return fmt.Errorf("附件 %s 下载完成但文件丢失或大小变化", row.Name)
		}
		files = append(files, project.FileRef{Name: row.Name, Size: row.Total, SHA256: row.SHA256, Image: row.Image != 0, Path: row.Target})
		manifest.Files = append(manifest.Files, contest.FileState{Name: row.Name, State: "verified", Bytes: row.Total, Digest: row.SHA256})
	}
	rawManifest, err := json.Marshal(manifest)
	if err != nil {
		return err
	}
	in := project.Input{Manifest: rawManifest, Source: server, ExternalID: payload.ExternalID, Name: payload.Name, Category: payload.Category,
		Description: payload.Description, Environment: payload.Environment, Hints: payload.Hints, Files: files}
	for {
		ctx, err := r.materialWindow(server)
		if err != nil {
			return err
		}
		c, _, importErr := r.Import(in)
		err = importErr
		if err == nil && payload.Difficulty != "" {
			err = r.setChallengeDifficulty(c.ID, payload.Difficulty)
		}
		if err == nil || (ctx.Err() == nil && r.live(server)) {
			return err
		}
	}
}

func (r *Runtime) downloadMaterialFile(batchID, server string, row materialDownloadRow) error {
	failures := 0
	for {
		ctx, err := r.materialWindow(server)
		if err != nil {
			return err
		}
		err = r.transferMaterial(ctx, batchID, server, row)
		if err == nil {
			return nil
		}
		var done int64
		if st, statErr := os.Stat(row.Target); statErr == nil {
			done = st.Size()
		}
		if ctx.Err() != nil {
			_, _ = r.P.DB.Exec("UPDATE material_downloads SET bytes_done=?,updated_ms=? WHERE batch_id=? AND idx=?", done, time.Now().UnixMilli(), batchID, row.Index)
			continue
		}
		failures++
		_, _ = r.P.DB.Exec("UPDATE material_downloads SET bytes_done=?,error=?,updated_ms=? WHERE batch_id=? AND idx=?", done, err.Error(), time.Now().UnixMilli(), batchID, row.Index)
		if failures > maxRunRetries {
			return fmt.Errorf("自动重试 %d 次仍失败：%w", maxRunRetries, err)
		}
		if err := r.sleepRetry(ctx, retryDelay(failures)); err != nil && ctx.Err() == nil {
			return err
		}
	}
}

func (r *Runtime) transferMaterial(ctx context.Context, batchID, server string, row materialDownloadRow) error {
	client, err := r.openPlatform(ctx, server)
	if err != nil {
		return fmt.Errorf("平台连接失败：%w", err)
	}
	defer client.Close()
	var lastUpdate time.Time
	var lastBytes int64
	progress := func(done, total int64) {
		if done-lastBytes < 4<<20 && time.Since(lastUpdate) < time.Second {
			return
		}
		lastUpdate, lastBytes = time.Now(), done
		_, _ = r.P.DB.Exec("UPDATE material_downloads SET bytes_done=?,bytes_total=?,updated_ms=? WHERE batch_id=? AND idx=?", done, total, time.Now().UnixMilli(), batchID, row.Index)
	}
	part := row.Target
	result, err := client.DownloadPublicFile(ctx, row.URL, part, progress)
	if err != nil {
		return err
	}
	if !result.Complete {
		return errors.New("附件下载未完成")
	}
	sum, size, err := hashFilePath(part)
	if err != nil {
		return err
	}
	finalPath := strings.TrimSuffix(part, ".part")
	if err := os.Rename(part, finalPath); err != nil {
		return err
	}
	_, err = r.P.DB.Exec(`UPDATE material_downloads SET target=?,bytes_total=?,bytes_done=?,sha256=?,image=?,status='complete',error='',updated_ms=?
 WHERE batch_id=? AND idx=?`, finalPath, size, size, sum, downloadedImage(finalPath), time.Now().UnixMilli(), batchID, row.Index)
	if err == nil {
		_ = r.P.Emit("material_downloaded", "", r.P.Info.MainID, row.Name)
	}
	return err
}

func downloadedImage(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	var head [512]byte
	n, _ := io.ReadFull(f, head[:])
	return strings.HasPrefix(http.DetectContentType(head[:n]), "image/")
}

func (r *Runtime) finishMaterialBatchError(batchID, message string) {
	now := time.Now().UnixMilli()
	_, _ = r.P.DB.Exec("UPDATE material_batches SET status='failed',error=?,updated_ms=? WHERE id=?", message, now, batchID)
	_ = r.P.Emit("material_failed", "", r.P.Info.MainID, message)
}

// Track only background work that still needs observation. Terminal batches
// are announced through material_ready/material_failed and remain available
// through project_events.
func (r *Runtime) materialStatusAvailable() bool {
	if r == nil || r.P == nil || r.P.DB == nil {
		return false
	}
	var available int
	if err := r.P.DB.QueryRow(`SELECT EXISTS(
 SELECT 1 FROM material_batches WHERE status IN ('pending','running'))`).Scan(&available); err != nil {
		return false
	}
	return available != 0
}

func (r *Runtime) materialStatusTool() tool.CoreTool {
	return spec("material_status", "查看平台题附件后台下载/登记任务的进度。可在 challenge_from_observation 返回 downloading 后的后续轮查看。", []field{{name: "batch_id", optional: true}}, func(a args) (any, error) {
		id := strings.TrimSpace(a["batch_id"])
		rows, err := r.P.DB.Query(`SELECT id,external_id,status,error,created_ms,updated_ms FROM material_batches
 WHERE (?='' OR id=?) ORDER BY created_ms DESC LIMIT 50`, id, id)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		type batchInfo struct {
			id, external, status, reason string
			created, updated             int64
		}
		var batches []batchInfo
		for rows.Next() {
			var info batchInfo
			if err := rows.Scan(&info.id, &info.external, &info.status, &info.reason, &info.created, &info.updated); err != nil {
				return nil, err
			}
			batches = append(batches, info)
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
		if err := rows.Close(); err != nil {
			return nil, err
		}
		out := make([]map[string]any, 0, len(batches))
		for _, info := range batches {
			files, err := r.loadMaterialDownloads(info.id)
			if err != nil {
				return nil, err
			}
			list := make([]map[string]any, 0, len(files))
			for _, f := range files {
				list = append(list, map[string]any{
					"name": f.Name, "status": f.Status, "bytes_done": f.Done,
					"bytes_total": f.Total, "sha256": f.SHA256, "error": f.Error,
				})
			}
			out = append(out, map[string]any{
				"batch_id": info.id, "external_id": info.external, "status": info.status,
				"error": info.reason, "files": list, "created_ms": info.created, "updated_ms": info.updated,
			})
		}
		return map[string]any{"batches": out}, nil
	})
}
