package tui

import (
	"fmt"
	"slices"
	"strings"
	"unicode"

	"github.com/Hylfrd/Crashaholic/internal/project"
	"github.com/gdamore/tcell/v2"
	rw "github.com/mattn/go-runewidth"
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	ext "github.com/yuin/goldmark/extension/ast"
	gmtext "github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
)

// Cache only the active viewport's history. Editing a draft or moving the
// scroll position does not require parsing or wrapping the transcript again.
type markdownCache struct {
	width      int
	expanded   bool
	lines      []line
	rows       []mdRow
	nodes      []foldNode
	openGroups int
}

type mdSpan struct {
	value  string
	style  tcell.Style
	action historyAction
}

type mdRow []mdSpan

var (
	mdParser = goldmark.New(goldmark.WithExtensions(extension.Table, extension.TaskList, extension.Strikethrough)).Parser()
	mdBody   = tcell.StyleDefault.Background(ground).Foreground(white)
	mdMuted  = mdBody.Foreground(dim)
	mdCode   = mdBody.Foreground(gold).Background(panel)
)

func (c *markdownCache) render(lines []line, w int, expanded bool, fold map[int64]bool) []mdRow {
	if c.width == w && c.expanded == expanded && slices.Equal(c.lines, lines) {
		return c.rows
	}
	c.width = w
	c.expanded = expanded
	c.lines = slices.Clone(lines)
	c.rows = nil
	c.nodes = nil
	c.openGroups = 0
	for i := 0; i < len(lines); i++ {
		l := lines[i]
		if l.tool.turn != 0 {
			end := i + 1
			for end < len(lines) && lines[end].tool.turn == l.tool.turn {
				end++
			}
			c.toolRows(lines[i:end], w, expanded, fold)
			i = end - 1
			continue
		}
		if l.messageAck {
			if !l.messageOpen {
				continue
			}
		} else if l.messageKey != 0 {
			c.nodes = append(c.nodes, foldNode{key: l.messageKey, row: len(c.rows), message: true})
			if !l.messageOpen {
				c.rows = append(c.rows, mdRow{{rw.Truncate("  › "+l.Text, w, "…"), mdMuted, historyAction{}}})
				continue
			}
			c.rows = append(c.rows, mdRow{{"  ⌄ ", mdMuted, historyAction{}}, {l.Label, mdBody.Foreground(gold).Bold(true), historyAction{}}})
			m := mdRenderer{source: []byte(l.Text), width: w, sessionID: l.sessionID}
			if strings.Contains(l.Text, "](artifact:") {
				// Only structured artifact links in member notices need
				// Markdown parsing; ordinary notice text stays literal.
				doc := mdParser.Parse(gmtext.NewReader(m.source))
				m.blocks(doc, "    ")
			} else {
				m.write("    ", mdRow{{l.Text, mdBody, historyAction{}}})
			}
			c.rows = append(c.rows, m.rows...)
			c.rows = append(c.rows, nil)
			continue
		}
		if l.Label == "重试" {
			m := mdRenderer{width: w}
			m.write("  ", mdRow{{l.Text, mdBody.Foreground(gold), historyAction{}}})
			c.rows = append(c.rows, m.rows...)
			continue
		}
		if l.Label == "项目进度" {
			m := mdRenderer{width: w}
			m.write("  ", mdRow{{"进度  ", mdBody.Foreground(mint), historyAction{}}, {l.Text, mdBody, historyAction{}}})
			c.rows = append(c.rows, m.rows...)
			continue
		}
		if l.Label == "简讯" {
			c.rows = append(c.rows, mdRow{{rw.Truncate("  ↳ "+l.Text, w, "…"), mdMuted, historyAction{}}})
			continue
		}
		if l.action.Kind == project.ActionDownloadArtifact && strings.TrimSpace(l.Text) == "" {
			c.rows = append(c.rows, mdRow{
				{"  ", mdMuted, historyAction{}},
				{l.Label, mdBody.Foreground(blue).Underline(true), l.action},
			})
			c.rows = append(c.rows, nil)
			continue
		}
		color := mint
		switch l.Label {
		case "你", "你 · 已排队", "你 · 处理中", "你 · 已送达", "输入":
			color = blue
		case "系统", "会话消息", "会话回报", "平台检查异常":
			color = gold
		case "Flag", "Writeup", "Writeup · 已发布", "平台检查恢复":
			color = green
		}
		header := mdRow{{l.Label, mdBody.Foreground(color).Bold(true), historyAction{}}}
		if l.action.Kind != "" {
			badge := "  ⧉ 复制"
			if l.action.Kind == project.ActionDownloadArtifact {
				badge = "  ⬇ 下载 ZIP"
			}
			header = append(header, mdSpan{badge, mdBody.Foreground(blue).Underline(true), l.action})
		}
		c.rows = append(c.rows, header)
		m := mdRenderer{source: []byte(l.Text), width: w, sessionID: l.sessionID}
		// Local events, file names and flag values are literal data.
		switch {
		case l.action.Kind == project.ActionCopyFlag:
			m.write("  ", copyableFlagSpans(l.Text, l.action))
			annotateAction(m.rows, l.action)
		case l.Label == "Main" || l.Label == "Command" || l.Label == "Triage" || l.Label == "Solver" || l.Label == "Writeup" || l.Label == "Writeup · 已发布":
			doc := mdParser.Parse(gmtext.NewReader(m.source))
			m.blocks(doc, "  ")
		default:
			m.write("  ", mdRow{{l.Text, mdBody, historyAction{}}})
		}
		c.rows = append(c.rows, m.rows...)
		c.rows = append(c.rows, nil)
	}
	return c.rows
}

func annotateAction(rows []mdRow, action historyAction) {
	for i := range rows {
		for j := range rows[i] {
			if strings.TrimSpace(rows[i][j].value) == "" {
				continue
			}
			rows[i][j].action = action
		}
	}
}

// copyableFlagSpans underlines the exact stored flag value while the whole
// structured row remains clickable (the header also carries a copy badge).
func copyableFlagSpans(text string, action historyAction) mdRow {
	value := action.Copy
	at := strings.LastIndex(text, value)
	if value == "" || at < 0 {
		return mdRow{{text, mdBody.Foreground(blue).Underline(true), action}}
	}
	end := at + len(value)
	var spans mdRow
	if at > 0 {
		spans = append(spans, mdSpan{text[:at], mdBody, historyAction{}})
	}
	spans = append(spans, mdSpan{text[at:end], mdBody.Foreground(blue).Underline(true), action})
	if end < len(text) {
		spans = append(spans, mdSpan{text[end:], mdBody, historyAction{}})
	}
	return spans
}

func artifactAction(dest string) historyAction {
	if strings.HasPrefix(dest, "artifact://") {
		dest = strings.TrimPrefix(dest, "artifact://")
	} else if strings.HasPrefix(dest, "artifact:") {
		dest = strings.TrimPrefix(dest, "artifact:")
	} else {
		return historyAction{}
	}
	id := strings.Trim(strings.TrimSpace(dest), "/")
	if id == "" || strings.ContainsAny(id, " \t\r\n") {
		return historyAction{}
	}
	return historyAction{Kind: project.ActionDownloadArtifact, TargetID: id}
}

func relativeAssetAction(dest, sessionID string) historyAction {
	if sessionID == "" || dest == "" || strings.Contains(dest, "\\") || strings.HasPrefix(dest, "/") || strings.Contains(dest, "://") || strings.ContainsAny(dest, " \t\r\n") {
		return historyAction{}
	}
	if !strings.HasPrefix(dest, "writeup-assets/") && !strings.HasPrefix(dest, "screenshots/") {
		return historyAction{}
	}
	return historyAction{Kind: project.ActionDownloadArtifactPath, TargetID: sessionID, Copy: dest}
}

func (row mdRow) draw(screen tcell.Screen, x, y int) {
	for _, part := range row {
		for _, r := range part.value {
			n := rw.RuneWidth(r)
			if n <= 0 || unicode.IsControl(r) {
				continue
			}
			screen.SetContent(x, y, r, nil, part.style)
			x += n
		}
	}
}

type mdRenderer struct {
	source    []byte
	width     int
	sessionID string
	rows      []mdRow
}

func (m *mdRenderer) write(prefix string, spans mdRow) {
	if rw.StringWidth(prefix) > m.width-4 {
		prefix = "  "
	}
	rows := wrapSpans(spans, m.width-rw.StringWidth(prefix))
	continued := prefix
	if p := strings.LastIndex(prefix, "│ "); p >= 0 {
		continued = prefix[:p+len("│ ")] + strings.Repeat(" ", rw.StringWidth(prefix[p+len("│ "):]))
	} else {
		continued = strings.Repeat(" ", rw.StringWidth(prefix))
	}
	for _, r := range rows {
		m.rows = append(m.rows, append(mdRow{{prefix, mdMuted, historyAction{}}}, r...))
		prefix = continued
	}
}

func wrapSpans(parts mdRow, width int) []mdRow {
	var rows []mdRow
	var row mdRow
	col := 0
	for _, span := range parts {
		s := strings.Map(func(r rune) rune {
			if r == '\n' {
				return r
			}
			if unicode.IsControl(r) {
				return ' '
			}
			return r
		}, span.value)
		start := 0
		for i, r := range s {
			n := rw.RuneWidth(r)
			if r == '\n' || col+n > width {
				if i > start {
					row = append(row, mdSpan{s[start:i], span.style, span.action})
				}
				rows = append(rows, row)
				row = nil
				col = 0
				start = i
				if r == '\n' {
					start++
					continue
				}
			}
			col += n
		}
		if start < len(s) {
			row = append(row, mdSpan{s[start:], span.style, span.action})
		}
	}
	return append(rows, row)
}

func (m *mdRenderer) inline(node ast.Node, style tcell.Style) mdRow {
	var out mdRow
	for n := node.FirstChild(); n != nil; n = n.NextSibling() {
		switch v := n.(type) {
		case *ast.Text:
			val := v.Value(m.source)
			if !v.IsRaw() {
				val = util.ResolveEntityNames(util.ResolveNumericReferences(util.UnescapePunctuations(val)))
			}
			out = append(out, mdSpan{string(val), style, historyAction{}})
			if v.SoftLineBreak() || v.HardLineBreak() {
				out = append(out, mdSpan{"\n", style, historyAction{}})
			}
		case *ast.String:
			out = append(out, mdSpan{string(v.Value), style, historyAction{}})
		case *ast.Emphasis:
			emph := style.Italic(true)
			if v.Level == 2 {
				emph = style.Bold(true).Foreground(white)
			}
			out = append(out, m.inline(v, emph)...)
		case *ext.Strikethrough:
			out = append(out, m.inline(v, style.StrikeThrough(true))...)
		case *ast.CodeSpan:
			out = append(out, mdSpan{strings.ReplaceAll(string(v.Text(m.source)), "\n", " "), mdCode, historyAction{}})
		case *ast.AutoLink:
			out = append(out, mdSpan{string(v.Label(m.source)), style.Foreground(blue).Underline(true), historyAction{}})
		case *ast.Link, *ast.Image:
			var dest string
			switch link := n.(type) {
			case *ast.Link:
				dest = string(link.Destination)
			case *ast.Image:
				dest = string(link.Destination)
				out = append(out, mdSpan{"图片 ", mdMuted, historyAction{}})
			}
			linkStyle := style.Foreground(blue).Underline(true)
			action := artifactAction(dest)
			if action.Kind == "" {
				action = relativeAssetAction(dest, m.sessionID)
			}
			if action.Kind != "" {
				for _, span := range m.inline(n, linkStyle) {
					span.action = action
					out = append(out, span)
				}
			} else {
				out = append(out, m.inline(n, linkStyle)...)
				if dest != "" && dest != string(n.Text(m.source)) && !strings.HasPrefix(strings.ToLower(dest), "data:") {
					out = append(out, mdSpan{" (" + dest + ")", mdMuted, historyAction{}})
				}
			}
		case *ext.TaskCheckBox:
			mark := "[ ] "
			if v.IsChecked {
				mark = "[x] "
			}
			out = append(out, mdSpan{mark, style.Foreground(mint), historyAction{}})
		default:
			out = append(out, mdSpan{string(n.Text(m.source)), style, historyAction{}})
		}
	}
	return out
}

func (m *mdRenderer) blocks(parent ast.Node, prefix string) {
	for n := parent.FirstChild(); n != nil; n = n.NextSibling() {
		if n.PreviousSibling() != nil && n.HasBlankPreviousLines() {
			m.rows = append(m.rows, nil)
		}
		switch v := n.(type) {
		case *ast.Heading:
			m.write(prefix, m.inline(n, mdBody.Foreground(mint).Bold(true)))
		case *ast.ThematicBreak:
			m.write(prefix, mdRow{{strings.Repeat("─", max(1, m.width-rw.StringWidth(prefix))), mdMuted, historyAction{}}})
		case *ast.Blockquote:
			m.blocks(n, prefix+"│ ")
		case *ast.List:
			index := v.Start
			for item := n.FirstChild(); item != nil; item = item.NextSibling() {
				marker := "• "
				if v.IsOrdered() {
					marker = fmt.Sprintf("%d. ", index)
					index++
				}
				m.blocks(item, prefix+marker)
			}
		case *ast.CodeBlock, *ast.FencedCodeBlock, *ast.HTMLBlock:
			if f, ok := n.(*ast.FencedCodeBlock); ok && len(f.Language(m.source)) > 0 {
				m.write(prefix, mdRow{{string(f.Language(m.source)), mdMuted, historyAction{}}})
			}
			source := strings.TrimSuffix(string(n.Text(m.source)), "\n")
			m.write(prefix+"│ ", mdRow{{strings.ReplaceAll(source, "\t", "    "), mdCode, historyAction{}}})
		case *ext.Table:
			m.table(n, prefix)
		default:
			m.write(prefix, m.inline(n, mdBody))
		}
		if _, ok := parent.(*ast.ListItem); ok && n.PreviousSibling() == nil {
			prefix = strings.Repeat(" ", rw.StringWidth(prefix))
		}
	}
}

func (row mdRow) width() int {
	w := 0
	for _, p := range row {
		for _, r := range p.value {
			w += rw.RuneWidth(r)
		}
	}
	return w
}

// Allocate short columns first and wrap long cells independently. Extremely
// wide tables use a stacked form so no columns are silently discarded.
func (m *mdRenderer) table(table ast.Node, prefix string) {
	header := table.FirstChild()
	if header == nil || header.ChildCount() == 0 {
		return
	}
	n := header.ChildCount()
	avail := m.width - rw.StringWidth(prefix) - 3*(n-1)
	var rows [][]mdRow
	widths := make([]int, n)
	for row := header; row != nil; row = row.NextSibling() {
		style := mdBody
		if row == header {
			style = style.Foreground(mint).Bold(true)
		}
		cells := make([]mdRow, n)
		i := 0
		for cell := row.FirstChild(); cell != nil && i < n; cell = cell.NextSibling() {
			cells[i] = m.inline(cell, style)
			widths[i] = max(widths[i], cells[i].width(), 2)
			i++
		}
		rows = append(rows, cells)
	}
	if avail < 4*n {
		for i, row := range rows {
			if i == 0 && len(rows) > 1 {
				continue
			}
			for j, cell := range row {
				parts := slices.Clone(rows[0][j])
				if i > 0 {
					parts = append(parts, mdSpan{"  ", mdMuted, historyAction{}})
					parts = append(parts, cell...)
				}
				m.write(prefix, parts)
			}
			m.rows = append(m.rows, nil)
		}
		return
	}
	for cap := avail / n; ; cap++ {
		need := 0
		for _, w := range widths {
			need += min(w, cap)
		}
		if need >= avail || cap == avail || cap >= slices.Max(widths) {
			for j, w := range widths {
				widths[j] = min(w, cap)
				if need > avail && w >= cap {
					widths[j]--
					need--
				}
			}
			break
		}
	}
	for i, row := range rows {
		columns := make([][]mdRow, n)
		lines := 0
		for j, cell := range row {
			columns[j] = wrapSpans(cell, widths[j])
			lines = max(lines, len(columns[j]))
		}
		for k := range lines {
			out := mdRow{{prefix, mdMuted, historyAction{}}}
			for j, col := range columns {
				if j != 0 {
					out = append(out, mdSpan{" │ ", mdMuted, historyAction{}})
				}
				var cell mdRow
				if k < len(col) {
					cell = col[k]
				}
				out = append(out, cell...)
				out = append(out, mdSpan{strings.Repeat(" ", max(0, widths[j]-cell.width())), mdMuted, historyAction{}})
			}
			m.rows = append(m.rows, out)
		}
		if i == 0 {
			bars := make([]string, n)
			for j, w := range widths {
				bars[j] = strings.Repeat("─", w)
			}
			m.write(prefix, mdRow{{strings.Join(bars, "─┼─"), mdMuted, historyAction{}}})
		}
	}
}
