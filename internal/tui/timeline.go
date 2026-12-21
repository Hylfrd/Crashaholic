package tui

import (
	"fmt"
	"strings"
	"time"

	"github.com/Autumn-27/artex/internal/service"
	rw "github.com/mattn/go-runewidth"
)

type toolActivity struct {
	turn, id                  int64
	state, elapsed, execution string
}

// The first activity in a group anchors its header. Negative keys identify
// groups and positive keys identify calls, including repeated tool names.
type toolNode struct {
	key int64
	row int
}

func (a *app) resetToolFocus() {
	a.toolFold = nil
	a.toolFocus = 0
	a.revealTool = false
	a.historyRows.width = 0
}

func (a *app) toggleMessages() {
	a.expandMessages = !a.expandMessages
	a.toolFocus = 0
	a.scroll = 0
	a.read()
}

func (a *app) toggleTool(key int64) {
	if a.toolFold == nil {
		a.toolFold = make(map[int64]bool)
	}
	a.toolFold[key] = !a.toolFold[key]
	a.historyRows.width = 0
	a.toolFocus = key
	a.revealTool = true
}

func (a *app) pickTool(next bool) {
	nodes := a.historyRows.nodes
	if len(nodes) == 0 {
		return
	}
	i := 0
	if !next {
		i = len(nodes) - 1
	}
	for j, n := range nodes {
		if n.key == a.toolFocus {
			if next {
				i = (j + 1) % len(nodes)
			} else {
				i = (j + len(nodes) - 1) % len(nodes)
			}
			break
		}
	}
	a.toolFocus = nodes[i].key
	a.revealTool = true
}

func (a *app) toggleTools() {
	a.expandTools = a.historyRows.openGroups == 0
	a.resetToolFocus()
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

// A receipt or a user message separates consecutive calls, so folding
// never moves it above or below an operation.
func (c *markdownCache) toolRows(group []line, width int, expanded bool, fold map[int64]bool) {
	key := -group[0].tool.id
	c.nodes = append(c.nodes, toolNode{key, len(c.rows)})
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
	c.rows = append(c.rows, mdRow{{rw.Truncate(title, width, "…"), color}})
	if !open {
		return
	}
	c.openGroups++
	for _, l := range group {
		id := l.tool.id
		c.nodes = append(c.nodes, toolNode{id, len(c.rows)})
		status, color := state(l.tool.state)
		icon := "›"
		if fold[id] {
			icon = "⌄"
		}
		suffix := "  " + status + "  " + l.tool.elapsed
		label := strings.Join(strings.Fields(l.Label), " ")
		name := rw.Truncate(toolLabel(label), width-6-rw.StringWidth(suffix), "…")
		c.rows = append(c.rows, mdRow{{"  │ " + icon + " ", mdMuted}, {name, mdBody}, {suffix, mdBody.Foreground(color)}})
		summary := strings.Join(strings.Fields(l.Text), " ")
		if fold[id] {
			body := strings.TrimSpace(l.tool.execution)
			if body == "" {
				body = summary
			}
			if name != label {
				body = strings.TrimSpace(label + "\n" + body)
			}
			if body == "" {
				continue
			}
			m := mdRenderer{width: width}
			m.write("  │   ", mdRow{{strings.ReplaceAll(body, "\t", "    "), mdCode}})
			c.rows = append(c.rows, m.rows...)
		} else if summary != "" && summary != "调用完成" && summary != "工具返回错误" && summary != "执行中断" {
			c.rows = append(c.rows, mdRow{{"  │   " + rw.Truncate(summary, width-6, "…"), mdMuted}})
		}
	}
}
