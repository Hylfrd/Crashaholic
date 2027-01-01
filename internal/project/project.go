package project

import (
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/google/uuid"
	_ "modernc.org/sqlite"
)

var ErrBusy = errors.New("project is already open")

const schema = `
CREATE TABLE project (singleton INTEGER PRIMARY KEY CHECK(singleton=1), id TEXT NOT NULL, name TEXT NOT NULL, mode TEXT NOT NULL, main_id TEXT NOT NULL);
CREATE TABLE challenges (
 id TEXT PRIMARY KEY, name TEXT NOT NULL, folder TEXT UNIQUE COLLATE NOCASE NOT NULL,
 source TEXT NOT NULL, external_id TEXT NOT NULL, category TEXT NOT NULL,
 version INTEGER NOT NULL, digest TEXT NOT NULL
);
CREATE UNIQUE INDEX source_key ON challenges(source, external_id) WHERE external_id<>'';
CREATE TABLE sessions (
 id TEXT PRIMARY KEY, role TEXT NOT NULL, parent_id TEXT REFERENCES sessions(id),
 challenge_id TEXT REFERENCES challenges(id), version INTEGER NOT NULL
);
CREATE UNIQUE INDEX one_main ON sessions(role) WHERE role='main';
CREATE INDEX session_challenge ON sessions(challenge_id);
CREATE TABLE events (
 id INTEGER PRIMARY KEY, created_ms INTEGER NOT NULL, kind TEXT NOT NULL,
 challenge_id TEXT NOT NULL, session_id TEXT NOT NULL, detail TEXT NOT NULL
);
CREATE TABLE flags (
 id TEXT PRIMARY KEY, session_id TEXT NOT NULL REFERENCES sessions(id),
 challenge_id TEXT NOT NULL REFERENCES challenges(id), value TEXT NOT NULL,
 status TEXT NOT NULL DEFAULT 'FOUND', receipt TEXT NOT NULL DEFAULT '', UNIQUE(challenge_id,value)
);
CREATE TABLE flag_sources (
 flag_id TEXT NOT NULL REFERENCES flags(id), session_id TEXT NOT NULL REFERENCES sessions(id),
 version INTEGER NOT NULL, PRIMARY KEY(flag_id,session_id,version)
);
CREATE TABLE artifacts (
 id TEXT PRIMARY KEY, session_id TEXT NOT NULL REFERENCES sessions(id),
 challenge_id TEXT NOT NULL REFERENCES challenges(id), version INTEGER NOT NULL, path TEXT NOT NULL
);
CREATE TABLE upload_batches (
 id TEXT PRIMARY KEY, session_id TEXT NOT NULL REFERENCES sessions(id),
 created_ms INTEGER NOT NULL, consumed_ms INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE upload_files (
 batch_id TEXT NOT NULL REFERENCES upload_batches(id) ON DELETE CASCADE,
 idx INTEGER NOT NULL, name TEXT NOT NULL, size INTEGER NOT NULL,
 sha256 TEXT NOT NULL, image INTEGER NOT NULL DEFAULT 0,
 PRIMARY KEY(batch_id,idx), UNIQUE(batch_id,name)
);
CREATE INDEX upload_batches_session ON upload_batches(session_id,created_ms DESC);
CREATE VIEW current_flags AS
 SELECT f.id,(SELECT fs.session_id FROM flag_sources fs WHERE fs.flag_id=f.id
   AND fs.version=c.version ORDER BY fs.rowid LIMIT 1) AS session_id,
   f.challenge_id,f.value,f.status,f.receipt
 FROM challenges c JOIN flags f ON f.challenge_id=c.id
 WHERE EXISTS(SELECT 1 FROM flag_sources fs WHERE fs.flag_id=f.id AND fs.version=c.version);
CREATE TABLE writeup_sessions (
 session_id TEXT PRIMARY KEY REFERENCES sessions(id),
 flag_id TEXT NOT NULL REFERENCES flags(id), version INTEGER NOT NULL
);
CREATE TABLE receipt_owners (
 observation_ref TEXT PRIMARY KEY, flag_id TEXT NOT NULL REFERENCES flags(id)
);
`

func database(dir, mode string) (*sql.DB, error) {
	path := filepath.ToSlash(filepath.Join(dir, "project.db"))
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	u := url.URL{Scheme: "file", Path: path}
	db, err := sql.Open("sqlite", u.String()+"?mode="+mode+"&_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_txlock=immediate")
	if err == nil {
		db.SetMaxOpenConns(1)
	}
	return db, err
}

func readInfo(db *sql.DB, dir string) (Info, error) {
	info := Info{Dir: dir}
	err := db.QueryRow("SELECT id,name,mode,main_id FROM project WHERE singleton=1").Scan(&info.ID, &info.Name, &info.Mode, &info.MainID)
	return info, err
}

func projectRoot(root string) (string, error) {
	if root == "" {
		return "", errors.New("missing data root")
	}
	dir, err := filepath.Abs(filepath.Join(root, "project"))
	if err != nil {
		return "", err
	}
	if err = os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	return dir, realDir(dir)
}

func List(root string) ([]Info, error) {
	dir, err := projectRoot(root)
	if err != nil {
		return nil, err
	}
	names, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	out := []Info{}
	for _, n := range names {
		if !n.IsDir() {
			continue
		}
		path := filepath.Join(dir, n.Name())
		info, err := os.Lstat(filepath.Join(path, "project.db"))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("not a regular project database in %s", path)
		}
		db, err := database(path, "ro")
		if err != nil {
			return nil, err
		}
		meta, err := readInfo(db, path)
		db.Close()
		if err != nil {
			return nil, fmt.Errorf("reading project %s: %w", path, err)
		}
		out = append(out, meta)
	}
	return out, nil
}

func acquire(dir, mode string) (*Project, error) {
	if err := realDir(dir); err != nil {
		return nil, err
	}
	file, err := os.OpenFile(filepath.Join(dir, ".lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = lockProject(file); err != nil {
		file.Close()
		return nil, fmt.Errorf("%w: %v", ErrBusy, err)
	}
	db, err := database(dir, mode)
	if err != nil {
		file.Close()
		return nil, err
	}
	return &Project{Dir: dir, DB: db, lock: file}, nil
}

func (p *Project) Close() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.lock == nil {
		return nil
	}
	err := errors.Join(p.DB.Close(), p.lock.Close())
	p.lock = nil
	return err
}

// Upgrade projects created by builds that exposed only one current candidate.
// The view now contains every candidate tied to the challenge's current
// revision; per-challenge policy lives in Runtime instead of this projection.
func ensureCurrentFlagsView(db *sql.DB) error {
	if _, err := db.Exec("DROP VIEW IF EXISTS current_flags"); err != nil {
		return err
	}
	_, err := db.Exec(`CREATE VIEW current_flags AS
 SELECT f.id,(SELECT fs.session_id FROM flag_sources fs WHERE fs.flag_id=f.id
   AND fs.version=c.version ORDER BY fs.rowid LIMIT 1) AS session_id,
   f.challenge_id,f.value,f.status,f.receipt
 FROM challenges c JOIN flags f ON f.challenge_id=c.id
 WHERE EXISTS(SELECT 1 FROM flag_sources fs WHERE fs.flag_id=f.id AND fs.version=c.version)`)
	return err
}

func Create(root, name, mode string) (*Project, error) {
	name = strings.TrimSpace(name)
	if name == "" || (mode != "manual" && mode != "auto") {
		return nil, errors.New("project requires a name and mode manual or auto")
	}
	base, err := projectRoot(root)
	if err != nil {
		return nil, err
	}
	list, err := List(root)
	if err != nil {
		return nil, err
	}
	for _, item := range list {
		if strings.EqualFold(item.Name, name) {
			return nil, fmt.Errorf("%w: project %s", os.ErrExist, name)
		}
	}
	id := uuid.NewString()
	dir := filepath.Join(base, folderName(name, id))
	if err = os.Mkdir(dir, 0700); err != nil {
		return nil, err
	}
	ok := false
	defer func() {
		if !ok {
			_ = os.RemoveAll(dir)
		}
	}()
	p, err := acquire(dir, "rwc")
	if err != nil {
		return nil, err
	}
	defer func() {
		if !ok {
			_ = p.Close()
		}
	}()
	p.Info = Info{ID: id, Name: name, MainID: "main-" + uuid.NewString(), Mode: mode, Dir: dir}
	for _, sub := range []string{"session", "conversation"} {
		if err = os.Mkdir(filepath.Join(dir, sub), 0700); err != nil {
			return nil, err
		}
	}
	tx, err := p.DB.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err = tx.Exec(schema); err != nil {
		return nil, err
	}
	if _, err = tx.Exec("INSERT INTO project VALUES(1,?,?,?,?)", id, name, mode, p.Info.MainID); err != nil {
		return nil, err
	}
	if _, err = p.insertSession(tx, Session{ID: p.Info.MainID, Role: "main"}, ""); err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	ok = true
	return p, nil
}

func Open(root, name string) (*Project, error) {
	list, err := List(root)
	if err != nil {
		return nil, err
	}
	for _, i := range list {
		if i.Name != name && i.ID != name {
			continue
		}
		return OpenListed(root, i)
	}
	return nil, fmt.Errorf("%w: project %s", os.ErrNotExist, name)
}

// OpenListed acquires one project from an existing inventory. Recheck its
// identity under lock instead of rescanning every sibling at service boot.
func OpenListed(root string, i Info) (*Project, error) {
	base, err := projectRoot(root)
	if err != nil {
		return nil, err
	}
	if filepath.Dir(i.Dir) != base || filepath.Clean(i.Dir) != i.Dir {
		return nil, errors.New("invalid project path")
	}
	p, err := acquire(i.Dir, "rw")
	if err != nil {
		return nil, err
	}
	actual, err := readInfo(p.DB, i.Dir)
	if err != nil || actual != i {
		p.Close()
		if err != nil {
			return nil, err
		}
		return nil, errors.New("project changed during open")
	}
	p.Info = actual
	s, err := p.Session(i.MainID)
	if err == nil && s.Role != "main" {
		err = errors.New("invalid main session")
	}
	if err == nil {
		err = ensureCurrentFlagsView(p.DB)
	}
	if err == nil {
		err = p.recoverFlags()
	}
	if err != nil {
		p.Close()
		return nil, err
	}
	return p, nil
}
