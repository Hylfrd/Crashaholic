package runtime

import (
	"database/sql"
	"fmt"
	"time"

	"github.com/Hylfrd/Crashaholic/agent"
)

// Append-only observations, independent of the counters consumed by the UI.
// id orders all requests (including retries); sample_no only advances when a
// non-summary request has measured input. Each session has one writer.
const modelMetricsSchema = `
CREATE TABLE IF NOT EXISTS model_requests (
 id INTEGER PRIMARY KEY, session_id TEXT NOT NULL REFERENCES sessions(id), turn_id INTEGER NOT NULL,
 request_no INTEGER NOT NULL, attempt_id TEXT NOT NULL, kind TEXT NOT NULL, compaction_id TEXT,
 started_ms INTEGER NOT NULL, duration_ms INTEGER NOT NULL, first_delta_ms INTEGER,
 model TEXT NOT NULL, adapter TEXT NOT NULL, stream INTEGER NOT NULL,
 window_tokens INTEGER NOT NULL, max_tokens INTEGER NOT NULL, status TEXT NOT NULL, stop_reason TEXT NOT NULL,
 input_tokens INTEGER NOT NULL, output_tokens INTEGER NOT NULL, cache_write_tokens INTEGER NOT NULL,
 cache_read_tokens INTEGER, cache_miss_tokens INTEGER, cache_source TEXT NOT NULL, wire_usage TEXT NOT NULL,
 output_text_bytes INTEGER NOT NULL, output_thinking_bytes INTEGER NOT NULL, output_argument_bytes INTEGER NOT NULL,
 output_calls INTEGER NOT NULL, messages INTEGER NOT NULL, tools INTEGER NOT NULL,
 sample_no INTEGER, system_hash TEXT, tools_hash TEXT, block_count INTEGER NOT NULL,
 context_bytes INTEGER NOT NULL, bytes_by_kind TEXT NOT NULL, duplicate_bytes INTEGER NOT NULL,
 prefix_blocks INTEGER, prefix_bytes INTEGER, first_change TEXT, message_estimate_tokens INTEGER NOT NULL,
 UNIQUE(session_id,sample_no)
);
CREATE INDEX IF NOT EXISTS model_requests_turn ON model_requests(turn_id,id);
CREATE INDEX IF NOT EXISTS model_requests_compaction ON model_requests(compaction_id) WHERE compaction_id IS NOT NULL;
CREATE TABLE IF NOT EXISTS model_compactions (
 id TEXT PRIMARY KEY, session_id TEXT NOT NULL REFERENCES sessions(id),turn_id INTEGER NOT NULL,
 started_ms INTEGER NOT NULL, trigger TEXT NOT NULL, last_tokens INTEGER NOT NULL,
 replaced_results INTEGER NOT NULL, removed_bytes INTEGER NOT NULL, marker_bytes INTEGER NOT NULL,
 summary_requests INTEGER NOT NULL, applied INTEGER NOT NULL, pre_tokens INTEGER,
 summarized_messages INTEGER, summary_bytes INTEGER
);
CREATE INDEX IF NOT EXISTS model_compactions_session ON model_compactions(session_id,started_ms);
CREATE TABLE IF NOT EXISTS model_context_spans (
 session_id TEXT NOT NULL REFERENCES sessions(id), position INTEGER NOT NULL,
 first_sample INTEGER NOT NULL, last_sample INTEGER,
 kind TEXT NOT NULL, digest TEXT NOT NULL, ref TEXT NOT NULL, bytes INTEGER NOT NULL,
 PRIMARY KEY(session_id,position,first_sample)
) WITHOUT ROWID;
CREATE UNIQUE INDEX IF NOT EXISTS model_context_active
 ON model_context_spans(session_id,position) WHERE last_sample IS NULL;
CREATE VIEW IF NOT EXISTS model_context_lifetimes AS
 WITH latest AS (SELECT session_id,max(sample_no) AS n FROM model_requests GROUP BY session_id)
 SELECT s.session_id,s.kind,s.digest,min(s.first_sample) AS first_sample,
 max(coalesce(s.last_sample,l.n)) AS last_sample,
 sum(coalesce(s.last_sample,l.n)-s.first_sample+1) AS appearances,
 sum((coalesce(s.last_sample,l.n)-s.first_sample+1)*s.bytes) AS cumulative_bytes
 FROM model_context_spans s JOIN latest l ON s.session_id=l.session_id
 GROUP BY s.session_id,s.kind,s.digest;
CREATE VIEW IF NOT EXISTS model_usage_totals AS
 SELECT r.session_id,s.role,s.challenge_id,r.model,r.adapter,r.kind,
 count(*) AS requests, count(DISTINCT r.turn_id) AS turns,
 count(r.cache_read_tokens) AS cache_samples,
 sum(r.input_tokens) AS input_tokens,sum(r.output_tokens) AS output_tokens,
 sum(r.cache_read_tokens) AS cache_read_tokens,sum(r.cache_write_tokens) AS cache_write_tokens,
 sum(r.cache_miss_tokens) AS cache_miss_tokens,
 sum(CASE WHEN r.cache_read_tokens IS NULL THEN r.input_tokens ELSE 0 END) AS unclassified_input_tokens,
 1.0*sum(r.cache_read_tokens)/nullif(sum(r.cache_read_tokens+r.cache_miss_tokens),0) AS cache_hit_rate,
 avg(r.cache_miss_tokens) AS avg_cache_miss_tokens,
 sum(r.context_bytes) AS context_bytes,sum(r.duplicate_bytes) AS duplicate_bytes,
 sum(r.duration_ms) AS duration_ms
 FROM model_requests r JOIN sessions s ON s.id=r.session_id
 GROUP BY r.session_id,r.model,r.adapter,r.kind;
`

type metricWriter struct {
	db      *sql.DB
	session string
	turn    int64
	window  int
	pending string
	loaded  bool
	sample  int
	prev    []agent.ContextBlock
}

func (w *metricWriter) compaction(e agent.CompactionMetrics) error {
	var before, count, size any
	if e.Applied {
		before, count, size = e.PreTokens, e.MessagesSummarized, e.SummaryBytes
	}
	_, err := w.db.Exec(`INSERT INTO model_compactions
    (id,session_id,turn_id,started_ms,trigger,last_tokens,replaced_results,removed_bytes,marker_bytes,
     summary_requests,applied,pre_tokens,summarized_messages,summary_bytes)
    VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		e.ID, w.session, w.turn, e.Started.UnixMilli(), e.Trigger, e.LastTokens, e.Replaced, e.RemovedBytes,
		e.MarkerBytes, e.Requests, e.Applied, before, count, size)
	if err == nil {
		w.pending = e.ID
	}
	return err
}

func (w *metricWriter) load() error {
	if err := w.db.QueryRow(`SELECT coalesce(max(sample_no),0) FROM model_requests WHERE session_id=?`, w.session).Scan(&w.sample); err != nil {
		return err
	}
	rows, err := w.db.Query(`SELECT position,kind,digest,ref,bytes FROM model_context_spans
      WHERE session_id=? AND last_sample IS NULL ORDER BY position`, w.session)
	if err != nil {
		return err
	}
	defer rows.Close()
	w.prev = nil
	for rows.Next() {
		var b agent.ContextBlock
		var pos int
		if err := rows.Scan(&pos, &b.Kind, &b.Digest, &b.Ref, &b.Bytes); err != nil {
			return err
		}
		if pos != len(w.prev) {
			return fmt.Errorf("missing context position %d", len(w.prev))
		}
		w.prev = append(w.prev, b)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	w.loaded = true
	return nil
}

// Never let a missing cache field silently become a full miss. Keep both
// counters in wire_usage for gateways that report conflicting aliases.
func cacheAccounting(r ModelUsageRecord, w agent.WireUsage) (read, miss *int, source string) {
	if r.InputTokens == 0 {
		return nil, nil, "unknown"
	}
	hit := w.Cached
	source = "details"
	if hit == nil && w.Hit != nil {
		hit = w.Hit
		source = "prompt_cache_hit"
	}
	if hit == nil && w.Miss != nil {
		v := r.InputTokens - *w.Miss
		hit = &v
		source = "prompt_cache_miss"
	}
	if hit == nil && r.CacheReadTokens > 0 {
		hit = &r.CacheReadTokens
		source = "sdk"
	}
	if hit == nil {
		return nil, nil, "unknown"
	}
	n := r.InputTokens - *hit
	if *hit < 0 || n < 0 || w.Hit != nil && *w.Hit != *hit || w.Miss != nil && *w.Miss != n || r.CacheReadTokens > 0 && r.CacheReadTokens != *hit {
		return nil, nil, "conflict"
	}
	return hit, &n, source
}

type footprint struct {
	size, duplicate       int
	system, tools         string
	byKind                map[string]int
	prefix, bytes, change any
}

func describeBlocks(prev, b []agent.ContextBlock) footprint {
	f := footprint{byKind: make(map[string]int)}
	seen := make(map[string]bool, len(b))
	for _, v := range b {
		f.size += v.Bytes
		f.byKind[v.Kind] += v.Bytes
		if v.Kind == "system" {
			f.system = v.Digest
		}
		if v.Kind == "tools" {
			f.tools = v.Digest
		}
		id := v.Kind + ":" + v.Digest
		if seen[id] {
			f.duplicate += v.Bytes
		}
		seen[id] = true
	}
	if len(prev) == 0 {
		return f
	}
	n, size := 0, 0
	for n < len(prev) && n < len(b) && b[n] == prev[n] {
		size += b[n].Bytes
		n++
	}
	f.prefix, f.bytes = n, size
	switch {
	case n == len(prev) && n == len(b):
		f.change = "identical"
	case n == len(prev):
		f.change = "append"
	case n == len(b):
		f.change = "shorter"
	default:
		f.change = b[n].Kind
	}
	return f
}

func (w *metricWriter) record(r ModelUsageRecord, m *agent.RequestMetrics, now time.Time) error {
	if m == nil {
		m = &agent.RequestMetrics{Started: now.Add(-time.Duration(r.DurationMS) * time.Millisecond)}
	}
	kind, link := "normal", w.pending
	var sample any
	var prev []agent.ContextBlock
	if m.SummaryID != "" {
		kind, link = "summary", m.SummaryID
	} else {
		w.pending = ""
		if !w.loaded {
			if err := w.load(); err != nil {
				return err
			}
		}
		prev = w.prev
		if r.InputTokens > 0 && len(m.Blocks) > 0 {
			sample = w.sample + 1
		}
	}
	f := describeBlocks(prev, m.Blocks)
	read, miss, source := cacheAccounting(r, m.Wire)
	tx, err := w.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	_, err = tx.Exec(`INSERT INTO model_requests (
      session_id,turn_id,request_no,attempt_id,kind,compaction_id,
      started_ms,duration_ms,first_delta_ms,model,adapter,stream,
      window_tokens,max_tokens,status,stop_reason,input_tokens,output_tokens,cache_write_tokens,
      cache_read_tokens,cache_miss_tokens,cache_source,wire_usage,
      output_text_bytes,output_thinking_bytes,output_argument_bytes,output_calls,messages,tools,
      sample_no,system_hash,tools_hash,block_count,context_bytes,bytes_by_kind,duplicate_bytes,
      prefix_blocks,prefix_bytes,first_change,message_estimate_tokens)
      VALUES(?,?,?,?,?,nullif(?,''),?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		w.session, w.turn, r.Request, m.AttemptID, kind, link,
		m.Started.UnixMilli(), r.DurationMS, m.FirstDeltaMS, r.Model, r.Adapter, m.Stream,
		w.window, m.MaxTokens, r.Status, m.StopReason, r.InputTokens, r.OutputTokens, r.CacheWriteTokens,
		read, miss, source, marshal(m.Wire), m.TextBytes, m.ThinkingBytes, m.ArgumentBytes, m.Calls, m.Messages, m.Tools,
		sample, f.system, f.tools, len(m.Blocks), f.size, marshal(f.byKind), f.duplicate,
		f.prefix, f.bytes, f.change, m.MessageEstimateTokens)
	if err != nil {
		return err
	}
	if sample != nil {
		if err = w.updateSpans(tx, m.Blocks); err != nil {
			return err
		}
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	if sample != nil {
		w.prev = m.Blocks
		w.sample++
	}
	return nil
}

// Only write changed positions. Unchanged spans are extended implicitly by
// advancing sample_no in the same transaction.
func (w *metricWriter) updateSpans(tx *sql.Tx, blocks []agent.ContextBlock) error {
	for i := 0; i < max(len(blocks), len(w.prev)); i++ {
		if i < len(w.prev) && i < len(blocks) && w.prev[i] == blocks[i] {
			continue
		}
		if i < len(w.prev) {
			if _, err := tx.Exec(`UPDATE model_context_spans SET last_sample=?
                WHERE session_id=? AND position=? AND last_sample IS NULL`, w.sample, w.session, i); err != nil {
				return err
			}
		}
		if i < len(blocks) {
			b := blocks[i]
			if _, err := tx.Exec(`INSERT INTO model_context_spans(session_id,position,first_sample,kind,digest,ref,bytes)
              VALUES (?,?,?,?,?,?,?)`, w.session, i, w.sample+1, b.Kind, b.Digest, b.Ref, b.Bytes); err != nil {
				return err
			}
		}
	}
	return nil
}
