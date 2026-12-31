package tui

import (
	"fmt"

	"github.com/gdamore/tcell/v2"
)

// routeTag keeps mutable execution state inside the existing route nodes.
func routeTag(t topic, s session) (string, tcell.Color) {
	switch s.Role {
	case "triage":
		if t.Environment != nil && t.Environment.Revision > 0 {
			color := gold
			switch t.Environment.State {
			case "ready":
				color = green
			case "failed":
				color = red
			}
			return fmt.Sprintf("env%d", t.Environment.Revision), color
		}
	case "command":
		if t.Checkpoint.Count > 0 && s.ID == t.Checkpoint.CommandSessionID {
			return "CP", mint
		}
	case "solver":
		switch s.ExecutionMode {
		case "exclusive":
			return "独占", gold
		case "parallel":
			return "并行", dim
		}
	}
	return "", dim
}
