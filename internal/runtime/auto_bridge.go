package runtime

import (
	"errors"
)

// AutoAdmissionGate is the narrow policy boundary used by the automatic
// project coordinator. Runtime invokes it only for host-generated auto:
// registration turns; manual projects never install a gate.
type AutoAdmissionGate interface {
	AllowAutoAdmission(server, externalID, turnKey string) error
	WaitForEnvironment(server, externalID, turnKey string) error
}

type AutoWorkSnapshot struct {
	Mode               string   `json:"mode"`
	Paused             bool     `json:"paused"`
	InWindow           bool     `json:"in_window"`
	Server             string   `json:"server"`
	MainBusy           bool     `json:"main_busy"`
	AutoTurnsQueued    int      `json:"auto_turns_queued"`
	AutoTurnsRunning   int      `json:"auto_turns_running"`
	ActiveCount        int      `json:"active_count"`
	ActiveChallengeIDs []string `json:"active_challenge_ids"`
}

func (r *Runtime) SetAutoAdmissionGate(gate AutoAdmissionGate) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.autoGate = gate
	r.mu.Unlock()
}

func (r *Runtime) admissionGate() AutoAdmissionGate {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.autoGate
}

// AutoWorkSnapshot exposes the small, read-only view needed by the automatic
// coordinator. A blocked task has no work that can currently run, so it does
// not consume one of the configured active-work slots. Waiting tasks,
// including waiting_environment, still count because they resume later without
// a new admission and must not manufacture a fake capacity release.
func (r *Runtime) AutoWorkSnapshot() (AutoWorkSnapshot, error) {
	opts, err := r.Options()
	if err != nil {
		return AutoWorkSnapshot{}, err
	}
	r.mu.Lock()
	mainBusy := false
	if _, ok := r.active[r.P.Info.MainID]; ok {
		mainBusy = true
	}
	r.mu.Unlock()
	snapshot := AutoWorkSnapshot{
		Mode:     r.P.Info.Mode,
		Paused:   opts.Paused,
		InWindow: opts.InWindow(r.P.Info.Mode),
		Server:   opts.Server,
		MainBusy: mainBusy,
	}
	if err := r.P.DB.QueryRow(`SELECT
 coalesce(sum(status='queued'),0),coalesce(sum(status='running'),0)
 FROM turns WHERE coalesce(request_key,'') GLOB 'auto:*'`).Scan(&snapshot.AutoTurnsQueued, &snapshot.AutoTurnsRunning); err != nil {
		return AutoWorkSnapshot{}, err
	}
	challenges, err := r.P.Challenges()
	if err != nil {
		return AutoWorkSnapshot{}, err
	}
	for _, challenge := range challenges {
		state, err := r.control(challenge.ID)
		if err != nil {
			return AutoWorkSnapshot{}, err
		}
		team, err := r.team(challenge.ID)
		if err != nil {
			return AutoWorkSnapshot{}, err
		}
		switch state.taskState(challenge.Version, team) {
		case "complete", "cancelled", "blocked":
			continue
		default:
			snapshot.ActiveChallengeIDs = append(snapshot.ActiveChallengeIDs, challenge.ID)
		}
	}
	snapshot.ActiveCount = len(snapshot.ActiveChallengeIDs)
	return snapshot, nil
}

func validateAutoTurnKey(key string) error {
	if len(key) <= len("auto:") || key[:len("auto:")] != "auto:" {
		return errors.New("automatic turn key must start with auto:")
	}
	return nil
}
