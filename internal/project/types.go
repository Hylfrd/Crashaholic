// Package project owns a project's SQLite ledger, immutable source snapshots
// and per-session files. All paths returned by this package are absolute.
package project

import (
	"database/sql"
	"encoding/json"
	"os"
	"sync"
)

type Info struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Mode   string `json:"mode"`
	MainID string `json:"main_id"`
	Dir    string `json:"dir"`
}

type Project struct {
	Info Info
	Dir  string
	DB   *sql.DB
	lock *os.File
	mu   sync.Mutex // serialize version allocation and publication of files
}

type Input struct {
	Manifest    json.RawMessage   `json:"manifest,omitempty"`
	ID          string            `json:"id,omitempty"`
	Name        string            `json:"name"`
	ExternalID  string            `json:"external_id,omitempty"`
	Source      string            `json:"source,omitempty"`
	Category    string            `json:"category,omitempty"`
	Description string            `json:"description"`
	Attachments map[string][]byte `json:"attachments,omitempty"`
	Images      map[string][]byte `json:"images,omitempty"`
	Hints       []string          `json:"hints,omitempty"`
}

type Challenge struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	ExternalID string `json:"external_id,omitempty"`
	Source     string `json:"source,omitempty"`
	Category   string `json:"category,omitempty"`
	Version    int    `json:"version"`
	Dir        string `json:"dir"`
	SourceDir  string `json:"source_dir"`
}

type Session struct {
	ID            string `json:"id"`
	ChallengeID   string `json:"challenge_id,omitempty"`
	ParentID      string `json:"parent_id,omitempty"`
	Role          string `json:"role"`
	Version       int    `json:"version"`
	WorkDir       string `json:"work_dir"`
	SourceDir     string `json:"source_dir,omitempty"`
	SharedDir     string `json:"shared_dir,omitempty"`
	TranscriptDir string `json:"transcript_dir"`
}

type Event struct {
	ID          int64  `json:"id"`
	CreatedMS   int64  `json:"created_ms"`
	Kind        string `json:"kind"`
	ChallengeID string `json:"challenge_id,omitempty"`
	SessionID   string `json:"session_id,omitempty"`
	Detail      string `json:"detail"`
}

type Flag struct {
	ID          string `json:"id"`
	SessionID   string `json:"session_id"`
	ChallengeID string `json:"challenge_id"`
	Value       string `json:"value"`
	Status      string `json:"status"`
	Receipt     string `json:"receipt"`
}
