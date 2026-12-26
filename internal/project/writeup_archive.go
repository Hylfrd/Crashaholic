package project

import (
	"archive/zip"
	"database/sql"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/google/uuid"
)

func writeupArchiveName(publication string) string {
	return "writeup-" + publication + ".zip"
}

// publishWriteupArchive packages the exact published Markdown and the asset
// manifest produced by copyWriteupScreenshots. The caller holds p.mu.
func (p *Project) publishWriteupArchive(c Challenge, s Session, publication, rel string, markdown []byte, assets []string) (string, error) {
	tmp, err := os.CreateTemp(c.Dir, ".writeup-package-")
	if err != nil {
		return "", err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)

	zw := zip.NewWriter(tmp)
	header := &zip.FileHeader{Name: "writeup.md", Method: zip.Deflate}
	writer, err := zw.CreateHeader(header)
	if err == nil {
		_, err = writer.Write(markdown)
	}
	for _, asset := range assets {
		if err != nil {
			break
		}
		relSlash := filepath.ToSlash(asset)
		if !filepath.IsLocal(filepath.FromSlash(relSlash)) || !strings.HasPrefix(relSlash, "writeup-assets/"+publication+"/") {
			err = errors.New("invalid writeup package manifest entry")
			break
		}
		path := filepath.Join(c.Dir, filepath.FromSlash(relSlash))
		info, statErr := os.Lstat(path)
		if statErr != nil {
			err = statErr
			break
		}
		if !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > 8<<20 {
			err = errors.New("invalid writeup package asset")
			break
		}
		in, openErr := os.Open(path)
		if openErr != nil {
			err = openErr
			break
		}
		entry, createErr := zw.CreateHeader(&zip.FileHeader{Name: relSlash, Method: zip.Deflate})
		if createErr == nil {
			_, createErr = io.Copy(entry, in)
		}
		_ = in.Close()
		if createErr != nil {
			err = createErr
		}
	}
	if closeErr := zw.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = errors.Join(tmp.Sync(), tmp.Close())
	} else {
		_ = tmp.Close()
	}
	if err != nil {
		return "", err
	}

	final := filepath.Join(c.Dir, rel)
	if err = os.Rename(tmpName, final); err != nil {
		return "", err
	}
	id := uuid.NewString()
	if _, err = p.DB.Exec("INSERT INTO artifacts VALUES(?,?,?,?,?)", id, s.ID, s.ChallengeID, s.Version, rel); err != nil {
		_ = os.Remove(final)
		return "", err
	}
	return id, nil
}

// EnsureWriteupArchive returns the download artifact for the current
// publication, creating it on demand for reports published before archive
// support existed (or recovered from an interrupted publication). The caller
// receives sql.ErrNoRows when this session has no currently valid publication.
func (p *Project) EnsureWriteupArchive(sessionID string) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	s, err := p.Session(sessionID)
	if err != nil {
		return "", err
	}
	if s.Role != "writeup" {
		return "", sql.ErrNoRows
	}
	c, err := p.Challenge(s.ChallengeID)
	if err != nil {
		return "", err
	}
	if s.Version != c.Version {
		return "", sql.ErrNoRows
	}
	var publication string
	err = p.DB.QueryRow(`SELECT a.id FROM artifacts a
 JOIN sessions s ON s.id=a.session_id AND s.challenge_id=a.challenge_id AND s.version=a.version
 JOIN writeup_sessions w ON w.session_id=s.id AND w.version=s.version
 JOIN current_flags f ON f.id=w.flag_id AND f.challenge_id=? AND f.status<>'REJECTED'
 JOIN challenges c ON c.id=a.challenge_id AND c.version=a.version
 WHERE s.id=? AND s.role='writeup' AND a.path='writeup.md'
 ORDER BY a.rowid DESC LIMIT 1`, c.ID, sessionID).Scan(&publication)
	if err != nil {
		return "", err
	}
	rel := writeupArchiveName(publication)
	var existing string
	err = p.DB.QueryRow(`SELECT id FROM artifacts WHERE session_id=? AND challenge_id=? AND version=? AND path=?
 ORDER BY rowid DESC LIMIT 1`, sessionID, c.ID, c.Version, rel).Scan(&existing)
	if err == nil {
		return existing, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	reportPath := filepath.Join(c.Dir, "writeup.md")
	info, err := os.Lstat(reportPath)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 16<<20 {
		return "", errors.New("当前 Writeup 文件不可打包")
	}
	markdown, err := os.ReadFile(reportPath)
	if err != nil {
		return "", err
	}
	var assets []string
	assetDir := filepath.Join(c.Dir, "writeup-assets", publication)
	if entries, readErr := os.ReadDir(assetDir); readErr == nil {
		for _, entry := range entries {
			if entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
				continue
			}
			info, infoErr := entry.Info()
			if infoErr != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > 8<<20 {
				continue
			}
			assets = append(assets, "writeup-assets/"+publication+"/"+entry.Name())
		}
	} else if !errors.Is(readErr, os.ErrNotExist) {
		return "", readErr
	}
	return p.publishWriteupArchive(c, s, publication, rel, markdown, assets)
}
