package tui

import (
	"fmt"
	"time"

	"github.com/Autumn-27/artex/internal/service"
	rw "github.com/mattn/go-runewidth"
)

type turnProgress struct {
	id, startedMS   int64
	activityVersion int64
	actions         int
	queued          int
	folded          bool
	text, tool      string
}

func (p *turnProgress) update(row service.HistoryEntry) bool {
	if p.folded || p.id == 0 || row.Position != 3 || row.ID != p.id || row.StartedMS != p.startedMS {
		return false
	}
	if p.text == row.Text && p.tool == row.Detail && p.activityVersion == row.ActivityVersion {
		return false
	}
	p.text, p.tool = row.Text, row.Detail
	p.activityVersion = row.ActivityVersion
	return true
}

var spinner = []rune("⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏")

func activityIcon() string {
	return string(spinner[time.Now().UnixMilli()/125%int64(len(spinner))])
}

// The animation refreshes only the selected turn. Fetching the full project
// and its history remains on the normal one-second clock.
func (a *app) animate() bool {
	if a.sending != nil {
		return true
	}
	if a.backend == nil || a.form != "" || a.disconnected || a.panelOptions != nil || a.modelMenu != nil || a.pendingDelete != nil {
		return false
	}
	_, s := a.current()
	running := a.progress.id != 0
	if s.ID == "" || (!running && s.State != "queued") {
		return false
	}
	if a.preview == nil && !a.progress.folded {
		b := a.backend
		ch := make(chan service.HistoryEntry, 1)
		a.preview = ch
		go func() {
			var entry service.HistoryEntry
			if err := b.call(service.Request{Action: "preview", Command: service.Command{Session: s.ID}}, &entry); err != nil {
				entry.Position = -1
			}
			ch <- entry
		}()
	}
	return running
}

func (a *app) activity(x, y, w int, s session) {
	p := a.progress
	if p.id == 0 {
		label, color := state(s.State)
		a.put(x, y, w, fmt.Sprintf("● 已排队 %d 条 · %s", max(s.Pending, p.queued), label), color, ground, false)
		return
	}
	label := "处理中"
	switch {
	case p.folded:
		label = "处理内部消息"
	case p.tool != "":
		label = "调用 " + toolLabel(p.tool)
	case p.text != "":
		label = "正在回复"
	}
	right := ""
	if p.startedMS > 0 {
		elapsed := max(0, time.Now().UnixMilli()-p.startedMS)
		right = fmt.Sprintf("  %d.%ds", elapsed/1000, elapsed%1000/100)
	}
	if s.Pending > 0 {
		right = fmt.Sprintf("  %d 条排队", s.Pending) + right
	}
	n := rw.StringWidth(right)
	a.put(x, y, 2, activityIcon(), mint, ground, true)
	a.put(x+2, y, w-n-2, label, mint, ground, false)
	a.put(x+w-n, y, n, right, dim, ground, false)
}
