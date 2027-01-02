package runtime

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/Autumn-27/norma/llm"
	"github.com/Autumn-27/norma/permission"
	"github.com/Autumn-27/norma/tool"
	"github.com/Hylfrd/Crashaholic/internal/contest"
	"github.com/Hylfrd/Crashaholic/internal/project"
)

const (
	maxObservationBytes    = 1 << 20
	maxObservationTotal    = 32 << 20
	maxWebObservationTotal = 64 << 20
	// These bound only the process-local hot cache. Persistent observations are
	// retained by their byte budget, never by an arbitrary row count.
	maxObservationMemoryEntries = 256
	maxObservationMemoryBytes   = 64 << 20
	maxRegistrationSpec         = 16 << 20
	// Keep each model-facing block below Norma's default 30,000-byte cap.
	observationPreviewBytes = 20 << 10
	observationReadBytes    = 24 << 10
	defaultToolOutputLimit  = 30000
)

// observationIndex stores successful JSON results in the project database.
// Refs are bound to one project and one upstream server, and remain readable
// across turns until the bounded history evicts them.
type observationIndex struct {
	p           *project.Project
	server      string
	mu          sync.Mutex
	refs        map[string]observation
	order       []string
	memoryBytes int
}

type observation struct {
	method string
	args   any
	text   string
	data   any
}

func newObservationIndex(p *project.Project, server string) *observationIndex {
	return &observationIndex{p: p, server: server, refs: map[string]observation{}}
}

func observationByteBudget(server string) int {
	if server == "web" {
		return maxWebObservationTotal
	}
	return maxObservationTotal
}

type observedTool struct {
	tool.CoreTool
	index   *observationIndex
	method  string
	observe func(any)
}

func (t *observedTool) Call(ctx context.Context, raw json.RawMessage, tc *tool.ToolContext) (tool.Result, error) {
	result, err := t.CoreTool.Call(ctx, raw, tc)
	if err != nil || result.IsError {
		return result, err
	}
	text := result.Flatten()
	if len(text) > maxObservationBytes {
		return result, nil
	}
	data := observationData(text)
	if t.observe != nil {
		t.observe(data)
	}
	ref := t.index.add(t.method, raw, text, data)
	if ref == "" {
		return result, nil
	}
	wrapped := marshal(map[string]any{"observation_ref": ref, "data": data})
	limit := observationOutputLimit(tc)
	inline := min(pageContentBytes, limit-512)
	if inline < 512 {
		inline = limit
	}
	if len(wrapped) <= inline {
		return tool.Text(wrapped), nil
	}
	previewLimit := observationPreviewBytes
	if budget := limit - 2048; budget < previewLimit {
		previewLimit = budget
	}
	if previewLimit < 64 {
		previewLimit = 64
	}
	preview := prefixUTF8(text, previewLimit)
	meta := marshal(map[string]any{
		"observation_ref": ref,
		"truncated":       len(preview) < len(text),
		"bytes":           len(text),
		"lines":           strings.Count(text, "\n") + 1,
		"preview_bytes":   len(preview),
		"read_tool":       "read_observation",
		"hint":            "完整返回未放入上下文；调用 read_observation 并按 next_byte_offset 分页读取，不要重复调用平台。",
	})
	return tool.Result{Content: []llm.ContentBlock{llm.TextBlock(meta), llm.TextBlock(preview)}}, nil
}

func observationOutputLimit(tc *tool.ToolContext) int {
	if tc != nil && tc.MaxOutputChars > 0 {
		return tc.MaxOutputChars
	}
	return defaultToolOutputLimit
}

func prefixUTF8(s string, n int) string {
	if n <= 0 {
		return ""
	}
	if n >= len(s) {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

func observationTextPage(s string, start, limit int) (string, int, int, error) {
	if start < 0 || start > len(s) {
		return "", 0, 0, errors.New("observation byte_offset 超出范围")
	}
	if limit <= 0 {
		return "", 0, 0, errors.New("observation limit 必须为正数")
	}
	if start == len(s) {
		return "", start, start, nil
	}
	// Models frequently derive the next offset arithmetically or from a
	// truncated prompt. Align down to the containing rune instead of failing a
	// read that can be served unambiguously.
	effective := start
	for effective > 0 && !utf8.RuneStart(s[effective]) {
		effective--
	}
	end := effective + limit
	if end > len(s) {
		end = len(s)
	} else {
		for end > effective && !utf8.RuneStart(s[end]) {
			end--
		}
	}
	// A tiny caller-supplied limit must still make progress by one full rune.
	if end == effective && end < len(s) {
		end++
		for end < len(s) && !utf8.RuneStart(s[end]) {
			end++
		}
	}
	return s[effective:end], effective, end, nil
}

func observationReadTool(server string, index *observationIndex) tool.CoreTool {
	return storedObservationReadTool("read_observation", "observation_ref", server, index,
		"当前项目与当前平台保存的成功操作返回中的 observation_ref；同一题跨轮可继续使用。",
		"分页读取当前项目、当前平台保存的某次成功操作返回原文，不重新调用平台；同一题跨轮仍可读取，过期清理后需重新调用平台。第一个文本块是 JSON 元数据（含 observation_ref、byte_offset、total_bytes、truncated、next_byte_offset），第二个文本块是原始文本片段；用 next_byte_offset 续读。")
}

func storedObservationReadTool(name, refField, server string, index *observationIndex, refDescription, description string) tool.CoreTool {
	params := []field{
		{name: refField, description: refDescription},
		{name: "byte_offset", optional: true, min: 0, max: 1<<53 - 1, description: "原始返回文本的 UTF-8 字节偏移，默认 0；续读传 next_byte_offset。若落在字符中间会向下对齐并在元数据标明实际偏移。"},
	}
	return tool.Build(tool.Spec{
		Name:        name,
		Description: description,
		Schema:      schemaFor(params),
		ReadOnly:    func(json.RawMessage) bool { return true },
		Concurrent:  func(json.RawMessage) bool { return true },
		Permissions: func(context.Context, json.RawMessage, permission.Context) permission.Decision {
			return permission.Allowed()
		},
		Run: func(ctx context.Context, raw json.RawMessage, tc *tool.ToolContext) (tool.Result, error) {
			if err := ctx.Err(); err != nil {
				return tool.Result{}, err
			}
			a, err := decodeArgs(raw, params)
			if err != nil {
				return tool.Errorf("invalid arguments: " + err.Error()), nil
			}
			item, ok := index.get(a[refField])
			if !ok || index.server != server {
				return tool.Errorf(refField + " 不属于当前项目保存的返回，或已被清理"), nil
			}
			start, err := pageNumber(a, "byte_offset", 0, 0, int64(len(item.text)))
			if err != nil {
				return tool.Errorf(err.Error()), nil
			}
			limit := observationReadBytes
			if budget := observationOutputLimit(tc) - 1024; budget < limit {
				limit = budget
			}
			if limit < 256 {
				limit = 256
			}
			page, effective, end, err := observationTextPage(item.text, int(start), limit)
			if err != nil {
				return tool.Errorf(err.Error()), nil
			}
			meta := map[string]any{
				refField:      a[refField],
				"byte_offset": effective,
				"total_bytes": len(item.text),
				"truncated":   end < len(item.text),
			}
			if effective != int(start) {
				meta["requested_byte_offset"] = int(start)
				meta["offset_aligned_to_utf8"] = true
			}
			if end < len(item.text) {
				meta["next_byte_offset"] = end
			}
			blocks := []llm.ContentBlock{llm.TextBlock(marshal(meta))}
			if page != "" {
				blocks = append(blocks, llm.TextBlock(page))
			}
			return tool.Result{Content: blocks}, nil
		},
	})
}

func (i *observationIndex) add(method string, raw json.RawMessage, text string, data any) string {
	// Two distinct calls may have identical arguments and identical replies.
	// Only cached web searches use content-derived references.
	ref := rand.Text()[:24]
	if i.server == "web" {
		sum := sha256.Sum256([]byte(marshal([]any{i.server, method, raw, text})))
		ref = fmt.Sprintf("%x", sum[:12])
	}
	item := observation{method: method, args: observationData(string(raw)), text: text, data: data}
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.refs == nil {
		i.refs = map[string]observation{}
	}
	if _, exists := i.refs[ref]; !exists && i.p != nil && !i.persist(ref, method, string(raw), text) {
		return ""
	}
	i.cacheLocked(ref, item)
	return ref
}

func (i *observationIndex) cacheLocked(ref string, item observation) {
	if _, exists := i.refs[ref]; exists {
		return
	}
	size := len(item.text)
	// The hot cache is only an optimization; SQLite is the durable source.
	// Bound it independently so a long turn cannot accumulate unbounded bytes.
	if size > maxObservationMemoryBytes {
		return
	}
	for len(i.order) > 0 && (len(i.order) >= maxObservationMemoryEntries || i.memoryBytes+size > maxObservationMemoryBytes) {
		old := i.order[0]
		i.order = i.order[1:]
		if previous, ok := i.refs[old]; ok {
			i.memoryBytes -= len(previous.text)
			delete(i.refs, old)
		}
	}
	i.refs[ref] = item
	i.order = append(i.order, ref)
	i.memoryBytes += size
}

func (i *observationIndex) get(ref string) (observation, bool) {
	i.mu.Lock()
	defer i.mu.Unlock()
	item, ok := i.refs[ref]
	if ok || i.p == nil || len(ref) != 24 {
		return item, ok
	}
	var method, rawArgs, text string
	if err := i.p.DB.QueryRow("SELECT method,args,text FROM observations WHERE ref=? AND server=?", ref, i.server).Scan(&method, &rawArgs, &text); err != nil {
		return observation{}, false
	}
	item = observation{method: method, args: observationData(rawArgs), text: text, data: observationData(text)}
	i.cacheLocked(ref, item)
	return item, true
}

func observationData(text string) any {
	decoder := json.NewDecoder(strings.NewReader(text))
	decoder.UseNumber()
	var parsed any
	if decoder.Decode(&parsed) == nil {
		return parsed
	}
	return text
}

// persist keeps the full original text within a bounded project-local cache.
// The transaction evicts only by byte budget; popular smaller responses must
// not disappear merely because the server produced many distinct observations.
func (i *observationIndex) persist(ref, method, rawArgs, text string) bool {
	tx, err := i.p.DB.Begin()
	if err != nil {
		return false
	}
	defer tx.Rollback()
	now := time.Now().UnixMilli()
	if _, err = tx.Exec(`INSERT INTO observations(ref,server,method,args,text,bytes,created_ms)
 VALUES(?,?,?,?,?,?,?) ON CONFLICT(ref) DO NOTHING`, ref, i.server, method, rawArgs, text, len(text), now); err != nil {
		return false
	}
	rows, err := tx.Query("SELECT ref,bytes FROM observations WHERE server=? ORDER BY created_ms DESC,rowid DESC", i.server)
	if err != nil {
		return false
	}
	var evict []string
	bytes := 0
	budget := observationByteBudget(i.server)
	for rows.Next() {
		var current string
		var size int
		if err = rows.Scan(&current, &size); err != nil {
			rows.Close()
			return false
		}
		if bytes+size > budget {
			evict = append(evict, current)
			continue
		}
		bytes += size
	}
	if err = errors.Join(rows.Err(), rows.Close()); err != nil {
		return false
	}
	for _, old := range evict {
		if _, err = tx.Exec("DELETE FROM observations WHERE ref=? AND server=?", old, i.server); err != nil {
			return false
		}
	}
	return tx.Commit() == nil
}

func collectScalars(value any, out map[string]bool) {
	switch v := value.(type) {
	case map[string]any:
		for _, item := range v {
			collectScalars(item, out)
		}
	case []any:
		for _, item := range v {
			collectScalars(item, out)
		}
	case string:
		out[v] = true
	case json.Number:
		out[v.String()] = true
	case bool:
		out[strconv.FormatBool(v)] = true
	case nil:
		out["null"] = true
	}
}

type pointerRef struct {
	ObservationRef string `json:"observation_ref,omitempty"`
	From           string `json:"from"`
}

// textSource accepts an exact JSON pointer or, for fields where a local label
// is meaningful, a literal string. Core problem content requires From.
type textSource struct {
	observationRef string
	from           string
	literal        string
	isFrom         bool
}

func (s *textSource) UnmarshalJSON(raw []byte) error {
	var literal string
	if json.Unmarshal(raw, &literal) == nil {
		s.literal = literal
		return nil
	}
	var ref struct {
		ObservationRef string  `json:"observation_ref,omitempty"`
		From           *string `json:"from"`
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&ref); err != nil || ref.From == nil {
		return errors.New("字段须为字符串或 {\"from\":\"/json/pointer\"}")
	}
	s.observationRef, s.from, s.isFrom = ref.ObservationRef, *ref.From, true
	return nil
}

func (s textSource) text(index *observationIndex, defaultRef string, requiredFrom bool, label string) (string, error) {
	if requiredFrom && !s.isFrom {
		return "", fmt.Errorf("%s 必须引用 observation 中的原文", label)
	}
	if !s.isFrom {
		return s.literal, nil
	}
	value, err := index.pointer(defaultRef, pointerRef{ObservationRef: s.observationRef, From: s.from})
	if err != nil {
		return "", fmt.Errorf("%s: %w", label, err)
	}
	switch v := value.(type) {
	case string:
		return v, nil
	case json.Number:
		return v.String(), nil
	default:
		return "", fmt.Errorf("%s 指向的不是文本或数字", label)
	}
}

func (i *observationIndex) pointer(defaultRef string, ref pointerRef) (any, error) {
	chosen := ref.ObservationRef
	if chosen == "" {
		chosen = defaultRef
	}
	item, ok := i.get(chosen)
	if !ok {
		return nil, errors.New("引用的 observation_ref 不属于当前项目平台保存的返回，或已被清理")
	}
	return jsonPointer(item.data, ref.From)
}

type registrationSpec struct {
	ExternalID  textSource           `json:"external_id"`
	Name        textSource           `json:"name"`
	Category    *textSource          `json:"category,omitempty"`
	Difficulty  *textSource          `json:"difficulty,omitempty"`
	Description textSource           `json:"description"`
	Environment *pointerRef          `json:"environment,omitempty"`
	Hints       []textSource         `json:"hints,omitempty"`
	Attachments []registeredFileSpec `json:"attachments,omitempty"`
}

type registeredFileSpec struct {
	Name   textSource  `json:"name"`
	URL    *pointerRef `json:"url,omitempty"`
	Base64 *pointerRef `json:"base64,omitempty"`
	Text   *pointerRef `json:"text,omitempty"`
}

func jsonPointer(root any, pointer string) (any, error) {
	if len(pointer) > 1024 {
		return nil, errors.New("JSON pointer 过长")
	}
	if pointer == "" {
		return root, nil
	}
	if !strings.HasPrefix(pointer, "/") {
		return nil, errors.New("JSON pointer 必须以 / 开头")
	}
	current := root
	for _, raw := range strings.Split(pointer[1:], "/") {
		var token strings.Builder
		for i := 0; i < len(raw); i++ {
			if raw[i] != '~' {
				token.WriteByte(raw[i])
				continue
			}
			if i+1 >= len(raw) || raw[i+1] != '0' && raw[i+1] != '1' {
				return nil, errors.New("JSON pointer 转义无效")
			}
			if raw[i+1] == '0' {
				token.WriteByte('~')
			} else {
				token.WriteByte('/')
			}
			i++
		}
		switch value := current.(type) {
		case map[string]any:
			next, ok := value[token.String()]
			if !ok {
				return nil, fmt.Errorf("JSON pointer 不存在：%s", pointer)
			}
			current = next
		case []any:
			index, err := strconv.Atoi(token.String())
			if err != nil || index < 0 || index >= len(value) || token.String() != strconv.Itoa(index) {
				return nil, fmt.Errorf("JSON pointer 数组位置无效：%s", pointer)
			}
			current = value[index]
		default:
			return nil, fmt.Errorf("JSON pointer 不存在：%s", pointer)
		}
	}
	return current, nil
}

func observationPointerSchema(description string) map[string]any {
	return map[string]any{
		"type":                 "object",
		"additionalProperties": false,
		"required":             []any{"from"},
		"description":          description,
		"properties": map[string]any{
			"from":            map[string]any{"type": "string", "description": "相对对应 observation data 的 RFC 6901 JSON Pointer；根用空字符串。"},
			"observation_ref": map[string]any{"type": "string", "description": "可选；改引当前项目平台另一次返回的 observation_ref，省略则用顶层 observation_ref。"},
		},
	}
}

func challengeRegistrationSchema() map[string]any {
	text := observationPointerSchema("引用返回中已有的完整原文；不要转述。")
	identity := map[string]any{
		"description": "直接写已经核对的稳定题号/名称，或引用 observation 原文。优先使用已经读取出的字面值，避免手工推算数组下标。",
		"oneOf": []any{
			map[string]any{"type": "string"},
			observationPointerSchema("引用返回中的题号/名称原文。"),
		},
	}
	attachment := map[string]any{
		"type":                 "object",
		"additionalProperties": false,
		"required":             []any{"name"},
		"properties": map[string]any{
			"name":   map[string]any{"type": "string", "description": "直接写本地安全文件名字符串，不要写成 {from:...}；例如 sample.zip。"},
			"url":    observationPointerSchema("返回中的 HTTP(S) 下载地址。"),
			"base64": observationPointerSchema("返回中的 base64 内容。"),
			"text":   observationPointerSchema("返回中的文本内容。"),
		},
	}
	return map[string]any{
		"type":                 "object",
		"additionalProperties": false,
		"required":             []any{"observation_ref", "spec"},
		"properties": map[string]any{
			"observation_ref": map[string]any{"type": "string", "description": "当前项目平台成功操作返回中的 observation_ref；同题跨轮可用。"},
			"spec": map[string]any{
				"type":                 "object",
				"additionalProperties": false,
				"required":             []any{"external_id", "name", "description"},
				"properties": map[string]any{
					"external_id": identity,
					"name":        identity,
					"description": text,
					"category": map[string]any{
						"description": "平台分类原文，或引用返回。",
						"oneOf":       []any{map[string]any{"type": "string"}, observationPointerSchema("返回中的分类。")},
					},
					"difficulty": map[string]any{
						"description": "可选难度提示（例如 easy、medium、hard），用于自动项目按简单题优先分配容器环境；也支持引用返回。",
						"oneOf":       []any{map[string]any{"type": "string"}, observationPointerSchema("返回中的难度。")},
					},
					"environment": observationPointerSchema("启动实例或读取环境后，从含地址/连接信息的返回指向 JSON 对象。可先省略环境登记可读题面/附件，自动项目由 Triage 静态确认后 request_environment 排队，收到环境调度租约再启动并补登记。"),
					"hints":       map[string]any{"type": "array", "items": observationPointerSchema("返回中的一条公开提示。")},
					"attachments": map[string]any{"type": "array", "items": attachment},
				},
			},
		},
	}
}

func (r *Engine) registrationTools(server string, index *observationIndex, canRegister, canMutate bool, discovery contest.Discovery) []tool.CoreTool {
	return r.registrationToolsForTurn(server, index, canRegister, canMutate, discovery, "")
}

func (r *Engine) registrationToolsForTurn(server string, index *observationIndex, canRegister, canMutate bool, discovery contest.Discovery, turnKey string) []tool.CoreTool {
	var out []tool.CoreTool
	if canRegister {
		out = append(out, tool.Build(tool.Spec{
			Name:        "challenge_from_observation",
			Description: "把当前项目平台已保存的操作返回中的一道题显式登记为项目 Challenge。external_id/name 可直接写已经核对出的字面值，避免猜数组下标；description、附件或环境仍应引用 observation 原文，from 相对 observation 的 data。附件签名或环境地址来自另一次调用时，在该 from 对象里填 observation_ref；环境内嵌的 unique_code/external_id/slug 必须与本题一致。附件 URL 会进入持久化后台流式下载/Range 续传，立即返回 downloading 与 material_batch_id；本轮应汇报下载中并结束，不占用回合等待。自动项目应尽早登记已可读取的题面/附件（environment 可先省略，difficulty 可填 easy/medium/hard），容器需求由 Triage 调用 request_environment 进入宿主环境请求队列，Main 再按 container_board 分配；只有题面本身必须先启动环境才能读取时才先启动再登记。再次用同一 external_id 登记时，只有不可变原件变化才生成材料新版本；environment 只更新 primary 环境槽位。成功后复用现有 Triage；不要用 conversation_create 转述平台题。",
			Schema:      challengeRegistrationSchema(),
			Permissions: func(context.Context, json.RawMessage, permission.Context) permission.Decision {
				return permission.Allowed()
			},
			Run: func(ctx context.Context, raw json.RawMessage, _ *tool.ToolContext) (tool.Result, error) {
				if len(raw) > maxRegistrationSpec {
					return tool.Errorf("登记参数过大"), nil
				}
				var request struct {
					ObservationRef string           `json:"observation_ref"`
					Spec           registrationSpec `json:"spec"`
				}
				decoder := json.NewDecoder(bytes.NewReader(raw))
				decoder.UseNumber()
				decoder.DisallowUnknownFields()
				if err := decoder.Decode(&request); err != nil {
					return tool.Errorf("登记参数无效：" + err.Error()), nil
				}
				if err := decoder.Decode(new(any)); err != io.EOF {
					return tool.Errorf("登记参数包含多余内容"), nil
				}
				out, err := r.challengeFromObservationForTurn(ctx, server, index, request.ObservationRef, request.Spec, turnKey)
				if err != nil {
					return tool.Errorf(err.Error()), nil
				}
				return tool.Text(marshal(out)), nil
			},
		}))
	}
	// Main may need to inspect an old submission or challenge response in a
	// later notification turn, so the read tool is not limited to direct turns.
	out = append(out, observationReadTool(server, index))
	if len(discovery.Tools) > 0 {
		out = append(out, r.bindEventSourceTool(server, discovery))
		out = append(out, r.bindSubmissionTool(server, discovery))
		if r.autonomousHints() {
			out = append(out, r.bindHintTool(server, discovery))
		}
	}
	if canMutate {
		out = append(out, spec("record_submission_observation",
			"核对当前项目保存的提交 observation 并登记唯一的 flag_id。必须匹配平台、候选和已绑定的字段，跨轮仍可用。accepted/rejected 必须给出返回中完整的 evidence 原文（完整字符串字段或完整返回，不是子串）；无法判定用 unknown。",
			[]field{
				{name: "observation_ref"}, {name: "flag_id"},
				choice("status", "accepted", "rejected", "unknown"),
				{name: "evidence", optional: true},
			}, func(a args) (any, error) {
				return r.recordSubmissionObservation(server, index, a)
			}))
	}
	return out
}

func (r *Engine) challengeFromObservation(ctx context.Context, server string, index *observationIndex, observationRef string, spec registrationSpec) (any, error) {
	return r.challengeFromObservationForTurn(ctx, server, index, observationRef, spec, "")
}

func (r *Engine) challengeFromObservationForTurn(ctx context.Context, server string, index *observationIndex, observationRef string, spec registrationSpec, turnKey string) (any, error) {
	if _, ok := index.get(observationRef); !ok || index.server != server {
		return nil, errors.New("observation_ref 不属于当前项目平台保存的返回，或已被清理")
	}
	externalID, err := spec.ExternalID.text(index, observationRef, false, "external_id")
	if err != nil {
		return nil, err
	}
	externalID = strings.TrimSpace(externalID)
	if externalID == "" || len(externalID) > 256 || strings.ContainsAny(externalID, "\r\n\t/?#=\\") {
		return nil, errors.New("external_id 为空或包含不安全字符")
	}
	name, err := spec.Name.text(index, observationRef, false, "name")
	if err != nil {
		return nil, err
	}
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 512 || strings.ContainsAny(name, "\r\n\x00") {
		return nil, errors.New("name 为空、过长或包含控制字符")
	}
	description, err := spec.Description.text(index, observationRef, true, "description")
	if err != nil {
		return nil, err
	}
	if len(description) > 4<<20 {
		return nil, errors.New("题面超过 4 MiB")
	}
	category := ""
	if spec.Category != nil {
		category, err = spec.Category.text(index, observationRef, false, "category")
		if err != nil {
			return nil, err
		}
		category = strings.TrimSpace(category)
		if len(category) > 128 || strings.ContainsAny(category, "\r\n\x00") {
			return nil, errors.New("category 无效")
		}
	}
	difficulty := ""
	if spec.Difficulty != nil {
		difficulty, err = spec.Difficulty.text(index, observationRef, false, "difficulty")
		if err != nil {
			return nil, err
		}
		difficulty = strings.TrimSpace(difficulty)
		if len(difficulty) > 64 || strings.ContainsAny(difficulty, "\r\n\x00") {
			return nil, errors.New("difficulty 无效")
		}
	}
	var environment json.RawMessage
	if spec.Environment != nil {
		value, err := index.pointer(observationRef, *spec.Environment)
		if err != nil {
			return nil, fmt.Errorf("environment: %w", err)
		}
		if value != nil {
			obj, ok := value.(map[string]any)
			if !ok {
				return nil, errors.New("environment 必须指向 JSON 对象")
			}
			environment, err = json.Marshal(obj)
			if err != nil || len(environment) > 128<<10 {
				return nil, errors.New("environment 过大或无法编码")
			}
			if err := validateEnvironmentIdentity(externalID, environment); err != nil {
				return nil, err
			}
		}
	}
	hints := make([]string, 0, len(spec.Hints))
	for i, hint := range spec.Hints {
		text, err := hint.text(index, observationRef, true, fmt.Sprintf("hints[%d]", i))
		if err != nil {
			return nil, err
		}
		if len(text) > 1<<20 {
			return nil, errors.New("单条提示超过 1 MiB")
		}
		hints = append(hints, text)
	}
	files := map[string][]byte{}
	seenFiles := map[string]bool{}
	manifest := contest.Manifest{Known: true, Files: []contest.FileState{}}
	var batchFiles []materialInputFile
	hasDownload := false
	for i, file := range spec.Attachments {
		if file.Name.isFrom {
			return nil, fmt.Errorf("attachments[%d].name 请直接写本地文件名", i)
		}
		filename := strings.TrimSpace(file.Name.literal)
		if !validRegisteredFileName(filename) {
			return nil, fmt.Errorf("attachments[%d].name 不是安全的本地文件名", i)
		}
		key := strings.ToLower(filename)
		if seenFiles[key] {
			return nil, fmt.Errorf("附件名称重复：%s", filename)
		}
		seenFiles[key] = true
		count := 0
		if file.URL != nil {
			count++
		}
		if file.Base64 != nil {
			count++
		}
		if file.Text != nil {
			count++
		}
		if count != 1 {
			return nil, fmt.Errorf("attachments[%d] 必须在 url、base64、text 中选择一项", i)
		}
		var content []byte
		var rawURL string
		switch {
		case file.URL != nil:
			value, err := index.pointer(observationRef, *file.URL)
			if err != nil {
				return nil, fmt.Errorf("attachments[%d].url: %w", i, err)
			}
			text, ok := value.(string)
			if !ok || strings.TrimSpace(text) == "" {
				return nil, fmt.Errorf("attachments[%d].url 不是文本", i)
			}
			rawURL = strings.TrimSpace(text)
		case file.Base64 != nil:
			value, err := index.pointer(observationRef, *file.Base64)
			if err != nil {
				return nil, fmt.Errorf("attachments[%d].base64: %w", i, err)
			}
			encoded, ok := value.(string)
			if !ok {
				return nil, fmt.Errorf("attachments[%d].base64 不是文本", i)
			}
			content, err = base64.StdEncoding.DecodeString(encoded)
			if err != nil {
				return nil, fmt.Errorf("attachments[%d].base64 无效", i)
			}
		default:
			value, err := index.pointer(observationRef, *file.Text)
			if err != nil {
				return nil, fmt.Errorf("attachments[%d].text: %w", i, err)
			}
			text, ok := value.(string)
			if !ok {
				return nil, fmt.Errorf("attachments[%d].text 不是文本", i)
			}
			content = []byte(text)
		}
		if file.URL == nil && len(content) == 0 {
			return nil, fmt.Errorf("附件 %s 为空", filename)
		}
		item := materialInputFile{Name: filename, URL: strings.TrimSpace(rawURL), Data: content}
		if file.URL == nil {
			item.Image = strings.HasPrefix(http.DetectContentType(content), "image/")
			sum := sha256.Sum256(content)
			item.Size = int64(len(content))
			item.SHA256 = fmt.Sprintf("%x", sum[:])
		} else {
			hasDownload = true
		}
		batchFiles = append(batchFiles, item)
		if file.URL == nil && !hasDownload {
			files[filename] = content
			manifest.Files = append(manifest.Files, contest.FileState{
				Name: filename, State: "verified", Bytes: int64(len(content)), Digest: item.SHA256,
			})
		}
	}
	if strings.TrimSpace(description) == "" && len(batchFiles) == 0 && len(files) == 0 && len(environment) == 0 {
		return nil, errors.New("观测中未登记题面、附件或环境")
	}
	if ctx.Err() != nil || !r.live(server) {
		return nil, errors.New("项目已暂停或来源已变更")
	}
	if strings.HasPrefix(turnKey, "auto:") {
		if gate := r.admissionGate(); gate != nil {
			if err := gate.AllowAutoAdmission(server, externalID, turnKey); err != nil {
				return nil, err
			}
		}
	}
	if hasDownload {
		// Build the synchronous manifest only after all background downloads
		// have produced exact sizes and SHA-256 values.
		batchID, err := r.queueMaterialBatch(materialBatchPayload{
			Server: server, ExternalID: externalID, Name: name, Category: category,
			Difficulty: difficulty, Description: description, Environment: environment, Hints: hints,
		}, batchFiles)
		if err != nil {
			return nil, err
		}
		return importResult{
			State: "downloading", ExternalID: externalID, Name: name,
			Attachments: len(batchFiles), Hints: len(hints), MaterialBatch: batchID,
		}, nil
	}
	rawManifest, err := json.Marshal(manifest)
	if err != nil {
		return nil, err
	}
	ch, changed, err := r.Import(project.Input{
		Manifest: rawManifest, Environment: environment, Source: server,
		ExternalID: externalID, Name: name, Category: category, Description: description,
		Attachments: files, Hints: hints,
	})
	if err != nil {
		return nil, err
	}
	if difficulty != "" {
		if err := r.setChallengeDifficulty(ch.ID, difficulty); err != nil {
			return nil, err
		}
	}
	state := "unchanged"
	if changed {
		state = "queued"
	}
	return importResult{
		State: state, ExternalID: externalID, LocalID: ch.ID, Name: ch.Name,
		Changed: changed, Attachments: len(files), Hints: len(hints),
	}, nil
}

func (r *Engine) recordSubmissionObservation(server string, index *observationIndex, a args) (any, error) {
	item, ok := index.get(a["observation_ref"])
	if !ok || index.server != server {
		return nil, errors.New("observation_ref 不属于当前项目平台保存的返回，或已被清理")
	}
	var f project.Flag
	var source, external string
	if err := r.P.DB.QueryRow(`SELECT f.id,f.session_id,f.challenge_id,f.value,f.status,f.receipt,c.source,c.external_id
 FROM flags f JOIN challenges c ON c.id=f.challenge_id WHERE f.id=?`, a["flag_id"]).Scan(
		&f.ID, &f.SessionID, &f.ChallengeID, &f.Value, &f.Status, &f.Receipt, &source, &external,
	); err != nil {
		return nil, errors.New("候选不存在")
	}
	if source != server || external == "" {
		return nil, errors.New("该候选不属于当前平台的已登记题目")
	}
	binding, bound, err := r.submissionBinding(server)
	if err != nil {
		return nil, err
	}
	if bound {
		if item.method != binding.Method {
			return nil, errors.New("该回执不属于已绑定的提交方法")
		}
		for path, want := range map[string]string{binding.FlagPath: f.Value, binding.ChallengePath: external} {
			if path != "" {
				v, err := jsonPointer(item.args, path)
				if text, ok := scalarText(v); err != nil || !ok || text != want {
					return nil, errors.New("调用参数与已绑定的候选或题号不匹配")
				}
			}
		}
	}
	status := strings.ToUpper(a["status"])
	evidence := strings.TrimSpace(a["evidence"])
	feedback := evidence
	unresolved := ""
	if status == "ACCEPTED" || status == "REJECTED" {
		if !quotedFeedback(item.text, evidence) {
			return nil, errors.New("请引用该次返回中完整的判定原文")
		}
	} else if status == "UNKNOWN" {
		if evidence != "" && !quotedFeedback(item.text, evidence) {
			return nil, errors.New("unknown 的 evidence 不是该次返回中的完整文本")
		}
		if evidence == "" {
			if len(item.text) <= 4096 {
				feedback = item.text
			} else {
				unresolved = "回执过长，后续读取明确原文后再登记判定"
			}
		}
	} else {
		return nil, errors.New("status 必须是 accepted、rejected 或 unknown")
	}
	receipt := contest.Receipt{
		Status: strings.ToLower(status), Feedback: feedback, Evidence: evidence, Unresolved: unresolved,
		ObservationRef: a["observation_ref"],
	}
	if status != "UNKNOWN" {
		receipt.ReviewedBy = "main"
	}
	values := map[string]bool{}
	collectScalars(item.args, values)
	if err := r.recordReceipt(f.ID, status, marshal(receipt), receipt.ObservationRef, values); err != nil {
		return nil, err
	}
	data, _ := item.data.(map[string]any)
	if err := r.applySubmissionProgress(f, status, data); err != nil {
		return nil, err
	}
	pulse(r.network)
	return map[string]string{
		"flag_id": f.ID, "status": status, "observation_ref": a["observation_ref"],
	}, nil
}

func validRegisteredFileName(name string) bool {
	if name == "" || len(name) > 240 || strings.TrimRight(name, ". ") != name || name == "." || name == ".." {
		return false
	}
	if strings.ContainsAny(name, "<>:\"/\\|?*") {
		return false
	}
	for _, r := range name {
		if r < 32 || r == 127 {
			return false
		}
	}
	return true
}

// Compact result shape used by challenge registration and public activity.
type importResult struct {
	State         string `json:"state"`
	ExternalID    string `json:"external_id"`
	LocalID       string `json:"challenge_id,omitempty"`
	Name          string `json:"name,omitempty"`
	Changed       bool   `json:"changed"`
	Attachments   int    `json:"attachments"`
	Hints         int    `json:"hints"`
	MaterialBatch string `json:"material_batch_id,omitempty"`
	Error         string `json:"error,omitempty"`
}
