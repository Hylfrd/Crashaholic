package auto

// ClearPendingSchedule drops an unconfirmed schedule change. The confirmation
// state belongs to the Auto control runtime, not the shared execution engine.
func (r *Runtime) ClearPendingSchedule() {
	r.confirmMu.Lock()
	r.pendingSched = pendingScheduleConfirmation{}
	r.confirmMu.Unlock()
}
