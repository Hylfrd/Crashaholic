package tui

import (
	"fmt"
	"strings"
	"time"

	"github.com/Autumn-27/artex/internal/service"
	rw "github.com/mattn/go-runewidth"
)

type toolActivity struct {
	turn           int64
	state, elapsed string
}

func (a *app) toggleTools() {
	a.expandTools = !a.expandTools
	a.scroll = 0
}

func toolDuration(row service.HistoryEntry) string {
	end := row.EndedMS
	if row.Detail == "running" && end == 0 {
		end = time.Now().UnixMilli()
	}
	if row.StartedMS <= 0 || end < row.StartedMS {
		return "—"
	}
	ms := end - row.StartedMS
	if ms < 1000 {
		return fmt.Sprintf("%dms", ms)
	}
	return fmt.Sprintf("%.1fs", float64(ms)/1000)
}

// A receipt or a user message separates consecutive calls, so folding
// never moves it above or below an operation.
func toolRows(group []line, width int, expanded bool) []mdRow {
	if !expanded {
		failures, active := 0, 0
		for _, l := range group {
			switch l.tool.state {
			case "running":
				active++
			case "failed", "interrupted":
				failures++
			}
		}
		title := fmt.Sprintf("  › %d 项工具调用", len(group))
		if active > 0 {
			title += fmt.Sprintf(" · %d 进行中", active)
		}
		if failures > 0 {
			title += fmt.Sprintf(" · %d 异常", failures)
		}
		color := mdMuted
		if failures > 0 {
			color = mdBody.Foreground(gold)
		}
		return []mdRow{{{rw.Truncate(title, width, "…"), color}}}
	}
	var rows []mdRow
	for _, l := range group {
		status, color := state(l.tool.state)
		icon := "·"
		switch l.tool.state {
		case "completed":
			icon = "✓"
		case "failed":
			icon = "×"
		case "interrupted":
			icon = "!"
		case "running":
			icon = "›"
		}
		suffix := "  " + status + "  " + l.tool.elapsed
		name := rw.Truncate(strings.Join(strings.Fields(l.Label), " "), width-4-rw.StringWidth(suffix), "…")
		rows = append(rows, mdRow{{"  " + icon + " ", mdBody.Foreground(color)}, {name, mdBody}, {suffix, mdBody.Foreground(color)}})
		if summary := strings.Join(strings.Fields(l.Text), " "); summary != "" {
			m := mdRenderer{width: width}
			m.write("  │ ", mdRow{{summary, mdMuted}})
			rows = append(rows, m.rows...)
		}
	}
	return rows
}
