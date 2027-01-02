package runtime

// Collaboration tables cover the three user-facing runtime flows that do not
// belong in a single challenge_control row: structured user-help requests,
// environment leases (manual and automatic), and fast intake skeletons.
const collabSchema = `
CREATE TABLE IF NOT EXISTS human_requests(
 id TEXT PRIMARY KEY,
 challenge_id TEXT NOT NULL REFERENCES challenges(id),
 session_id TEXT NOT NULL REFERENCES sessions(id),
 version INTEGER NOT NULL,
 question TEXT NOT NULL,
 evidence TEXT NOT NULL DEFAULT '',
 status TEXT NOT NULL DEFAULT 'waiting',
 answer TEXT NOT NULL DEFAULT '',
 created_ms INTEGER NOT NULL,
 resolved_ms INTEGER NOT NULL DEFAULT 0,
 resolved_by TEXT NOT NULL DEFAULT '');
CREATE INDEX IF NOT EXISTS human_requests_open ON human_requests(session_id,version,status);
CREATE INDEX IF NOT EXISTS human_requests_challenge ON human_requests(challenge_id,status);

CREATE TABLE IF NOT EXISTS challenge_environment(
 challenge_id TEXT NOT NULL REFERENCES challenges(id),
 version INTEGER NOT NULL,
 expected INTEGER NOT NULL DEFAULT 0,
 state TEXT NOT NULL DEFAULT 'none',
 reason TEXT NOT NULL DEFAULT '',
 detail TEXT NOT NULL DEFAULT '',
 static_summary TEXT NOT NULL DEFAULT '',
 required_access TEXT NOT NULL DEFAULT '',
 requested_by TEXT NOT NULL DEFAULT '',
 priority INTEGER NOT NULL DEFAULT 2,
 ready INTEGER NOT NULL DEFAULT 0,
 lease_id TEXT NOT NULL DEFAULT '',
 lease_until_ms INTEGER NOT NULL DEFAULT 0,
 not_before_ms INTEGER NOT NULL DEFAULT 0,
 updated_ms INTEGER NOT NULL DEFAULT 0,
 PRIMARY KEY(challenge_id,version));
CREATE INDEX IF NOT EXISTS challenge_environment_queue ON challenge_environment(state,version,priority,updated_ms);

CREATE TABLE IF NOT EXISTS environment_leases(
 id TEXT PRIMARY KEY,
 challenge_id TEXT NOT NULL,
 version INTEGER NOT NULL,
 lease_until_ms INTEGER NOT NULL,
 created_ms INTEGER NOT NULL,
 released_ms INTEGER NOT NULL DEFAULT 0,
 state TEXT NOT NULL DEFAULT 'active',
 round INTEGER NOT NULL DEFAULT 0,
 budget_ms INTEGER NOT NULL DEFAULT 0,
 extension_ms INTEGER NOT NULL DEFAULT 0,
 lease_ready INTEGER NOT NULL DEFAULT 0,
 checkpoint_ms INTEGER NOT NULL DEFAULT 0);
CREATE INDEX IF NOT EXISTS environment_leases_active ON environment_leases(state,challenge_id);

CREATE TABLE IF NOT EXISTS environment_policy(
 id INTEGER PRIMARY KEY CHECK(id=1),
 max_environments INTEGER NOT NULL DEFAULT 0,
 lease_ms INTEGER NOT NULL DEFAULT 0,
 first_round_ms INTEGER NOT NULL DEFAULT 0,
 updated_ms INTEGER NOT NULL DEFAULT 0);
-- Keep this bootstrap insert on the original column set. Existing projects
-- run CREATE TABLE IF NOT EXISTS before EnsureColumns adds first_round_ms, so
-- referencing the new column here would make old databases fail to open.
INSERT OR IGNORE INTO environment_policy(id,max_environments,lease_ms,updated_ms) VALUES(1,0,0,0);

CREATE TABLE IF NOT EXISTS environment_handoffs(
 lease_id TEXT PRIMARY KEY,
 challenge_id TEXT NOT NULL,
 version INTEGER NOT NULL,
 created_ms INTEGER NOT NULL);

CREATE TABLE IF NOT EXISTS environment_review_state(
 id INTEGER PRIMARY KEY CHECK(id=1),
 signature TEXT NOT NULL DEFAULT '',
 updated_ms INTEGER NOT NULL DEFAULT 0);

CREATE TABLE IF NOT EXISTS challenge_meta(
 challenge_id TEXT PRIMARY KEY REFERENCES challenges(id),
 difficulty TEXT NOT NULL DEFAULT '',
 updated_ms INTEGER NOT NULL DEFAULT 0);

CREATE TABLE IF NOT EXISTS challenge_skeletons(
 server TEXT NOT NULL,
 external_id TEXT NOT NULL,
 name TEXT NOT NULL,
 difficulty TEXT NOT NULL DEFAULT '',
 status TEXT NOT NULL DEFAULT 'material_pending',
 created_ms INTEGER NOT NULL,
 updated_ms INTEGER NOT NULL,
 PRIMARY KEY(server,external_id));
`
