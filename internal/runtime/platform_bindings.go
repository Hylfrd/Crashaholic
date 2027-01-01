package runtime

import (
	"time"

	"github.com/Hylfrd/Crashaholic/internal/settings"
)

// Direct API and SDK adapters publish stable normalized operations. Seed the
// controlled bindings once so Main and solving roles use the same submit_flag
// and redeem_hint paths as MCP projects.
func (r *Runtime) ensurePlatformBindings(server string) error {
	kind, _ := settings.SplitPlatformKey(server)
	if kind != settings.AccessAPI && kind != settings.AccessSDK {
		return nil
	}
	now := time.Now().UnixMilli()
	if _, err := r.P.DB.Exec(`INSERT INTO submission_bindings
 (server,method,flag_path,challenge_path,constants,verdict_path,accepted_values,rejected_values,updated_ms)
 VALUES(?,?,?,?,?,?,?,?,?)
 ON CONFLICT(server) DO UPDATE SET method=excluded.method,flag_path=excluded.flag_path,
 challenge_path=excluded.challenge_path,constants=excluded.constants,verdict_path=excluded.verdict_path,
 accepted_values=excluded.accepted_values,rejected_values=excluded.rejected_values,updated_ms=excluded.updated_ms`,
		server, "submit_flag", "/flag", "/unique_code", "{}", "/correct", `["true"]`, `["false"]`, now); err != nil {
		return err
	}
	if r.P.Info.Mode != "auto" {
		return nil
	}
	_, err := r.P.DB.Exec(`INSERT INTO hint_bindings(server,method,challenge_path,constants,updated_ms)
 VALUES(?,?,?,?,?)
 ON CONFLICT(server) DO UPDATE SET method=excluded.method,challenge_path=excluded.challenge_path,
 constants=excluded.constants,updated_ms=excluded.updated_ms`,
		server, "request_hint", "/unique_code", "{}", now)
	return err
}
