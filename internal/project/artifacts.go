package project

import (
	"database/sql"
	"errors"
	"os"
	"path"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

// ArtifactDownload is a validated, server-owned file handle. The client never
// supplies a path; it only forwards an artifact ID from a structured action.
type ArtifactDownload struct {
	ArtifactID string `json:"artifact_id"`
	Filename   string `json:"filename"`
	Path       string `json:"path"`
	Size       int64  `json:"size"`
}

func safeDownloadFilename(name, fallback string) string {
	clean := func(value string) string {
		value = strings.TrimSpace(value)
		value = strings.Map(func(r rune) rune {
			switch r {
			case '<', '>', ':', '"', '/', '\\', '|', '?', '*':
				return '_'
			}
			if r < 32 {
				return '_'
			}
			return r
		}, value)
		value = strings.TrimRight(value, ". ")
		if !utf8.ValidString(value) {
			value = ""
		}
		if runes := []rune(value); len(runes) > 160 {
			value = string(runes[:160])
		}
		if value == "" || value == "." || value == ".." {
			return ""
		}
		if !validLeaf(value) {
			value = "_" + value
		}
		if !validLeaf(value) {
			return ""
		}
		return value
	}
	if out := clean(name); out != "" {
		return out
	}
	if out := clean(fallback); out != "" {
		return out
	}
	if out := clean("download.bin"); out != "" {
		return out
	}
	return "download"
}

func (p *Project) ResolveArtifactDownload(id string) (ArtifactDownload, error) {
	var out ArtifactDownload
	id = strings.TrimSpace(id)
	if id == "" {
		return out, errors.New("缺少文件标识")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	var sessionID, challengeID, role, rel, folder, name string
	var artifactVersion, sessionVersion, challengeVersion int
	err := p.DB.QueryRow(`SELECT a.session_id,a.challenge_id,a.version,a.path,s.role,s.version,c.version,c.folder,c.name
 FROM artifacts a
 JOIN sessions s ON s.id=a.session_id AND s.challenge_id=a.challenge_id
 JOIN challenges c ON c.id=a.challenge_id
 WHERE a.id=?`, id).Scan(&sessionID, &challengeID, &artifactVersion, &rel, &role, &sessionVersion, &challengeVersion, &folder, &name)
	if errors.Is(err, sql.ErrNoRows) {
		return out, errors.New("文件不存在或已被清理")
	}
	if err != nil {
		return out, err
	}
	if artifactVersion != sessionVersion || artifactVersion != challengeVersion {
		return out, errors.New("文件属于旧版本，不能下载")
	}
	if !validLeaf(folder) || !filepath.IsLocal(filepath.FromSlash(rel)) {
		return out, errors.New("文件路径无效")
	}
	c := Challenge{ID: challengeID, Name: name, Version: challengeVersion, Dir: filepath.Join(p.Dir, "conversation", folder)}
	if err = p.checkDirs(c.Dir); err != nil {
		return out, errors.New("题目目录不可用")
	}
	var path, filename string
	if role == "writeup" {
		var publication string
		err = p.DB.QueryRow(`SELECT a2.id FROM artifacts a2
 JOIN writeup_sessions w ON w.session_id=a2.session_id AND w.version=a2.version
 JOIN current_flags f ON f.id=w.flag_id AND f.status<>'REJECTED'
 WHERE a2.session_id=? AND a2.challenge_id=? AND a2.version=? AND a2.path='writeup.md'
 ORDER BY a2.rowid DESC LIMIT 1`, sessionID, challengeID, artifactVersion).Scan(&publication)
		if errors.Is(err, sql.ErrNoRows) {
			return out, errors.New("报告已失效或不属于当前候选")
		}
		if err != nil {
			return out, err
		}
		switch rel {
		case "writeup.md":
			if id != publication {
				return out, errors.New("报告文件不属于当前发布")
			}
			filename = safeDownloadFilename(name+"-writeup.md", "writeup.md")
		case writeupArchiveName(publication):
			filename = safeDownloadFilename(name+"-writeup.zip", "writeup.zip")
		default:
			return out, errors.New("报告附件不属于当前发布")
		}
		path = filepath.Join(c.Dir, filepath.FromSlash(rel))
		info, statErr := os.Lstat(path)
		if statErr != nil || !info.Mode().IsRegular() || info.Size() < 0 || info.Size() > 2<<30 {
			return out, errors.New("报告文件不可用或已损坏")
		}
		out.Size = info.Size()
	} else {
		shared := filepath.Join(c.Dir, "work", "shared")
		if err = realDir(shared); err != nil {
			return out, errors.New("共享目录不可用")
		}
		root, openErr := os.OpenRoot(shared)
		if openErr != nil {
			return out, openErr
		}
		defer root.Close()
		info, statErr := root.Lstat(rel)
		if statErr != nil || !info.Mode().IsRegular() || info.Size() < 0 || info.Size() > 2<<30 {
			return out, errors.New("共享文件不可用或类型无效")
		}
		path = filepath.Join(shared, filepath.FromSlash(rel))
		filename = safeDownloadFilename(filepath.Base(filepath.FromSlash(rel)), "artifact.bin")
		out.Size = info.Size()
	}
	out.ArtifactID = id
	out.Filename = filename
	out.Path = path
	return out, nil
}

// ResolveArtifactPath resolves a bounded, session-relative asset reference
// shown in Markdown (for example a published writeup image or a tool
// screenshot). The client never receives arbitrary filesystem access.
func (p *Project) ResolveArtifactPath(sessionID, ref string) (ArtifactDownload, error) {
	var out ArtifactDownload
	ref = strings.TrimSpace(ref)
	if ref == "" || strings.Contains(ref, "\\") || strings.ContainsAny(ref, "\r\n\x00?#") || strings.HasPrefix(ref, "/") || path.Clean(ref) != ref {
		return out, errors.New("文件路径无效")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	s, err := p.Session(sessionID)
	if err != nil {
		return out, err
	}
	var rootPath, rel, filename string
	switch {
	case strings.HasPrefix(ref, "writeup-assets/"):
		parts := strings.Split(ref, "/")
		if len(parts) != 3 || parts[0] != "writeup-assets" || parts[1] == "" || parts[2] == "" || s.ChallengeID == "" || s.Role != "writeup" {
			return out, errors.New("Writeup 附件路径无效")
		}
		c, err := p.Challenge(s.ChallengeID)
		if err != nil {
			return out, err
		}
		if s.Version != c.Version {
			return out, errors.New("Writeup 已换版")
		}
		// Only the currently published writeup may expose its assets.
		var current bool
		if err = p.DB.QueryRow(`SELECT EXISTS(
 SELECT 1 FROM artifacts a
 JOIN writeup_sessions w ON w.session_id=a.session_id AND w.version=a.version
 JOIN current_flags f ON f.id=w.flag_id AND f.challenge_id=a.challenge_id AND f.status<>'REJECTED'
 WHERE a.id=? AND a.session_id=? AND a.challenge_id=? AND a.version=? AND a.path='writeup.md')`,
			parts[1], sessionID, c.ID, s.Version).Scan(&current); err != nil {
			return out, err
		}
		if !current {
			return out, errors.New("Writeup 附件不属于当前发布")
		}
		rootPath, rel, filename = c.Dir, ref, parts[2]
	case strings.HasPrefix(ref, "screenshots/"):
		parts := strings.Split(ref, "/")
		if len(parts) != 2 || parts[1] == "" || s.WorkDir == "" {
			return out, errors.New("截图路径无效")
		}
		rootPath, rel, filename = s.WorkDir, ref, parts[1]
	default:
		return out, errors.New("不支持下载该文件")
	}
	root, err := os.OpenRoot(rootPath)
	if err != nil {
		return out, errors.New("文件目录不可用")
	}
	defer root.Close()
	info, err := root.Lstat(filepath.FromSlash(rel))
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > 2<<30 {
		return out, errors.New("文件不存在或类型无效")
	}
	out.Path = filepath.Join(rootPath, filepath.FromSlash(rel))
	out.Filename = safeDownloadFilename(filename, "attachment.bin")
	out.Size = info.Size()
	return out, nil
}
