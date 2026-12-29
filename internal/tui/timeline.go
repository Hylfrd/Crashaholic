package tui

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/Hylfrd/Crashaholic/internal/service"
	rw "github.com/mattn/go-runewidth"
)

type toolActivity struct {
	turn, id            int64
	state, elapsed      string
	instruction, result string
}

// The first activity in a group anchors its header. Negative keys identify
// groups and positive keys identify calls, including repeated tool names.
type foldNode struct {
	key     int64
	row     int
	message bool
}

func (a *app) resetToolFolds() {
	a.toolFold = nil
	a.revealFold = foldNode{}
	a.historyRows.width = 0
}

func (a *app) toggleMessages() {
	a.expandMessages = !a.expandMessages
	a.messageFold = nil
	a.revealFold = foldNode{}
	a.scroll = 0
	a.read()
}

func (a *app) messageOpened(key int64) bool {
	if open, ok := a.messageFold[key]; ok {
		return open
	}
	return a.expandMessages
}

func (a *app) toggleMessage(key int64) {
	if a.messageFold == nil {
		a.messageFold = make(map[int64]bool)
	}
	open := !a.messageOpened(key)
	a.messageFold[key] = open
	for i := range a.lines {
		l := &a.lines[i]
		if l.messageKey != key {
			continue
		}
		l.messageOpen = open
		if l.messageAck {
			continue
		}
		if open {
			l.Label, l.Text = l.messageLabel, l.messageText
		} else {
			l.Label, l.Text = "简讯", l.messageFold
		}
	}
	if _, s := a.current(); a.progress.id == key && s.Role == "main" {
		a.progress.folded = !open
	}
}

func (a *app) toggleFold(n foldNode) {
	a.revealFold = n
	if n.message {
		a.toggleMessage(n.key)
		return
	}
	if a.toolFold == nil {
		a.toolFold = make(map[int64]bool)
	}
	a.toolFold[n.key] = !a.toolFold[n.key]
	a.historyRows.width = 0
}

func (a *app) toggleTools() {
	a.expandTools = a.historyRows.openGroups == 0
	a.resetToolFolds()
	a.scroll = 0
}

// Put the actual method before the namespace so narrow terminals show
// what is running, even for long generated MCP names.
func toolLabel(name string) string {
	if tail, ok := strings.CutPrefix(name, "mcp__"); ok {
		if server, method, ok := strings.Cut(tail, "__"); ok && method != "" {
			return method + " · " + strings.TrimPrefix(server, "project_")
		}
	}
	return name
}

func toolDuration(row service.HistoryEntry) string {
	end := row.EndedMS
	if row.Detail == "running" && end == 0 {
		end = time.Now().UnixMilli()
	}
	if row.StartedMS <= 0 || end < row.StartedMS || (row.Detail == "interrupted" && end == row.StartedMS) {
		return "—"
	}
	ms := end - row.StartedMS
	if ms < 1000 {
		return fmt.Sprintf("%dms", ms)
	}
	return fmt.Sprintf("%.1fs", float64(ms)/1000)
}

func (m *mdRenderer) toolField(label, value string) {
	value = strings.TrimSpace(value)
	if value == "" {
		return
	}
	prefix := "  │   " + label + "  "
	if len(value) <= 8192 && (value[0] == '{' || value[0] == '[') &&
		!strings.Contains(value, "\n") && rw.StringWidth(value)+rw.StringWidth(prefix) > m.width {
		var buf bytes.Buffer
		if json.Indent(&buf, []byte(value), "", "  ") == nil {
			value = buf.String()
		}
	}
	m.write(prefix, mdRow{{strings.ReplaceAll(value, "\t", "    "), mdBody.Foreground(text), historyAction{}}})
}

// A receipt or a user message separates consecutive calls, so folding
// never moves it above or below an operation.
func (c *markdownCache) toolRows(group []line, width int, expanded bool, fold map[int64]bool) {
	key := -group[0].tool.id
	c.nodes = append(c.nodes, foldNode{key: key, row: len(c.rows)})
	open := expanded != fold[key]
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
	color := mdMuted
	if open {
		title = fmt.Sprintf("  ⌄ %d 项工具调用", len(group))
	} else {
		if active > 0 {
			title += fmt.Sprintf(" · %d 进行中", active)
		}
		if failures > 0 {
			title += fmt.Sprintf(" · %d 异常", failures)
			color = mdBody.Foreground(gold)
		}
	}
	c.rows = append(c.rows, mdRow{{rw.Truncate(title, width, "…"), color, historyAction{}}})
	if !open {
		return
	}
	c.openGroups++
	for _, l := range group {
		id := l.tool.id
		c.nodes = append(c.nodes, foldNode{key: id, row: len(c.rows)})
		status, color := state(l.tool.state)
		if l.tool.state == "completed" {
			status, color = "已完成", green
		}
		icon := "›"
		if fold[id] {
			icon = "⌄"
		}
		suffix := "  " + status + "  " + l.tool.elapsed
		label := strings.Join(strings.Fields(l.Label), " ")
		name := rw.Truncate(toolLabel(label), width-6-rw.StringWidth(suffix), "…")
		c.rows = append(c.rows, mdRow{{"  │ " + icon + " ", mdMuted, historyAction{}}, {name, mdBody, historyAction{}}, {suffix, mdBody.Foreground(color), historyAction{}}})
		if !fold[id] {
			continue
		}
		m := mdRenderer{width: width}
		m.toolField("参数", l.tool.instruction)
		m.toolField("返回", l.tool.result)
		c.rows = append(c.rows, m.rows...)
	}
}
