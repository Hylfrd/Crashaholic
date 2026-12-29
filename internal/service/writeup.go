package service

import (
	"database/sql"
	"errors"

	"github.com/Hylfrd/Crashaholic/internal/project"
)

// A published Writeup session shows one structured download action instead
// of echoing the full Markdown report in the terminal. Failed revisions and
// ordinary conversation messages remain visible.
func withPublishedWriteup(p *project.Project, session string, rows []HistoryEntry) ([]HistoryEntry, error) {
	packageID, err := p.EnsureWriteupArchive(session)
	if errors.Is(err, sql.ErrNoRows) {
		return rows, nil
	}
	if err != nil {
		return nil, err
	}
	if packageID == "" {
		return rows, nil
	}
	out := make([]HistoryEntry, 0, len(rows)+1)
	insertAt := len(rows)
	var turnID int64
	for _, row := range rows {
		if row.Position == 1 && row.Label == "Writeup" {
			// The completed Writeup response is the report body itself. The
			// report stays in the ZIP and read_writeup; do not print it inline.
			turnID = row.ID
			insertAt = len(out)
			continue
		}
		out = append(out, row)
	}
	if insertAt > len(out) {
		insertAt = len(out)
	}
	button := HistoryEntry{
		ID: turnID, Position: 6, Label: "⬇ 下载 Writeup（ZIP）", Text: "",
		ActionKind: project.ActionDownloadArtifact, ActionTargetID: packageID,
	}
	// Preserve the latest visible attempt after the download action when
	// there was a later failed revision.
	if insertAt < len(out) {
		// If rows were appended after the last Writeup completion, keep the
		// button before those later status rows.
		out = append(out, HistoryEntry{})
		copy(out[insertAt+1:], out[insertAt:])
		out[insertAt] = button
		return out, nil
	}
	return append(out, button), nil
}
