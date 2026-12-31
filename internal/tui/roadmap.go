package tui

import (
	"fmt"
	"strings"

	"github.com/gdamore/tcell/v2"
	rw "github.com/mattn/go-runewidth"
)

// Follow recorded parent IDs instead of assuming Command always exists.
type branch struct {
	index        int
	prefix, stem string
}

func branches(t topic) []branch {
	children := make(map[string][]int)
	seen := make(map[string]bool)
	for i, s := range t.Sessions {
		p := t.Parents[s.ID]
		if !seen[p] {
			p = ""
		}
		children[p] = append(children[p], i)
		seen[s.ID] = true
	}
	var out []branch
	var walk func(string, string)
	walk = func(parent, indent string) {
		for n, i := range children[parent] {
			arm, stem := "├── ", "│   "
			if n == len(children[parent])-1 {
				arm, stem = "└── ", "    "
			}
			if parent == "" && len(children[""]) == 1 {
				arm, stem = "", ""
			}
			id := t.Sessions[i].ID
			trail := indent + stem
			if len(children[id]) > 0 {
				trail += "│"
			}
			out = append(out, branch{i, indent + arm, trail})
			walk(id, indent+stem)
		}
	}
	walk("", "")
	return out
}

func counts(t topic) (live, queued, solvers int) {
	for _, s := range t.Sessions {
		if s.State == "running" {
			live++
		}
		if s.Role == "solver" {
			solvers++
		}
		queued += s.Pending
	}
	return
}
func (a *app) roadmap(t topic, x, w int) {
	// Stage rail. Each segment is independent: a flag can arrive before a solver stops.
	stages := []string{"接收", "解题", "Flag", "WP"}
	colors := []tcell.Color{green, dim, dim, dim}
	if t.Auto != nil {
		stages = []string{"环境", "解题", "Flag", "Hint"}
		colors = []tcell.Color{dim, dim, dim, dim}
		if t.Auto.ContainerStatus == "available" || t.Auto.Completed {
			colors[0] = green
		} else if t.Auto.ContainerStatus == "pending" {
			colors[0] = gold
		}
		if len(t.Sessions) > 0 {
			colors[1] = mint
			for _, session := range t.Sessions {
				if session.State == "running" {
					colors[1] = green
					break
				}
			}
		}
		_, colors[2] = flagState(t)
		if t.Auto.HintsUsed > 0 {
			colors[3] = gold
		}
	} else {
		if t.TaskState == "running" {
			colors[1] = mint
		}
		if t.FlagStatus == "ACCEPTED" {
			colors[1] = green
		} else if t.TaskState == "blocked" || t.TaskState == "waiting_verdict" || t.TaskState == "waiting_environment" ||
			t.TaskState == "waiting_user_environment" || t.TaskState == "waiting_user" || t.TaskState == "material_pending" ||
			t.TaskState == "environment_starting" {
			colors[1] = gold
		}
		_, colors[2] = flagState(t)
		_, colors[3] = reportState(t)
		if t.NoReport {
			stages = stages[:3]
		}
	}
	for i, name := range stages {
		left, right := x+w*i/len(stages), x+w*(i+1)/len(stages)
		a.put(left, 5, right-left-1, strings.Repeat("━", right-left-1), colors[i], ground, false)
		a.put(left, 6, right-left-1, name, colors[i], ground, true)
	}
	y := 8
	bottom := a.h - 6
	list := branches(t)
	roomy := bottom-y >= len(list)*3+2
	if roomy {
		a.put(x, y, w, "会话路线", white, ground, true)
		y += 2
	}
	if !a.graph(t, list, x, y, w, bottom-y) {
		a.tree(t, list, x, y, w, bottom, roomy)
	}
	a.fill(x, bottom, w, 4, panel)
	if t.Auto != nil {
		f, fc := flagState(t)
		hints := fmt.Sprintf("%d", t.Auto.HintsUsed)
		if t.Auto.HintLimit > 0 {
			hints += fmt.Sprintf("/%d", t.Auto.HintLimit)
		}
		rule := t.Auto.CompletionRule
		if rule == "" {
			rule = "provider"
		}
		a.put(x+2, bottom+1, w/2-2, "Flag  "+f, fc, panel, true)
		a.put(x+w/2, bottom+1, w/2-2,
			fmt.Sprintf("得分 %d/%d  Hint %s", t.Auto.Score, t.Auto.TotalScore, hints), text, panel, true)
		env := t.Auto.ContainerStatus
		if env == "" {
			env = "stopped"
		}
		a.put(x+2, bottom+2, w-4,
			fmt.Sprintf("完成规则 %s · 环境 %s · %d 个地址", rule, env, len(t.Auto.Addresses)),
			text, panel, false)
		return
	}
	f, fc := flagState(t)
	wp, wc := reportState(t)
	a.put(x+2, bottom+1, w/2-2, "Flag  "+f, fc, panel, true)
	a.put(x+w/2, bottom+1, w/2, "WP  "+wp, wc, panel, true)
	value := t.Flag
	if value == "" {
		value = "等待 Solver 回报"
	}
	a.put(x+2, bottom+2, w-4, value, text, panel, false)
}
func (a *app) tree(t topic, list []branch, x, y, w, bottom int, roomy bool) {
	step := 1
	if roomy {
		step = 3
	} else if bottom-y >= len(list)*2 {
		step = 2
	}
	visible := max(1, (bottom-y)/step)
	a.scroll = min(a.scroll, max(0, len(list)-visible))
	if len(list) == 0 {
		waiting := "等待分配 Triage"
		if t.Auto != nil {
			waiting = "等待 AutoMain 分配 Solver"
		}
		a.put(x, y, w, waiting, dim, ground, false)
	}
	for j := a.scroll; j < min(len(list), a.scroll+visible); j++ {
		n := list[j]
		i := n.index
		s := t.Sessions[i]
		label, c := state(s.State)
		if s.Pending > 0 && s.State != "queued" && s.State != "paused" {
			label += fmt.Sprintf(" +%d", s.Pending)
		}
		symbol := "○"
		switch s.State {
		case "running":
			symbol = "●"
		case "completed":
			symbol = "✓"
		case "blocked", "failed":
			symbol = "!"
		}
		indent := min(w-28, len([]rune(n.prefix)))
		a.put(x+1, y, indent, n.prefix, edge, ground, false)
		left := x + 1 + indent
		a.put(left, y, 2, symbol, c, ground, true)
		name := memberName(t, i)
		if tag, color := routeTag(t, s); tag != "" {
			a.put(left+2, y, w-indent-17, name, white, ground, true)
			a.put(left+2+rw.StringWidth(name)+1, y, max(0, w-indent-18-rw.StringWidth(name)), tag, color, ground, false)
		} else {
			a.put(left+2, y, w-indent-17, name, white, ground, true)
		}
		a.put(x+w-13, y, 13, label, c, ground, true)
		if step > 1 {
			for k := 1; k < step; k++ {
				a.put(x+1, y+k, indent+1, n.stem, edge, ground, false)
			}
			a.put(left+2, y+1, w-indent-4, summary(t, s), dim, ground, false)
		}
		a.hits = append(a.hits, hit{x, y, w, step, func() { a.choose(a.selected, i) }})
		y += step
	}
	if len(list) > visible {
		a.put(x+w-14, 7, 14, fmt.Sprintf("↕ %d–%d/%d", a.scroll+1, a.scroll+visible, len(list)), text, ground, false)
	}
}
