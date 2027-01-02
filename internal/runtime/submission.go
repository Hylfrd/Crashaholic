package runtime

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Autumn-27/norma/tool"
	"github.com/Hylfrd/Crashaholic/internal/contest"
	"github.com/Hylfrd/Crashaholic/internal/project"
	"github.com/Hylfrd/Crashaholic/internal/settings"
)

const bindSubmissionToolName = "bind_flag_submission"

// Controlled submissions are often clustered (several solvers report around
// the same time). Reusing a short-lived MCP session avoids repeating
// initialize + tools/list for every flag without keeping credentials or
// subprocesses alive indefinitely. Configuration changes and a broken
// transport always cause the cached session to be replaced.
const (
	submissionSessionTTL      = 20 * time.Second
	submissionSessionCapacity = 8
)

type submissionSession struct {
	key       string
	client    platformSession
	discovery contest.Discovery
	inUse     int
	lastUsed  time.Time
	timer     *time.Timer
	broken    bool
}

type submissionSessionLease struct {
	pool  *submissionSessionPool
	entry *submissionSession
}

type submissionSessionPool struct {
	ttl      time.Duration
	capacity int
	now      func() time.Time

	mu      sync.Mutex
	entries map[string]*submissionSession
	loading map[string]chan struct{}
}

func newSubmissionSessionPool(ttl time.Duration, capacity int) *submissionSessionPool {
	return &submissionSessionPool{
		ttl: ttl, capacity: capacity, now: time.Now,
		entries: map[string]*submissionSession{}, loading: map[string]chan struct{}{},
	}
}

var runtimePlatformSessions = newSubmissionSessionPool(submissionSessionTTL, submissionSessionCapacity)

// acquire returns a leased session. Multiple callers may share an entry;
// contest.Client serializes wire RPCs and closes only after the last user has
// released it. The loading map prevents a burst of submissions from opening
// duplicate MCP sessions during the same handshake.
func (p *submissionSessionPool) acquire(ctx context.Context, key string, open func() (platformSession, contest.Discovery, error)) (*submissionSession, *submissionSessionLease, error) {
	for {
		p.mu.Lock()
		now := p.now()
		if entry := p.entries[key]; entry != nil {
			if !entry.broken && (entry.inUse > 0 || now.Sub(entry.lastUsed) < p.ttl) {
				entry.inUse++
				entry.lastUsed = now
				if entry.timer != nil {
					entry.timer.Stop()
					entry.timer = nil
				}
				p.mu.Unlock()
				return entry, &submissionSessionLease{pool: p, entry: entry}, nil
			}
			delete(p.entries, key)
			entry.broken = true
			if entry.inUse == 0 && entry.timer != nil {
				entry.timer.Stop()
				entry.timer = nil
			}
			p.mu.Unlock()
			if entry.inUse == 0 {
				_ = entry.client.Close()
			}
			continue
		}
		if wait := p.loading[key]; wait != nil {
			p.mu.Unlock()
			select {
			case <-ctx.Done():
				return nil, nil, ctx.Err()
			case <-wait:
				continue
			}
		}
		wait := make(chan struct{})
		p.loading[key] = wait
		p.mu.Unlock()

		client, discovery, err := open()
		p.mu.Lock()
		delete(p.loading, key)
		close(wait)
		if err != nil {
			p.mu.Unlock()
			return nil, nil, err
		}
		entry := &submissionSession{
			key: key, client: client, discovery: discovery,
			inUse: 1, lastUsed: p.now(),
		}
		p.entries[key] = entry
		var evicted []*submissionSession
		for len(p.entries) > p.capacity {
			var oldest *submissionSession
			for suffix, candidate := range p.entries {
				if suffix == key || candidate.inUse > 0 || candidate.broken {
					continue
				}
				if oldest == nil || candidate.lastUsed.Before(oldest.lastUsed) {
					oldest = candidate
				}
			}
			if oldest == nil {
				break
			}
			delete(p.entries, oldest.key)
			if oldest.timer != nil {
				oldest.timer.Stop()
				oldest.timer = nil
			}
			evicted = append(evicted, oldest)
		}
		p.mu.Unlock()
		for _, old := range evicted {
			_ = old.client.Close()
		}
		return entry, &submissionSessionLease{pool: p, entry: entry}, nil
	}
}

func (l *submissionSessionLease) release(discard bool) {
	if l == nil || l.pool == nil || l.entry == nil {
		return
	}
	p, entry := l.pool, l.entry
	p.mu.Lock()
	if entry.inUse > 0 {
		entry.inUse--
	}
	if discard {
		entry.broken = true
	}
	now := p.now()
	entry.lastUsed = now
	owned := p.entries[entry.key] == entry
	closeNow := entry.inUse == 0 && (!owned || entry.broken || now.Sub(entry.lastUsed) >= p.ttl)
	if closeNow {
		if owned {
			delete(p.entries, entry.key)
		}
		if entry.timer != nil {
			entry.timer.Stop()
			entry.timer = nil
		}
	} else if owned && entry.inUse == 0 {
		if entry.timer != nil {
			entry.timer.Stop()
		}
		entry.timer = time.AfterFunc(p.ttl, func() { p.expire(entry) })
	}
	p.mu.Unlock()
	if closeNow {
		_ = entry.client.Close()
	}
}

func (p *submissionSessionPool) expire(entry *submissionSession) {
	p.mu.Lock()
	if p.entries[entry.key] != entry || entry.inUse > 0 || entry.broken || p.now().Sub(entry.lastUsed) < p.ttl {
		p.mu.Unlock()
		return
	}
	delete(p.entries, entry.key)
	entry.timer = nil
	p.mu.Unlock()
	_ = entry.client.Close()
}

// closePrefix releases idle sessions when a project runtime closes. Active
// leases are marked broken and their final release closes the transport.
func (p *submissionSessionPool) closePrefix(prefix string) {
	p.mu.Lock()
	var closeNow []platformSession
	for key, entry := range p.entries {
		if !strings.HasPrefix(key, prefix) {
			continue
		}
		entry.broken = true
		if entry.inUse == 0 {
			delete(p.entries, key)
			if entry.timer != nil {
				entry.timer.Stop()
				entry.timer = nil
			}
			closeNow = append(closeNow, entry.client)
		}
	}
	p.mu.Unlock()
	for _, client := range closeNow {
		_ = client.Close()
	}
}

type submissionBinding struct {
	Server          string
	Method          string
	FlagPath        string
	ChallengePath   string
	Constants       map[string]any
	VerdictPath     string
	AcceptedValues  []string
	RejectedValues  []string
	DuplicateValues []string
}

func (r *Engine) bindSubmissionTool(server string, discovery contest.Discovery) tool.CoreTool {
	return spec(bindSubmissionToolName,
		"Main 根据当前平台真实工具 schema 绑定唯一的 flag 提交接口。method 是平台原始方法名；flag_path 和 challenge_path 是写入参数的 JSON Pointer（如 /flag、/challenge_id）；constants_json 是每次调用附带的对象常量；verdict_path 指向判定字段，accepted_values/rejected_values 是该字段的 JSON 标量数组。无法确认方法或字段时不要绑定或猜测。",
		[]field{
			{name: "method"},
			{name: "flag_path"},
			{name: "challenge_path", optional: true, description: "JSON Pointer，用于写入当前题目的 external_id；不需要时留空。"},
			{name: "constants_json", optional: true, description: "JSON 对象字符串，例如 {\"confirmation\":true}；默认 {}。"},
			{name: "verdict_path", optional: true, description: "响应中判定字段的 JSON Pointer；留空时每次提交先记为 UNKNOWN，由 Main 读取原始回执后复核或再绑定明确映射。"},
			{name: "accepted_values", optional: true, description: "JSON 数组字符串，例如 [true] 或 [\"accepted\"]。"},
			{name: "rejected_values", optional: true, description: "JSON 数组字符串，例如 [false] 或 [\"rejected\"]。"},
			{name: "duplicate_values", optional: true, description: "明确表示候选此前已经提交过的 JSON 标量数组，例如 [\"duplicate\"]；它会保存为 DUPLICATE，不归入 UNKNOWN。"},
		}, func(a args) (any, error) {
			return r.bindSubmission(server, discovery, a)
		})
}

func (r *Engine) bindSubmission(server string, discovery contest.Discovery, a args) (any, error) {
	method := strings.TrimSpace(a["method"])
	flagPath := strings.TrimSpace(a["flag_path"])
	challengePath := strings.TrimSpace(a["challenge_path"])
	verdictPath := strings.TrimSpace(a["verdict_path"])
	def, ok := findContestTool(discovery, method)
	if !ok {
		return nil, errors.New("当前平台工具清单中没有该方法，请先用 discover_contest 核对原始方法名")
	}
	if def.Annotations["readOnlyHint"] == true {
		return nil, errors.New("只读方法不能绑定为 flag 提交接口")
	}
	if err := validateInputPointer(def, flagPath, "flag_path"); err != nil {
		return nil, err
	}
	if challengePath != "" {
		if challengePath == flagPath {
			return nil, errors.New("challenge_path 不能与 flag_path 相同")
		}
		if err := validateInputPointer(def, challengePath, "challenge_path"); err != nil {
			return nil, err
		}
	}
	constantsText := strings.TrimSpace(a["constants_json"])
	if constantsText == "" {
		constantsText = "{}"
	}
	constants, err := decodeObject(constantsText)
	if err != nil || len(constantsText) > 16<<10 {
		return nil, errors.New("constants_json 必须是大小不超过 16 KiB 的 JSON 对象")
	}
	for _, path := range []string{flagPath, challengePath} {
		if path == "" {
			continue
		}
		tokens, _ := pointerTokens(path)
		if _, conflict := constants[tokens[0]]; conflict {
			return nil, fmt.Errorf("%s 的顶层字段与 constants_json 冲突", path)
		}
	}
	covered := map[string]bool{}
	addPointerRoot(covered, flagPath)
	addPointerRoot(covered, challengePath)
	for key := range constants {
		covered[key] = true
	}
	if err := validateRequiredInputCoverage(def, covered, "submission"); err != nil {
		return nil, err
	}
	accepted, err := decodeValueList(a["accepted_values"])
	if err != nil {
		return nil, errors.New("accepted_values 必须是 JSON 标量数组")
	}
	rejected, err := decodeValueList(a["rejected_values"])
	if err != nil {
		return nil, errors.New("rejected_values 必须是 JSON 标量数组")
	}
	duplicate, err := decodeValueList(a["duplicate_values"])
	if err != nil {
		return nil, errors.New("duplicate_values 必须是 JSON 标量数组")
	}
	for _, value := range accepted {
		if containsString(rejected, strings.ToLower(strings.TrimSpace(value))) {
			return nil, errors.New("accepted_values 与 rejected_values 不能包含同一取值")
		}
		if containsString(duplicate, strings.ToLower(strings.TrimSpace(value))) {
			return nil, errors.New("accepted_values 与 duplicate_values 不能包含同一取值")
		}
	}
	for _, value := range rejected {
		if containsString(duplicate, strings.ToLower(strings.TrimSpace(value))) {
			return nil, errors.New("rejected_values 与 duplicate_values 不能包含同一取值")
		}
	}
	if verdictPath != "" {
		if _, err := pointerTokens(verdictPath); err != nil {
			return nil, errors.New("verdict_path 必须是 JSON Pointer")
		}
		if len(accepted) == 0 && len(rejected) == 0 && len(duplicate) == 0 {
			return nil, errors.New("设置 verdict_path 时至少提供 accepted_values、rejected_values 或 duplicate_values")
		}
	} else if len(accepted) != 0 || len(rejected) != 0 {
		return nil, errors.New("accepted_values/rejected_values 需要配合 verdict_path；duplicate_values 可单独用于结构化错误码")
	}
	rawConstants, _ := json.Marshal(constants)
	rawAccepted, _ := json.Marshal(accepted)
	rawRejected, _ := json.Marshal(rejected)
	rawDuplicate, _ := json.Marshal(duplicate)
	now := time.Now().UnixMilli()
	if _, err := r.P.DB.Exec(`INSERT INTO submission_bindings
 (server,method,flag_path,challenge_path,constants,verdict_path,accepted_values,rejected_values,duplicate_values,updated_ms)
 VALUES(?,?,?,?,?,?,?,?,?,?)
 ON CONFLICT(server) DO UPDATE SET method=excluded.method,flag_path=excluded.flag_path,
 challenge_path=excluded.challenge_path,constants=excluded.constants,verdict_path=excluded.verdict_path,
 accepted_values=excluded.accepted_values,rejected_values=excluded.rejected_values,
 duplicate_values=excluded.duplicate_values,updated_ms=excluded.updated_ms`,
		server, method, flagPath, challengePath, string(rawConstants), verdictPath,
		string(rawAccepted), string(rawRejected), string(rawDuplicate), now); err != nil {
		return nil, err
	}
	return map[string]any{
		"server": server, "method": method, "flag_path": flagPath,
		"challenge_path": challengePath, "constants": constants,
		"verdict_path": verdictPath, "accepted_values": accepted, "rejected_values": rejected,
		"duplicate_values": duplicate,
		"bound":            true,
	}, nil
}

func findContestTool(d contest.Discovery, name string) (contest.Tool, bool) {
	for _, candidate := range d.Tools {
		if candidate.Name == name {
			return candidate, true
		}
	}
	return contest.Tool{}, false
}

func validateInputPointer(def contest.Tool, path, label string) error {
	tokens, err := pointerTokens(path)
	if err != nil || len(tokens) == 0 {
		return fmt.Errorf("%s 必须是 JSON Pointer，例如 /flag", label)
	}
	props, _ := def.InputSchema["properties"].(map[string]any)
	if len(props) > 0 {
		if _, ok := props[tokens[0]]; !ok {
			return fmt.Errorf("%s 的顶层字段 %q 不在该方法的输入 schema 中", label, tokens[0])
		}
	}
	if len(tokens) == 1 {
		return nil
	}
	child := props[tokens[0]]
	for _, token := range tokens[1:] {
		obj, _ := child.(map[string]any)
		if obj["type"] == "array" {
			index, err := strconv.Atoi(token)
			if err != nil || index < 0 {
				return fmt.Errorf("%s 的数组下标 %q 无效", label, token)
			}
			items, _ := obj["items"].(map[string]any)
			if items == nil {
				return nil
			}
			child = items
			continue
		}
		nested, _ := obj["properties"].(map[string]any)
		if len(nested) == 0 {
			// Schema composition or free-form objects can hide nested fields;
			// the platform remains the final validator for this optional path.
			return nil
		}
		child, _ = nested[token]
		if child == nil {
			return fmt.Errorf("%s 的字段 %q 不在该方法的输入 schema 中", label, token)
		}
	}
	return nil
}

// pointerTokens applies RFC 6901 escaping and deliberately yields only plain
// object members. Submission arguments are objects; array construction would
// require a platform-specific template and is not guessed here.
func pointerTokens(path string) ([]string, error) {
	if path == "" || !strings.HasPrefix(path, "/") || len(path) > 1024 {
		return nil, errors.New("invalid JSON Pointer")
	}
	parts := strings.Split(path[1:], "/")
	out := make([]string, 0, len(parts))
	for _, raw := range parts {
		var token strings.Builder
		for i := 0; i < len(raw); i++ {
			if raw[i] != '~' {
				token.WriteByte(raw[i])
				continue
			}
			if i+1 >= len(raw) || raw[i+1] != '0' && raw[i+1] != '1' {
				return nil, errors.New("invalid JSON Pointer escape")
			}
			if raw[i+1] == '0' {
				token.WriteByte('~')
			} else {
				token.WriteByte('/')
			}
			i++
		}
		if token.Len() == 0 {
			return nil, errors.New("empty JSON Pointer token")
		}
		out = append(out, token.String())
	}
	return out, nil
}

func decodeObject(raw string) (map[string]any, error) {
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.UseNumber()
	var value map[string]any
	if err := decoder.Decode(&value); err != nil || value == nil {
		return nil, errors.New("expected JSON object")
	}
	if decoder.Decode(new(any)) == nil {
		return nil, errors.New("trailing data")
	}
	return value, nil
}

func decodeValueList(raw string) ([]string, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.UseNumber()
	var values []any
	if err := decoder.Decode(&values); err != nil || len(values) > 32 {
		return nil, errors.New("expected scalar list")
	}
	out := make([]string, 0, len(values))
	for _, value := range values {
		text, ok := scalarText(value)
		if !ok {
			return nil, errors.New("non-scalar")
		}
		out = append(out, strings.ToLower(strings.TrimSpace(text)))
	}
	return out, nil
}

func scalarText(value any) (string, bool) {
	switch v := value.(type) {
	case string:
		return v, true
	case bool:
		return strconv.FormatBool(v), true
	case json.Number:
		return v.String(), true
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64), true
	case nil:
		return "null", true
	default:
		return "", false
	}
}

func (r *Engine) submissionBinding(server string) (submissionBinding, bool, error) {
	var b submissionBinding
	var constants, accepted, rejected, duplicate string
	err := r.P.DB.QueryRow(`SELECT server,method,flag_path,challenge_path,constants,verdict_path,accepted_values,rejected_values,duplicate_values
 FROM submission_bindings WHERE server=?`, server).Scan(
		&b.Server, &b.Method, &b.FlagPath, &b.ChallengePath, &constants, &b.VerdictPath, &accepted, &rejected, &duplicate,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return submissionBinding{}, false, nil
	}
	if err != nil {
		return submissionBinding{}, false, err
	}
	if err = json.Unmarshal([]byte(constants), &b.Constants); err != nil || b.Constants == nil {
		return submissionBinding{}, false, errors.New("保存的提交常量无效，请由 Main 重新绑定")
	}
	if err = json.Unmarshal([]byte(accepted), &b.AcceptedValues); err != nil {
		return submissionBinding{}, false, errors.New("保存的通过判定无效，请由 Main 重新绑定")
	}
	if err = json.Unmarshal([]byte(rejected), &b.RejectedValues); err != nil {
		return submissionBinding{}, false, errors.New("保存的拒绝判定无效，请由 Main 重新绑定")
	}
	if err = json.Unmarshal([]byte(duplicate), &b.DuplicateValues); err != nil {
		return submissionBinding{}, false, errors.New("保存的重复判定无效，请由 Main 重新绑定")
	}
	return b, true, nil
}

// A controlled submit path can exist only after a project MCP is selected.
// The method binding is deliberately checked at call time: Main may need to
// discover and bind it within the same turn before invoking submit_flag.
func (r *Engine) submitFlagAvailable() bool {
	if r == nil || r.P == nil || r.P.DB == nil {
		return false
	}
	o, err := r.Options()
	return err == nil && strings.TrimSpace(o.Server) != ""
}

func (r *Engine) submitFlagTool(s project.Session) tool.CoreTool {
	return ctxSpec("submit_flag",
		"提交本题候选 Flag 并核验平台回执。优先传 report_flag 返回的 flag_id；解题角色也可只传 value，由宿主先登记再去重。Engine 使用 Main 绑定的当前平台提交接口并保存完整回执。Auto 题需要运行时，若环境已停止会返回 ENVIRONMENT_REQUIRED 且不发送；若平台在环境不活跃时错误地返回否定，结果会保存为 RETRYABLE，环境恢复后可按同一 flag_id 重试。ACCEPTED/REJECTED/DUPLICATE/SUBMITTING/UNKNOWN 是缓存状态，不会再次发送。",
		[]field{
			{name: "flag_id", optional: true, description: "report_flag 返回的候选编号。"},
			{name: "value", optional: true, description: "尚未登记过的原始候选值；已登记候选请改用 flag_id。"},
		}, func(ctx context.Context, a args) (any, error) {
			return r.submitFlag(ctx, s, a)
		})
}

func (r *Engine) submitFlag(ctx context.Context, s project.Session, a args) (any, error) {
	flagID := strings.TrimSpace(a["flag_id"])
	value := strings.TrimSpace(a["value"])
	if flagID == "" && value == "" {
		return nil, errors.New("请提供 flag_id 或 value")
	}
	var f project.Flag
	var err error
	if flagID != "" {
		f, err = r.currentSessionFlag(s, flagID)
		if err != nil {
			return nil, err
		}
		if value != "" && value != f.Value {
			return nil, errors.New("flag_id 与 value 指向不同候选")
		}
	} else {
		if s.Role != "triage" && s.Role != "command" && s.Role != "solver" && !isHelperRole(s.Role) {
			return nil, errors.New("Main 需要提供已有 flag_id")
		}
		f, _, err = r.Report(s.ID, value)
		if err != nil {
			return nil, err
		}
	}
	switch f.Status {
	case "ACCEPTED", "REJECTED", "DUPLICATE", "SUBMITTING", "UNKNOWN":
		return submissionState(f, true), nil
	}
	o, err := r.Options()
	if err != nil {
		return nil, err
	}
	c, err := r.P.Challenge(f.ChallengeID)
	if err != nil {
		return nil, err
	}
	if c.ExternalID == "" || c.Source != o.Server {
		return nil, errors.New("该候选没有绑定当前平台的题号，不能平台提交")
	}
	binding, bound, err := r.submissionBinding(o.Server)
	if err != nil {
		return nil, err
	}
	if !bound {
		if s.Role != "main" {
			if err := r.askMainToBindSubmission(f, c, o.Server); err != nil {
				return nil, err
			}
		}
		message := "Main 尚未绑定当前平台的 flag 提交接口；候选已登记，请先按真实 schema 绑定再提交，不要重复调用。"
		if s.Role != "main" {
			message = "Main 尚未绑定当前平台的 flag 提交接口；候选已登记，宿主已通知 Main 核验 schema 并绑定，不要再次提交。"
		}
		return map[string]any{
			"flag_id": f.ID, "challenge_id": f.ChallengeID, "status": "BINDING_REQUIRED",
			"submitted": false, "message": message,
		}, nil
	}
	if !r.live(o.Server) {
		return nil, errors.New("项目已暂停、未运行或平台绑定已变更，未发送提交")
	}
	envBefore := r.submissionEnvironmentStatus(f.ChallengeID, c.Version)
	if envBefore.Required && !envBefore.Ready {
		return submissionEnvironmentRequired(f, envBefore), nil
	}
	payload, rawArgs, err := buildSubmissionArguments(binding, c, f.Value)
	if err != nil {
		return nil, err
	}
	key := r.submissionSessionKey(o.Server)
	session, lease, err := runtimePlatformSessions.acquire(ctx, key, func() (platformSession, contest.Discovery, error) {
		client, openErr := r.openPlatform(ctx, o.Server)
		if openErr != nil {
			return nil, contest.Discovery{}, fmt.Errorf("平台连接失败，尚未提交：%w", openErr)
		}
		discoveryCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		discovery, discoverErr := client.Discover(discoveryCtx)
		if discoverErr != nil {
			_ = client.Close()
			return nil, contest.Discovery{}, fmt.Errorf("读取平台提交 schema 失败，尚未提交：%w", discoverErr)
		}
		return client, discovery, nil
	})
	if err != nil {
		return nil, err
	}
	discardSession := false
	defer func() { lease.release(discardSession) }()
	client, discovery := session.client, session.discovery
	def, ok := findContestTool(discovery, binding.Method)
	if !ok {
		discardSession = true
		return nil, errors.New("已绑定的提交方法不在当前平台清单中，请 Main 重新绑定")
	}
	if def.Annotations["readOnlyHint"] == true {
		discardSession = true
		return nil, errors.New("已绑定的方法标记为只读，拒绝提交；请 Main 重新核对")
	}
	submitTool, err := client.ProjectTool(o.Server, def)
	if err != nil {
		discardSession = true
		return nil, errors.New("提交参数无法按平台 schema 编码，尚未发送；请 Main 核对绑定")
	}
	if err := tool.ValidateInput(submitTool.InputSchema(), rawArgs); err != nil {
		discardSession = true
		return nil, errors.New("提交参数不符合绑定后的平台 schema，尚未发送；请 Main 核对 flag_path、challenge_path 和常量")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !r.live(o.Server) {
		return nil, errors.New("项目已暂停或平台绑定已变更，未发送提交")
	}
	envAtSend := r.submissionEnvironmentStatus(f.ChallengeID, c.Version)
	if envAtSend.Required && !envAtSend.Ready {
		return submissionEnvironmentRequired(f, envAtSend), nil
	}
	// SetFlagStatus checks the previous state and current revision in one
	// transaction. Only the caller that entered SUBMITTING may send.
	if err := r.P.SetFlagStatus(f.ID, "SUBMITTING", "controlled flag submission"); err != nil {
		fresh, lookupErr := r.currentSessionFlag(s, f.ID)
		if lookupErr == nil && fresh.Status != "FOUND" && fresh.Status != "DELIVERED" {
			return submissionState(fresh, true), nil
		}
		return nil, err
	}
	callValue, callErr := client.Call(ctx, binding.Method, payload)
	var platformErr *contest.ProfileCallError
	if callErr != nil && !errors.As(callErr, &platformErr) {
		discardSession = true
		return r.finishSubmission(f, contest.Receipt{Status: "unknown", Unresolved: "提交调用中断，结果未知；不要重复提交，等待 Main 核对"}, nil)
	}
	rawData := callValue
	isError := false
	if platformErr != nil {
		isError = true
		rawData = platformErr.Data
		if rawData == nil {
			rawData = map[string]any{
				"status": platformErr.Status, "code": platformErr.Code,
				"type": platformErr.Type, "message": platformErr.Message,
			}
		}
	} else if callValue == nil {
		rawData = map[string]any{}
	}
	text := marshal(rawData)
	data := observationData(text)
	ref := ""
	if len(text) <= maxObservationBytes {
		index := newObservationIndex(r.P, o.Server)
		ref = index.add(binding.Method, rawArgs, text, data)
	}
	status, evidence := binding.interpret(data, isError)
	envAfter := r.submissionEnvironmentStatus(f.ChallengeID, c.Version)
	retryableEnvironment := envBefore.Required && status == "REJECTED" &&
		(!envBefore.Ready || !envAfter.Ready)
	if retryableEnvironment {
		status = flagStatusRetryable
	}
	receipt := contest.Receipt{
		Status: strings.ToLower(status), Feedback: submissionFeedback(data, text), Evidence: evidence,
		ObservationRef: ref,
	}
	if retryableEnvironment {
		receipt.Unresolved = submissionEnvironmentRetryNote(envBefore, envAfter)
		receipt.ReviewedBy = "runtime:environment-gate"
	}
	if status != "UNKNOWN" {
		if receipt.ReviewedBy == "" {
			receipt.ReviewedBy = "runtime:binding"
		}
	}
	progressData, _ := data.(map[string]any)
	return r.finishSubmission(f, receipt, progressData)
}

func (r *Engine) finishSubmission(f project.Flag, receipt contest.Receipt, data map[string]any) (any, error) {
	f.Status, f.Receipt = strings.ToUpper(receipt.Status), marshal(receipt)
	if err := r.recordReceipt(f.ID, f.Status, f.Receipt, receipt.ObservationRef, nil); err != nil {
		return nil, err
	}
	if err := r.applySubmissionProgress(f, f.Status, data); err != nil {
		return nil, err
	}
	pulse(r.network)
	out := submissionState(f, false)
	out["submitted"] = receipt.Unresolved == ""
	if strings.EqualFold(receipt.Status, flagStatusRetryable) {
		out["retryable"] = true
		out["reason"] = "environment_inactive"
		out["submitted"] = true
	}
	if progress, progressErr := r.P.FlagProgress(f.ChallengeID, challengeVersion(r, f.ChallengeID)); progressErr == nil {
		out["progress"] = progress
	}
	if complete, completeErr := r.challengeComplete(f.ChallengeID); completeErr == nil {
		out["challenge_completed"] = complete
	}
	return out, nil
}

// submissionSessionKey binds cached state to this project and exact MCP
// configuration. Credentials stay inside the existing client; changing a
// credential is picked up after at most submissionSessionTTL.
func (r *Engine) submissionSessionKey(server string) string {
	version := r.platformVersion(server)
	r.mu.Lock()
	cfg := r.Config.Servers[server]
	root := r.Config.Root
	kind, _ := settings.SplitPlatformKey(server)
	var access any
	if kind == settings.AccessAPI || kind == settings.AccessSDK {
		if resolved, err := r.Config.ResolvePlatform(server); err == nil {
			access = []any{resolved.Kind, resolved.Endpoint, resolved.Python, resolved.Token, version}
		} else {
			access = []any{kind, err.Error()}
		}
	}
	r.mu.Unlock()
	raw, _ := json.Marshal([]any{
		r.P.Info.ID, r.P.Info.Dir, root, server,
		cfg.URL, cfg.Command, cfg.Args, cfg.TokenEnv, access, version,
	})
	sum := sha256.Sum256(raw)
	return r.P.Info.ID + ":" + hex.EncodeToString(sum[:])
}

func (r *Engine) currentSessionFlag(s project.Session, flagID string) (project.Flag, error) {
	var f project.Flag
	var version int
	query := `SELECT f.id,f.session_id,f.challenge_id,f.value,f.status,f.receipt,c.version
 FROM flags f JOIN challenges c ON c.id=f.challenge_id
 JOIN flag_sources fs ON fs.flag_id=f.id AND fs.version=c.version WHERE f.id=?`
	err := r.P.DB.QueryRow(query, flagID).Scan(
		&f.ID, &f.SessionID, &f.ChallengeID, &f.Value, &f.Status, &f.Receipt, &version,
	)
	if err != nil {
		return project.Flag{}, errors.New("当前版本没有该候选")
	}
	if s.Role != "main" {
		if s.ChallengeID != f.ChallengeID || s.Version != version {
			return project.Flag{}, errors.New("该候选不属于当前会话的题目或材料版本")
		}
	}
	return f, nil
}

func challengeVersion(r *Engine, challengeID string) int {
	c, err := r.P.Challenge(challengeID)
	if err != nil {
		return 0
	}
	return c.Version
}

func buildSubmissionArguments(binding submissionBinding, c project.Challenge, flag string) (map[string]any, json.RawMessage, error) {
	raw, err := json.Marshal(binding.Constants)
	if err != nil {
		return nil, nil, errors.New("保存的提交常量无法编码")
	}
	payload, err := decodeObject(string(raw))
	if err != nil {
		return nil, nil, errors.New("保存的提交常量无效")
	}
	if err := setSubmissionPointer(payload, binding.FlagPath, flag); err != nil {
		return nil, nil, fmt.Errorf("flag_path 无效：%w", err)
	}
	if binding.ChallengePath != "" {
		if err := setSubmissionPointer(payload, binding.ChallengePath, c.ExternalID); err != nil {
			return nil, nil, fmt.Errorf("challenge_path 无效：%w", err)
		}
	}
	rawArgs, err := json.Marshal(payload)
	if err != nil {
		return nil, nil, errors.New("提交参数无法编码")
	}
	return payload, rawArgs, nil
}

func setSubmissionPointer(root map[string]any, path string, value any) error {
	tokens, err := pointerTokens(path)
	if err != nil || len(tokens) == 0 {
		return errors.New("必须是 JSON Pointer")
	}
	_, err = setSubmissionValue(root, tokens, value)
	return err
}

func setSubmissionValue(current any, tokens []string, value any) (any, error) {
	if len(tokens) == 0 {
		return value, nil
	}
	token := tokens[0]
	switch container := current.(type) {
	case map[string]any:
		child, exists := container[token]
		if !exists || child == nil {
			child = submissionContainer(tokens[1:])
		}
		updated, err := setSubmissionValue(child, tokens[1:], value)
		if err != nil {
			return nil, err
		}
		container[token] = updated
		return container, nil
	case []any:
		index, err := strconv.Atoi(token)
		if err != nil || index < 0 || index > len(container) {
			return nil, errors.New("数组下标无效")
		}
		if index == len(container) {
			container = append(container, submissionContainer(tokens[1:]))
		}
		if len(tokens) > 1 && container[index] == nil {
			container[index] = submissionContainer(tokens[1:])
		}
		updated, err := setSubmissionValue(container[index], tokens[1:], value)
		if err != nil {
			return nil, err
		}
		container[index] = updated
		return container, nil
	default:
		return nil, errors.New("中间字段不是对象或数组")
	}
}

func submissionContainer(rest []string) any {
	if len(rest) == 0 {
		return any(nil)
	}
	if _, err := strconv.Atoi(rest[0]); err == nil {
		return []any{}
	}
	return map[string]any{}
}

func (b submissionBinding) interpret(data any, isError bool) (string, string) {
	if isError && len(b.DuplicateValues) > 0 {
		if evidence, ok := duplicateErrorEvidence(data, b.DuplicateValues); ok {
			return "DUPLICATE", evidence
		}
	}
	if b.VerdictPath == "" {
		if isError {
			return "ERROR", submissionErrorEvidence(data)
		}
		return "UNKNOWN", ""
	}
	value, err := jsonPointer(data, b.VerdictPath)
	if err != nil {
		if object, ok := data.(map[string]any); ok {
			if nested, ok := object["error"].(map[string]any); ok {
				value, err = jsonPointer(nested, b.VerdictPath)
				data = nested
			}
		}
	}
	if err != nil {
		if isError {
			return "ERROR", submissionErrorEvidence(data)
		}
		return "UNKNOWN", ""
	}
	textValue, ok := scalarText(value)
	if !ok {
		if isError {
			return "ERROR", submissionErrorEvidence(data)
		}
		return "UNKNOWN", ""
	}
	normalized := strings.ToLower(strings.TrimSpace(textValue))
	if containsString(b.AcceptedValues, normalized) {
		return "ACCEPTED", b.VerdictPath + "=" + textValue
	}
	if containsString(b.RejectedValues, normalized) {
		return "REJECTED", b.VerdictPath + "=" + textValue
	}
	if containsString(b.DuplicateValues, normalized) {
		return "DUPLICATE", b.VerdictPath + "=" + textValue
	}
	if isError {
		return "ERROR", b.VerdictPath + "=" + textValue
	}
	return "UNKNOWN", ""
}

// duplicateErrorEvidence recognizes duplicate replies that arrive as a
// structured error (for example HTTP 409 with code=duplicate) instead of a
// boolean verdict field. The binding names the real error token(s); matching
// never guesses from free-form text.
func duplicateErrorEvidence(data any, values []string) (string, bool) {
	object, ok := data.(map[string]any)
	if !ok {
		if text, scalar := scalarText(data); scalar && containsString(values, strings.ToLower(strings.TrimSpace(text))) {
			return text, true
		}
		return "", false
	}
	for _, key := range []string{"code", "error_code", "errorCode", "type", "status", "message", "msg", "detail", "reason", "text", "duplicate", "already_submitted", "alreadySubmitted"} {
		value, exists := object[key]
		if !exists {
			continue
		}
		if flag, ok := value.(bool); ok && !flag {
			continue
		}
		text, ok := scalarText(value)
		if !ok {
			continue
		}
		if containsString(values, strings.ToLower(strings.TrimSpace(text))) ||
			containsString(values, strings.ToLower(strings.TrimSpace(key))) {
			return key + "=" + text, true
		}
	}
	for _, key := range []string{"error", "details", "data"} {
		if nested, ok := object[key].(map[string]any); ok {
			if evidence, matched := duplicateErrorEvidence(nested, values); matched {
				return evidence, true
			}
		}
	}
	return "", false
}

func submissionErrorEvidence(data any) string {
	if object, ok := data.(map[string]any); ok {
		for _, key := range []string{"code", "error_code", "errorCode", "type", "status", "message", "detail", "error"} {
			if value, exists := object[key]; exists {
				if text, ok := scalarText(value); ok {
					return key + "=" + text
				}
			}
		}
	}
	return excerpt(strings.TrimSpace(marshal(data)))
}

func containsString(items []string, want string) bool {
	for _, item := range items {
		if strings.EqualFold(strings.TrimSpace(item), want) {
			return true
		}
	}
	return false
}

func submissionFeedback(data any, text string) string {
	if obj, ok := data.(map[string]any); ok {
		if nested, ok := obj["error"].(map[string]any); ok {
			obj = nested
		}
		for _, key := range []string{"message", "msg", "feedback", "detail", "reason"} {
			if value, ok := obj[key].(string); ok && strings.TrimSpace(value) != "" {
				return excerpt(strings.TrimSpace(value))
			}
		}
	}
	return excerpt(strings.TrimSpace(text))
}

func submissionState(f project.Flag, duplicate bool) map[string]any {
	status := strings.ToUpper(f.Status)
	// A cached ACCEPTED candidate is already solved, so replaying it is a
	// duplicate in the same sense as the platform's duplicate response.
	// Cached REJECTED/RETRYABLE calls are only local cache hits and must not
	// masquerade as platform duplicates.
	reportedDuplicate := duplicate && (status == "ACCEPTED" || status == "DUPLICATE")
	out := map[string]any{
		"flag_id": f.ID, "challenge_id": f.ChallengeID, "status": status,
		"duplicate": reportedDuplicate, "cached": duplicate,
	}
	var receipt contest.Receipt
	if json.Unmarshal([]byte(f.Receipt), &receipt) == nil {
		if receipt.Feedback != "" {
			out["feedback"] = excerpt(receipt.Feedback)
		}
		if receipt.ObservationRef != "" {
			out["observation_ref"] = receipt.ObservationRef
		}
		if receipt.Unresolved != "" {
			out["unresolved"] = receipt.Unresolved
		}
	}
	return out
}

const flagStatusRetryable = "RETRYABLE"

type submissionEnvironment struct {
	Required bool
	Ready    bool
	State    string
	LeaseID  string
}

// submissionEnvironmentStatus derives whether a platform submission needs a
// live automatic-project environment. A stale primary slot is deliberately
// insufficient after a lease has existed: only a current ready request and
// active lease prove that the instance was not stopped.
func (r *Engine) submissionEnvironmentStatus(challengeID string, version int) submissionEnvironment {
	if r == nil || r.P == nil || r.P.Info.Mode != "auto" || challengeID == "" {
		return submissionEnvironment{Ready: true}
	}
	var expected int
	var state, leaseID string
	err := r.P.DB.QueryRow(`SELECT expected,state,lease_id FROM challenge_environment
 WHERE challenge_id=? AND version=?`, challengeID, version).Scan(&expected, &state, &leaseID)
	if errors.Is(err, sql.ErrNoRows) || expected == 0 {
		return submissionEnvironment{Ready: true}
	}
	if err != nil {
		return submissionEnvironment{Required: true, Ready: false, State: "unknown"}
	}
	env := submissionEnvironment{Required: true, State: state, LeaseID: leaseID}
	var active, total int
	if err := r.P.DB.QueryRow(`SELECT
 coalesce(sum(CASE WHEN state='active' THEN 1 ELSE 0 END),0),count(*)
 FROM environment_leases WHERE challenge_id=? AND version=?`, challengeID, version).Scan(&active, &total); err != nil {
		return env
	}
	if state == "ready" && leaseID != "" && active > 0 {
		env.Ready = true
		return env
	}
	// Inline environments registered before managed leases existed have no
	// lease history. Permit them only while their primary slot is ready.
	if total == 0 && state == "ready" {
		var slotReady int
		if err := r.P.DB.QueryRow(`SELECT count(*) FROM environment_slots
 WHERE challenge_id=? AND slot='primary' AND state='ready'`, challengeID).Scan(&slotReady); err == nil && slotReady > 0 {
			env.Ready = true
		}
	}
	return env
}

func submissionEnvironmentRequired(f project.Flag, env submissionEnvironment) map[string]any {
	message := "Auto 题目的平台实例当前未处于可提交状态；未向平台发送 Flag。请先恢复该题容器环境，再使用同一 flag_id 重试。"
	return map[string]any{
		"flag_id": f.ID, "challenge_id": f.ChallengeID,
		"status": "ENVIRONMENT_REQUIRED", "submitted": false,
		"environment_state": env.State, "lease_id": env.LeaseID,
		"message": message,
	}
}

func submissionEnvironmentRetryNote(before, after submissionEnvironment) string {
	return fmt.Sprintf("平台返回否定判定时题目环境不处于 ready/active（提交前：%s，返回后：%s）；这不是可靠的 Flag 否定证据，已保存为可重试候选。恢复运行环境后可按同一 flag_id 重试。",
		submissionEnvironmentLabel(before), submissionEnvironmentLabel(after))
}

func submissionEnvironmentLabel(env submissionEnvironment) string {
	if !env.Required {
		return "no-environment-requirement"
	}
	if env.Ready {
		return "ready/active"
	}
	if env.State == "" {
		return "inactive"
	}
	return env.State
}

func (r *Engine) askMainToBindSubmission(f project.Flag, c project.Challenge, server string) error {
	main, err := r.P.Session(r.P.Info.MainID)
	if err != nil {
		return err
	}
	msg := fmt.Sprintf("[提交接口未绑定] 平台 %s 的题目 external_id=%s 已有候选 flag_id=%s（%s）。请先用 discover_contest 读取该平台工具的真实 description 与 input_schema；确认 flag 提交方法后调用 bind_flag_submission 绑定 method、flag_path、challenge_path 和可确认的判定字段，然后立即用 submit_flag(flag_id=%q) 完成这一次提交。无法确认就不要绑定或猜测。", server, c.ExternalID, f.ID, c.Name, f.ID)
	return r.enqueueResult(main, msg, "bindsubmission:"+f.ID)
}

func (r *Engine) enqueueResult(s project.Session, msg, key string) error {
	_, err := r.enqueue(s, msg, key)
	return err
}
