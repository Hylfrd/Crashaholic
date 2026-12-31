package tui

import "strings"

// Place every parent midway between its outer children. Siblings share
// a vertical rail. Fall back to the scrolling tree if a branch won't fit.
func (a *app) graph(t topic, list []branch, x, y, w, h int) bool {
	if len(list) < 2 || h < 11 {
		return false
	}
	type node struct {
		depth, mid int
		children   []int
	}
	nodes := make([]node, len(list))
	byID := map[string]int{}
	columns := 1
	for i, s := range t.Sessions {
		if p, ok := byID[t.Parents[s.ID]]; ok {
			nodes[p].children = append(nodes[p].children, i)
			nodes[i].depth = nodes[p].depth + 1
			columns = max(columns, nodes[i].depth+1)
		} else if i != 0 {
			return false
		}
		byID[s.ID] = i
	}
	const gap = 5
	width := min(20, (w-gap*(columns-1))/columns)
	if width < 14 {
		return false
	}
	left := x + (w-columns*width-(columns-1)*gap)/2
	lanes := 0
	for _, n := range list {
		if len(nodes[n.index].children) == 0 {
			nodes[n.index].mid = y + 2 + lanes*5
			lanes++
		}
	}
	if lanes*5+len(list)+2 > h {
		return false
	}
	for i := len(nodes) - 1; i >= 0; i-- {
		kids := nodes[i].children
		if len(kids) == 0 {
			continue
		}
		first, last := nodes[kids[0]].mid, nodes[kids[len(kids)-1]].mid
		mid := (first + last) / 2
		nodes[i].mid = mid
		cx := left + nodes[i].depth*(width+gap) + width
		if first == last {
			a.put(cx, mid, gap, "────▶", blue, ground, false)
			continue
		}
		for j := first; j <= last; j++ {
			mark := "│"
			if j == first {
				mark = "╭"
			} else if j == last {
				mark = "╰"
			} else if j == mid {
				mark = "┤"
			}
			a.put(cx+2, j, 1, mark, blue, ground, false)
		}
		a.put(cx, mid, 2, "──", blue, ground, false)
		for _, k := range kids {
			row := nodes[k].mid
			if row > first && row < last {
				joint := "├"
				if row == mid {
					joint = "┼"
				}
				a.put(cx+2, row, 1, joint, blue, ground, false)
			}
			a.put(cx+3, row, 2, "─▶", blue, ground, false)
		}
	}
	for i, n := range nodes {
		cx := left + n.depth*(width+gap)
		cy := n.mid - 2
		label, c := state(t.Sessions[i].State)
		border := strings.Repeat("─", width-2)
		a.fill(cx, cy, width, 5, panel)
		a.put(cx, cy, width, "╭"+border+"╮", c, panel, false)
		for dy := 1; dy <= 3; dy++ {
			a.put(cx, cy+dy, 1, "│", c, panel, false)
			a.put(cx+width-1, cy+dy, 1, "│", c, panel, false)
		}
		a.put(cx+2, cy+1, width-4, memberName(t, i), white, panel, true)
		if tag, color := routeTag(t, t.Sessions[i]); tag != "" {
			a.put(cx+2, cy+2, width-4, tag, color, panel, false)
		}
		a.put(cx+2, cy+3, width-4, "● "+label, c, panel, false)
		a.put(cx, cy+4, width, "╰"+border+"╯", c, panel, false)
		a.hits = append(a.hits, hit{cx, cy, width, 5, func() { a.choose(a.selected, i) }})
	}
	y += lanes*5 + 1
	for _, n := range list {
		i := n.index
		s := t.Sessions[i]
		a.put(x+1, y, 12, memberName(t, i), mint, ground, true)
		a.put(x+14, y, w-15, summary(t, s), text, ground, false)
		y++
	}
	return true
}

func summary(t topic, s session) string {
	if result := strings.TrimSpace(t.Results[s.ID]); result != "" {
		return result
	}
	switch s.Role {
	case "triage":
		return "整理题目材料与任务分工"
	case "command":
		return "协调各会话的分工与进度"
	case "solver":
		return "处理分配的任务"
	case "writeup":
		return "整理报告与依据"
	}
	return ""
}
