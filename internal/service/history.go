package service

import (
	"strings"

	"github.com/Hylfrd/Crashaholic/internal/project"
	rt "github.com/Hylfrd/Crashaholic/internal/runtime"
)

type HistoryEntry = project.HistoryEntry

// A preview belongs to a live turn, never to its durable transcript.
func preview(r *rt.Runtime, id string) HistoryEntry {
	if id == "" || id == "main" {
		id = r.P.Info.MainID
	}
	turn, started, text, tool, version := r.ActivityPreview(id)
	if turn == 0 {
		return HistoryEntry{}
	}
	return HistoryEntry{ID: turn, Position: 3, Label: "输出中", Text: text, Detail: tool, StartedMS: started, ActivityVersion: version}
}

func history(r *rt.Runtime, id string) ([]HistoryEntry, error) {
	if id == "" || id == "main" {
		id = r.P.Info.MainID
	}
	role, _, _ := strings.Cut(id, "-")
	if role != "" {
		role = strings.ToUpper(role[:1]) + role[1:]
	}
	// Include the live request even if a burst of newer queued messages has
	// pushed it out of the recent window. The DB confirms its status below.
	live := preview(r, id)
	out, err := r.P.RecentHistory(id, role, live.ID)
	if err != nil {
		return nil, err
	}
	if role == "Writeup" {
		out, err = withPublishedWriteup(r.P, id, out)
		if err != nil {
			return nil, err
		}
	}
	for i := range out {
		out[i].SessionID = id
	}
	for i, row := range out {
		if row.Position == 0 && row.Detail == "running" && row.ID == live.ID {
			out[i].StartedMS = live.StartedMS
			out = append(out, live)
			break
		}
	}
	return out, nil
}
