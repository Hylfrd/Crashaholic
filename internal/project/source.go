package project

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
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

type inputFile struct {
	FileRef
	data []byte
}

type snapshotFileRecord struct {
	FileRef
	ModTimeNS int64 `json:"mod_time_ns"`
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.CopyBuffer(h, f, make([]byte, 1<<20)); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// Normalize streamed files and inline MCP data before hashing the snapshot.
func normalizeInputFiles(in Input) ([]inputFile, error) {
	var files []inputFile
	seen := map[string]bool{}
	add := func(f inputFile) error {
		if !validLeaf(f.Name) {
			return fmt.Errorf("invalid filename %q", f.Name)
		}
		key := strings.ToLower(f.Name)
		if seen[key] {
			return fmt.Errorf("duplicate filename %q", f.Name)
		}
		seen[key] = true
		if f.SHA256 == "" {
			if f.data != nil {
				sum := sha256.Sum256(f.data)
				f.SHA256 = hex.EncodeToString(sum[:])
				f.Size = int64(len(f.data))
			} else {
				sum, err := fileSHA256(f.Path)
				if err != nil {
					return fmt.Errorf("hash %q: %w", f.Name, err)
				}
				f.SHA256 = sum
			}
		}
		f.SHA256 = strings.ToLower(f.SHA256)
		if f.Size < 0 {
			return fmt.Errorf("negative size for %q", f.Name)
		}
		files = append(files, f)
		return nil
	}
	for _, f := range in.Files {
		if f.Path == "" {
			return nil, fmt.Errorf("file %q has no source path", f.Name)
		}
		st, err := os.Lstat(f.Path)
		if err != nil {
			return nil, fmt.Errorf("stat %q: %w", f.Name, err)
		}
		if !st.Mode().IsRegular() {
			return nil, fmt.Errorf("%q is not a regular file", f.Name)
		}
		if f.Size != 0 && f.Size != st.Size() {
			return nil, fmt.Errorf("size changed for %q: got %d, recorded %d", f.Name, st.Size(), f.Size)
		}
		f.Size = st.Size()
		if err := add(inputFile{FileRef: f}); err != nil {
			return nil, err
		}
	}
	for _, group := range []struct {
		image bool
		files map[string][]byte
	}{
		{false, in.Attachments},
		{true, in.Images},
	} {
		for name, data := range group.files {
			if data == nil {
				data = []byte{}
			}
			f := FileRef{Name: name, Size: int64(len(data)), Image: group.image}
			if err := add(inputFile{FileRef: f, data: data}); err != nil {
				return nil, err
			}
		}
	}
	sort.Slice(files, func(i, j int) bool {
		if files[i].Image != files[j].Image {
			return !files[i].Image
		}
		return files[i].Name < files[j].Name
	})
	return files, nil
}

type digestFile struct {
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
	Image  bool   `json:"image,omitempty"`
}

type digestInput struct {
	Version     int              `json:"version"`
	Manifest    json.RawMessage  `json:"manifest,omitempty"`
	Environment json.RawMessage  `json:"environment,omitempty"`
	Name        string           `json:"name"`
	ExternalID  string           `json:"external_id,omitempty"`
	Source      string           `json:"source,omitempty"`
	Category    string           `json:"category,omitempty"`
	Description string           `json:"description"`
	Hints       []string         `json:"hints,omitempty"`
	Provenance  []MaterialSource `json:"provenance,omitempty"`
	Files       []digestFile     `json:"files"`
}

func snapshotDigest(in Input, files []inputFile) (string, error) {
	meta := make([]digestFile, 0, len(files))
	for _, f := range files {
		meta = append(meta, digestFile{Name: f.Name, Size: f.Size, SHA256: f.SHA256, Image: f.Image})
	}
	doc := digestInput{
		Version: 2, Manifest: in.Manifest, Environment: in.Environment,
		Name: in.Name, ExternalID: in.ExternalID, Source: in.Source, Category: in.Category,
		Description: in.Description, Hints: in.Hints, Provenance: in.Provenance, Files: meta,
	}
	data, err := json.Marshal(doc)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	return "v2:" + hex.EncodeToString(sum[:]), nil
}

func copyOrLink(root, source, target string) error {
	within := false
	if root != "" {
		absRoot, rootErr := filepath.Abs(root)
		absSource, sourceErr := filepath.Abs(source)
		if rootErr == nil && sourceErr == nil {
			if rel, err := filepath.Rel(absRoot, absSource); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				within = true
			}
		}
	}
	if within {
		if err := os.Link(source, target); err == nil {
			return nil
		}
	}
	src, err := os.Open(source)
	if err != nil {
		return err
	}
	defer src.Close()
	dst, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	buf := make([]byte, 1<<20)
	_, copyErr := io.CopyBuffer(dst, src, buf)
	closeErr := dst.Close()
	if copyErr == nil {
		copyErr = closeErr
	}
	if copyErr != nil {
		_ = os.Remove(target)
	}
	return copyErr
}

func materialize(dir string, in Input, files []inputFile, linkRoot string) error {
	if err := os.WriteFile(filepath.Join(dir, "description.md"), []byte(in.Description), 0600); err != nil {
		return err
	}
	if len(in.Environment) > 0 {
		if err := os.WriteFile(filepath.Join(dir, "environment.json"), in.Environment, 0600); err != nil {
			return err
		}
	}
	if len(in.Manifest) > 0 {
		if err := os.WriteFile(filepath.Join(dir, "manifest.json"), in.Manifest, 0600); err != nil {
			return err
		}
	}
	if len(in.Provenance) > 0 {
		raw, err := json.MarshalIndent(in.Provenance, "", "  ")
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, "provenance.json"), raw, 0600); err != nil {
			return err
		}
	}
	hints := map[string][]byte{}
	for i, text := range in.Hints {
		hints[fmt.Sprintf("%03d.md", i+1)] = []byte(text)
	}
	for _, group := range []string{"attachments", "images", "hints"} {
		target := filepath.Join(dir, group)
		if err := os.Mkdir(target, 0700); err != nil {
			return err
		}
		if group == "hints" {
			for name, data := range hints {
				if err := os.WriteFile(filepath.Join(target, name), data, 0600); err != nil {
					return err
				}
			}
			continue
		}
		image := group == "images"
		for _, f := range files {
			if f.Image != image {
				continue
			}
			dst := filepath.Join(target, f.Name)
			if f.data != nil {
				err := os.WriteFile(dst, f.data, 0600)
				if err != nil {
					return err
				}
				continue
			}
			if err := copyOrLink(linkRoot, f.Path, dst); err != nil {
				return err
			}
		}
	}
	records := make([]snapshotFileRecord, 0, len(files))
	for _, f := range files {
		group := "attachments"
		if f.Image {
			group = "images"
		}
		st, err := os.Stat(filepath.Join(dir, group, f.Name))
		if err != nil {
			return err
		}
		records = append(records, snapshotFileRecord{
			FileRef:   FileRef{Name: f.Name, Size: f.Size, SHA256: f.SHA256, Image: f.Image},
			ModTimeNS: st.ModTime().UnixNano(),
		})
	}
	rawRecords, err := json.MarshalIndent(records, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, ".ctfagent-files.json"), rawRecords, 0600); err != nil {
		return err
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
	if c.ID != "" && isPlatformInput(in) && !in.SupplementsApplied {
		if err = p.applyStoredSupplements(c, &in); err != nil {
			return c, false, err
		}
	}
	files, err := normalizeInputFiles(in)
	if err != nil {
		return c, false, err
	}
	digest, err := snapshotDigest(in, files)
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
	if err = materialize(stage, in, files, p.Dir); err != nil {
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
	in := Input{ID: id, Name: c.Name, Category: c.Category, Source: c.Source, ExternalID: c.ExternalID}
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
	if raw, e := root.ReadFile("environment.json"); e == nil {
		in.Environment = raw
	} else if !errors.Is(e, fs.ErrNotExist) {
		return Input{}, e
	}
	if raw, e := root.ReadFile("provenance.json"); e == nil {
		if err := json.Unmarshal(raw, &in.Provenance); err != nil {
			return Input{}, errors.New("invalid material provenance")
		}
	} else if !errors.Is(e, fs.ErrNotExist) {
		return Input{}, e
	}
	recordMap := map[string]snapshotFileRecord{}
	raw, err := root.ReadFile(".ctfagent-files.json")
	if err != nil {
		return Input{}, err
	}
	var records []snapshotFileRecord
	if err := json.Unmarshal(raw, &records); err != nil {
		return Input{}, errors.New("invalid source file index")
	}
	for _, record := range records {
		key := fmt.Sprintf("%t:%s", record.Image, strings.ToLower(record.Name))
		if _, exists := recordMap[key]; exists || !validLeaf(record.Name) {
			return Input{}, errors.New("invalid duplicate source file index")
		}
		recordMap[key] = record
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
			switch group {
			case "attachments", "images":
				image := group == "images"
				abs := filepath.Join(c.SourceDir, group, e.Name())
				info, err := e.Info()
				if err != nil {
					return Input{}, err
				}
				key := fmt.Sprintf("%t:%s", image, strings.ToLower(e.Name()))
				record, ok := recordMap[key]
				if !ok {
					return Input{}, errors.New("unexpected material in source")
				}
				sum := record.SHA256
				if record.Size != info.Size() || record.ModTimeNS != info.ModTime().UnixNano() {
					sum, err = fileSHA256(abs)
					if err != nil {
						return Input{}, err
					}
				}
				in.Files = append(in.Files, FileRef{Name: e.Name(), Size: info.Size(), SHA256: sum, Image: image, Path: abs})
			case "hints":
				b, err = root.ReadFile(filepath.Join(group, e.Name()))
				if err != nil {
					return Input{}, err
				}
				index, err := strconv.Atoi(strings.TrimSuffix(e.Name(), ".md"))
				if err != nil || index <= 0 || index > len(entries) || fmt.Sprintf("%03d.md", index) != e.Name() {
					return Input{}, errors.New("invalid hint index")
				}
				in.Hints[index-1] = string(b)
			}
		}
	}
	files, err := normalizeInputFiles(in)
	if err != nil {
		return Input{}, err
	}
	actual, err := snapshotDigest(in, files)
	if err != nil || actual != digest {
		return Input{}, errors.New("source snapshot has changed outside the importer")
	}
	return in, nil
}
