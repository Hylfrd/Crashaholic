package db

// Old installations may have archived task links. Keep their conversations
// intact without creating any task execution tables for new installations.
func (d *DB) HasArchivedTaskLink(id int64) (bool, error) {
	var exists bool
	if err := d.QueryRow("SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='conversation_task_runs')").Scan(&exists); err != nil || !exists {
		return false, err
	}
	err := d.QueryRow("SELECT EXISTS(SELECT 1 FROM conversation_task_runs WHERE conversation_id=$1)", id).Scan(&exists)
	return exists, err
}
