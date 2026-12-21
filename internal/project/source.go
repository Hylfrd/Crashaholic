package project

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
)

// Keep display names separate from filesystem keys. Reject Windows device
// names and alternate data streams on every platform, including Unix.
func validLeaf(name string) bool {
	if name == "" || !utf8.ValidString(name) || strings.TrimRight(name, ". ") != name || strings.ContainsAny(name, "<>:\"/\\|?*") || !filepath.IsLocal(name) {
		return false
	}
	for _, r := range name {
		if r < 32 {
			return false
		}
	}
	base, _, _ := strings.Cut(name, ".")
	base = strings.TrimRight(strings.ToUpper(base), " ")
	switch base {
	case "CON", "PRN", "AUX", "NUL", "CONIN$", "CONOUT$":
		return false
	}
	for _, prefix := range []string{"COM", "LPT"} {
		if tail, ok := strings.CutPrefix(base, prefix); ok && utf8.RuneCountInString(tail) == 1 && strings.Contains("0123456789¹²³", tail) {
			return false
		}
	}
	return true
}

func folderName(name, id string) string {
	if len(name) > 120 || !validLeaf(name) || strings.HasPrefix(name, ".") {
		return "item-" + id[:8]
	}
	return name
}

func realDir(path string) error {
	st, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("not a directory: %s", path)
	}
	return nil
}

// Reject replaced intermediate directories before handing an absolute path
// to another package. Callers still use os.Root for operations inside it.
func (p *Project) checkDirs(path string) error {
	rel, err := filepath.Rel(p.Dir, path)
	if err != nil || !filepath.IsLocal(rel) {
		return errors.New("invalid project path")
	}
	current := p.Dir
	for _, elem := range strings.Split(rel, string(filepath.Separator)) {
		current = filepath.Join(current, elem)
		if err = realDir(current); err != nil {
			return err
		}
	}
	return nil
}

func sourceDir(dir string, version int) string {
	return filepath.Join(dir, "source", fmt.Sprintf("v%03d", version))
}

type scanner interface{ Scan(...any) error }

const challengeSelect = "SELECT id,name,folder,source,external_id,category,version,digest FROM challenges"

func (p *Project) readChallenge(row scanner) (Challenge, string, error) {
	var c Challenge
	var folder, digest string
	if err := row.Scan(&c.ID, &c.Name, &folder, &c.Source, &c.ExternalID, &c.Category, &c.Version, &digest); err != nil {
		return c, "", err
	}
	if !validLeaf(folder) {
		return c, "", errors.New("invalid challenge folder")
	}
	c.Dir = filepath.Join(p.Dir, "conversation", folder)
	c.SourceDir = sourceDir(c.Dir, c.Version)
	if err := p.checkDirs(c.SourceDir); err != nil {
		return c, "", err
	}
	return c, digest, nil
}

func (p *Project) Challenge(id string) (Challenge, error) {
	c, _, err := p.readChallenge(p.DB.QueryRow(challengeSelect+" WHERE id=?", id))
	return c, err
}

// SharedDir validates each component relative to the project root, even
// when the platform uses a different canonical name for the temp directory.
func (p *Project) SharedDir(c Challenge) (string, error) {
	dir := filepath.Join(c.Dir, "work", "shared")
	return dir, p.checkDirs(dir)
}

func (p *Project) Challenges() ([]Challenge, error) {
	rows, err := p.DB.Query(challengeSelect + " ORDER BY rowid")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Challenge{}
	for rows.Next() {
		c, _, err := p.readChallenge(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// snapshotDigest uses deterministic JSON field and map ordering. The ID is
// assigned by the local store, and is deliberately excluded from the snapshot.
func snapshotDigest(in Input) (string, error) {
	in.ID = ""
	// JSON encodes a nil byte slice as null and an empty file as "". The
	// filesystem represents both as a zero-byte file, so hash them alike.
	in.Attachments = maps.Clone(in.Attachments)
	in.Images = maps.Clone(in.Images)
	for _, files := range []map[string][]byte{in.Attachments, in.Images} {
		for key, data := range files {
			if data == nil {
				files[key] = []byte{}
			}
		}
	}
	data, err := json.Marshal(in)
	if err != nil {
		return "", err
	}
	hash := sha256.Sum256(data)
	return hex.EncodeToString(hash[:]), nil
}

func materialize(dir string, in Input) error {
	if err := os.WriteFile(filepath.Join(dir, "description.md"), []byte(in.Description), 0600); err != nil {
		return err
	}
	if len(in.Manifest) > 0 {
		if err := os.WriteFile(filepath.Join(dir, "manifest.json"), in.Manifest, 0600); err != nil {
			return err
		}
	}
	hints := map[string][]byte{}
	for i, text := range in.Hints {
		hints[fmt.Sprintf("%03d.md", i+1)] = []byte(text)
	}
	for group, files := range map[string]map[string][]byte{"attachments": in.Attachments, "images": in.Images, "hints": hints} {
		target := filepath.Join(dir, group)
		if err := os.Mkdir(target, 0700); err != nil {
			return err
		}
		used := map[string]bool{}
		for name, data := range files {
			key := strings.ToLower(name)
			if !validLeaf(name) || used[key] {
				return fmt.Errorf("invalid or duplicate %s filename %q", group, name)
			}
			used[key] = true
			if err := os.WriteFile(filepath.Join(target, name), data, 0600); err != nil {
				return err
			}
		}
	}
	return nil
}

// Import publishes a complete snapshot. New manual inputs are distinct even
// when titles match. Updating by ID preserves the external identity and folder.
func (p *Project) Import(in Input) (Challenge, bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	var c Challenge
	var previous string
	var err error
	switch {
	case in.ID != "":
		c, previous, err = p.readChallenge(p.DB.QueryRow(challengeSelect+" WHERE id=?", in.ID))
		if err != nil {
			return c, false, err
		}
		if in.ExternalID != "" && in.ExternalID != c.ExternalID || in.Source != "" && in.Source != c.Source {
			return c, false, errors.New("cannot change source identity")
		}
		in.ExternalID, in.Source = c.ExternalID, c.Source
	case in.ExternalID != "":
		c, previous, err = p.readChallenge(p.DB.QueryRow(challengeSelect+" WHERE source=? AND external_id=?", in.Source, in.ExternalID))
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return c, false, err
		}
	}
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" {
		return c, false, errors.New("missing challenge name")
	}
	digest, err := snapshotDigest(in)
	if err != nil {
		return c, false, err
	}
	if digest == previous {
		return c, false, nil
	}
	stage, err := os.MkdirTemp(p.Dir, ".incoming-")
	if err != nil {
		return c, false, err
	}
	defer os.RemoveAll(stage)
	if err = materialize(stage, in); err != nil {
		return c, false, err
	}
	for _, name := range []string{"conversation", "session"} {
		if err = realDir(filepath.Join(p.Dir, name)); err != nil {
			return c, false, err
		}
	}
	fresh := c.ID == ""
	if fresh {
		c.ID = uuid.NewString()
		folder := folderName(in.Name, c.ID)
		siblings, err := os.ReadDir(filepath.Join(p.Dir, "conversation"))
		if err != nil {
			return c, false, err
		}
		for _, sibling := range siblings {
			if strings.EqualFold(folder, sibling.Name()) {
				folder += "-" + c.ID[:8]
				break
			}
		}
		c.Dir = filepath.Join(p.Dir, "conversation", folder)
		if err = os.Mkdir(c.Dir, 0700); err != nil {
			return c, false, err
		}
		for _, name := range []string{"source", "work", "work/shared"} {
			if err = os.Mkdir(filepath.Join(c.Dir, name), 0700); err != nil {
				return c, false, err
			}
		}
		if err = os.Mkdir(filepath.Join(p.Dir, "session", folder), 0700); err != nil {
			return c, false, err
		}
	}
	if err = realDir(c.Dir); err != nil {
		return c, false, err
	}
	src := filepath.Join(c.Dir, "source")
	if err = realDir(src); err != nil {
		return c, false, err
	}
	c.Name, c.Category, c.Source, c.ExternalID = in.Name, in.Category, in.Source, in.ExternalID
	// A crash after publishing files but before committing the index may leave
	// an orphan snapshot. Never reuse its version or overwrite its contents.
	for {
		c.Version++
		c.SourceDir = sourceDir(c.Dir, c.Version)
		if _, err = os.Lstat(c.SourceDir); errors.Is(err, os.ErrNotExist) {
			break
		}
		if err != nil {
			return c, false, err
		}
	}
	tx, err := p.DB.Begin()
	if err != nil {
		return c, false, err
	}
	defer tx.Rollback()
	_, err = tx.Exec(`INSERT INTO challenges(id,name,folder,source,external_id,category,version,digest)
 VALUES(?,?,?,?,?,?,?,?) ON CONFLICT(id) DO UPDATE SET name=excluded.name,category=excluded.category,version=excluded.version,digest=excluded.digest`,
		c.ID, c.Name, filepath.Base(c.Dir), c.Source, c.ExternalID, c.Category, c.Version, digest)
	if err != nil {
		return c, false, err
	}
	kind := "source_updated"
	if fresh {
		kind = "challenge_created"
	}
	if err = emit(tx, kind, c.ID, "", fmt.Sprintf("v%03d %s", c.Version, c.Name)); err != nil {
		return c, false, err
	}
	if err = os.Rename(stage, c.SourceDir); err != nil {
		return c, false, err
	}
	if err = tx.Commit(); err != nil {
		return c, false, err
	}
	if !fresh {
		return c, true, p.archiveWriteup(c)
	}
	return c, true, nil
}

// Input reads the current snapshot for an explicit merge by the importer.
func (p *Project) Input(id string) (Input, error) {
	c, digest, err := p.readChallenge(p.DB.QueryRow(challengeSelect+" WHERE id=?", id))
	if err != nil {
		return Input{}, err
	}
	in := Input{ID: id, Name: c.Name, Category: c.Category, Source: c.Source, ExternalID: c.ExternalID, Attachments: map[string][]byte{}, Images: map[string][]byte{}}
	root, err := os.OpenRoot(c.SourceDir)
	if err != nil {
		return Input{}, err
	}
	defer root.Close()
	b, err := root.ReadFile("description.md")
	if err != nil {
		return Input{}, err
	}
	in.Description = string(b)
	if raw, e := root.ReadFile("manifest.json"); e == nil {
		in.Manifest = raw
	} else if !errors.Is(e, fs.ErrNotExist) {
		return Input{}, e
	}
	for _, group := range []string{"attachments", "images", "hints"} {
		entries, err := fs.ReadDir(root.FS(), group)
		if err != nil {
			return Input{}, err
		}
		if group == "hints" {
			in.Hints = make([]string, len(entries))
		}
		for _, e := range entries {
			if !e.Type().IsRegular() {
				return Input{}, errors.New("unexpected material in source")
			}
			b, err = root.ReadFile(filepath.Join(group, e.Name()))
			if err != nil {
				return Input{}, err
			}
			switch group {
			case "attachments":
				in.Attachments[e.Name()] = b
			case "images":
				in.Images[e.Name()] = b
			case "hints":
				index, err := strconv.Atoi(strings.TrimSuffix(e.Name(), ".md"))
				if err != nil || index <= 0 || index > len(entries) || fmt.Sprintf("%03d.md", index) != e.Name() {
					return Input{}, errors.New("invalid hint index")
				}
				in.Hints[index-1] = string(b)
			}
		}
	}
	if actual, err := snapshotDigest(in); err != nil || actual != digest {
		return Input{}, errors.New("source snapshot has changed outside the importer")
	}
	return in, nil
}
