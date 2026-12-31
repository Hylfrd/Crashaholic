package runtime

import "github.com/Hylfrd/Crashaholic/internal/project"

// settleSolverAssignment updates only the scheduler metadata. Solver content
// and lifecycle remain ordinary session/turn state.
func (r *Runtime) settleSolverAssignment(s project.Session, status string) error {
	if s.Role != "solver" {
		return nil
	}
	var queued int
	if err := r.P.DB.QueryRow(`SELECT count(*) FROM turns WHERE session_id=? AND status='queued'`, s.ID).Scan(&queued); err != nil {
		return err
	}
	if queued > 0 {
		return r.P.SetSolverAssignmentState(s.ID, "queued")
	}
	state := "completed"
	switch status {
	case "failed", "interrupted", "policy_refused":
		state = "failed"
	case "cancelled", "paused", "superseded":
		state = "cancelled"
	}
	return r.P.SetSolverAssignmentState(s.ID, state)
}
