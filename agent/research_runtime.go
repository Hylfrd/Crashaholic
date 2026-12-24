package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/Autumn-27/norma/agentcore"
	"github.com/Autumn-27/norma/harness"
	"github.com/Autumn-27/norma/llm"
	actool "github.com/Autumn-27/norma/tool"
)

type researchOptimizationKey struct{}
type researchGuideKey struct{}

// WithResearchOptimization provides an explicit, per-run switch. Without an
// override, the research runtime remains enabled only for recognized Flash
// models; CTF conversations opt in regardless of their provider.
func WithResearchOptimization(ctx context.Context, enabled bool) context.Context {
	return context.WithValue(ctx, researchOptimizationKey{}, enabled)
}

func withoutResearchGuide(ctx context.Context) context.Context {
	return context.WithValue(ctx, researchGuideKey{}, false)
}

const researchRuntimePrompt = `研究记录：把已验证事实、假设和反证分开。阶段变化时用 research_record 保存关键依据、适用条件和下一步；只改计划就只更新 next_steps。用 research_recall 核对已有记录，不要复制整段工具输出。
工具返回的 t… 是观察编号，记录时填 entry.evidence_ids；r… 是研究记录编号，用于 depends_on 或 supersedes。两者都不能代替业务编号。观察已保存不等于结论成立。
重复失败时先核对条件是否变化。只有新证据表明环境已变，才用 decision 记录依据并重试。已有结果不明的外部操作不能原样重放。`

type researchAttempt struct {
	failures, repeats    int
	resultHash, evidence string
}

type researchRuntime struct {
	memory          *ResearchMemory
	base            harness.HookRunner
	mu              sync.Mutex
	attempts        map[string]*researchAttempt
	wrapped         map[string]bool
	usedDecisions   map[string]bool
	observations    int
	checkpoint      bool
	stopChecked     bool
	researchTask    bool
	recent          []researchProgressObservation
	stageSteps      int
	lastReview      int
	supervisor      *ctfResearchRun
	sinceCheckpoint int
}

// Method-card selection is intentionally narrow. Evidence collection and
// failure recovery are broader and must not require an exact card keyword.
func researchRelevant(task, guidance string) bool {
	if guidance != "" {
		return true
	}
	query := strings.ToLower(task)
	for _, word := range []string{"证据", "审计", "漏洞", "渗透", "故障", "复现", "恢复", "安全测试", "安全检查", "evidence", "audit", "pentest", "ctf", "security test", "vulnerability", "recovery"} {
		if strings.Contains(query, word) {
			return true
		}
	}
	return false
}

// AttachResearchRuntime is shared by production runners and the benchmark.
// It adds no tool beyond the caller's existing permissions, except the bounded
// local research record/recall/guide tools.
func AttachResearchRuntime(ctx context.Context, opts *agentcore.Options, model, root, task string) error {
	forced, overridden := ctx.Value(researchOptimizationKey{}).(bool)
	guideEnabled, guideConfigured := ctx.Value(researchGuideKey{}).(bool)
	if !guideConfigured {
		guideEnabled = true
	}
	if overridden && !forced {
		return nil
	}
	if source, ok := opts.Provider.(interface{ ResearchModel() string }); ok {
		model = source.ResearchModel()
	}
	if !forced && !IsDeepSeekFlash(model) {
		return nil
	}
	memory, err := NewResearchMemory(root)
	if err != nil {
		// Preserve damaged evidence instead of overwriting it or turning an
		// optional enhancement into a hard dependency for ordinary conversation.
		opts.SystemPrompt = append(opts.SystemPrompt, "研究记录暂不可读，本轮不启用研究增强，也不覆盖原文件："+err.Error()+"。仍可使用原有工具完成用户请求；不要声称已恢复或保存研究检查点。")
		return nil
	}
	visible := append(append([]actool.CoreTool{}, opts.Tools...), memory.Tools(false)...)
	guidance := ""
	if guideEnabled {
		guidance = ResearchGuidance(task, visible)
	}
	relevant := forced || researchRelevant(task, guidance)
	if !relevant {
		if state, _ := memory.Snapshot(); state.Revision == 0 {
			return nil // No research task or prior research state: keep ordinary chat lean.
		}
	}
	rt := &researchRuntime{memory: memory, base: opts.Hooks, attempts: map[string]*researchAttempt{}, wrapped: map[string]bool{}, usedDecisions: map[string]bool{}}
	opts.Tools = visible
	if relevant {
		opts.Tools = append(opts.Tools, researchExperimentTool(memory))
	}
	if guideEnabled {
		opts.Tools = append(opts.Tools, ResearchGuideTool(opts.Tools))
	}
	rt.researchTask = relevant
	for i, t := range opts.Tools {
		if strings.HasPrefix(t.Name(), "research_") || catalogOperation(t.Name()) {
			continue
		}
		rt.wrapped[t.Name()] = true
		opts.Tools[i] = &researchObservedTool{CoreTool: t, runtime: rt}
	}
	opts.SystemPrompt = append(opts.SystemPrompt, researchRuntimePrompt, guidance,
		"研究证据根目录（path 相对此目录；仅作定位）："+memory.EvidenceRoot(), memory.ContextSummary())
	opts.Hooks = rt
	return nil
}

func researchFingerprint(name string, input []byte) string {
	var value any
	if json.Unmarshal(input, &value) == nil {
		if b, err := json.Marshal(value); err == nil {
			input = b
		}
	}
	h := sha256.Sum256(append([]byte(name+"\x00"), input...))
	return hex.EncodeToString(h[:])
}

func researchPollingTool(name string) bool {
	n := strings.ToLower(name)
	switch n {
	case "sleep", "taskoutput", "task_list", "monitor", "status", "get_status", "team_status", "project_status", "main_inbox":
		return true
	}
	return strings.HasPrefix(n, "research_")
}

func catalogOperation(name string) bool {
	return name == "Skill" || name == actool.SearchExtraToolsName || name == recallResult
}

// Keep one fingerprint for a method regardless of how its schema was exposed.
func researchTarget(name string, input []byte) (string, []byte) {
	if name == actool.ExecuteExtraToolName {
		var call struct {
			Name   string          `json:"tool_name"`
			Params json.RawMessage `json:"params"`
		}
		if json.Unmarshal(input, &call) == nil && strings.HasPrefix(call.Name, "mcp__") {
			if len(call.Params) == 0 {
				call.Params = json.RawMessage("{}")
			}
			return call.Name, call.Params
		}
	}
	return name, input
}

func (r *researchRuntime) PreToolUse(ctx context.Context, name string, input []byte) (bool, string, []byte) {
	if r.base != nil {
		block, msg, updated := r.base.PreToolUse(ctx, name, input)
		if block {
			return block, msg, updated
		}
		if len(updated) > 0 {
			input = updated
		}
	}
	original := input
	output := original
	name, input = researchTarget(name, input)
	if name == "research_record" && r.supervisor != nil && r.supervisor.goalProtected() {
		var record ResearchRecordInput
		if json.Unmarshal(input, &record) == nil && (record.Objective != nil || record.CompletionCriteria != nil) {
			state, err := r.supervisor.memory.Snapshot()
			if err != nil {
				return true, "研究记忆暂不可读，不能验证或改写 objective / completion_criteria；只更新记录和下一步。", nil
			}
			protected := false
			if record.Objective != nil {
				protected = true
				if strings.TrimSpace(*record.Objective) != strings.TrimSpace(state.Objective) {
					return true, "续接或收到内部消息后，不能改写 objective 或 completion_criteria。只更新记录和下一步；正式改派用 confirm_assignment。", nil
				}
				record.Objective = nil
			}
			if record.CompletionCriteria != nil {
				protected = true
				if !sameResearchList(*record.CompletionCriteria, state.CompletionCriteria) {
					return true, "续接或收到内部消息后，不能改写 objective 或 completion_criteria。只更新记录和下一步；正式改派用 confirm_assignment。", nil
				}
				record.CompletionCriteria = nil
			}
			if protected && (record.NextSteps != nil || record.Entry != nil) {
				updated, err := json.Marshal(record)
				if err != nil {
					return true, "无法整理受保护的研究记录参数；只更新记录和下一步。", nil
				}
				input = updated
				output = updated
			}
		}
	}
	if !catalogOperation(name) && !researchPollingTool(name) {
		r.mu.Lock()
		a := r.attempts[researchFingerprint(name, input)]
		var failures int
		var evidence string
		if a != nil {
			failures = a.failures
			evidence = a.evidence
		}
		r.mu.Unlock()
		if failures >= 3 {
			return true, fmt.Sprintf("相同工具参数已连续失败 %d 次。最近证据 %s。不要原样重复；先检查环境/参数/前置条件或改变假设。若已有环境改变的新工具证据，使用 research_record 记录 decision，同时引用本次失败及之后的新成功观察，可受控重试一次。", failures, evidence), nil
		}
	}
	return false, "", output
}

func sameResearchList(in, existing []string) bool {
	normalized := make([]string, 0, len(in))
	seen := map[string]bool{}
	for _, item := range in {
		item = strings.TrimSpace(item)
		if item == "" {
			return false
		}
		if !seen[item] {
			normalized = append(normalized, item)
			seen[item] = true
		}
	}
	return slices.Equal(normalized, existing)
}

func (r *researchRuntime) observe(ctx context.Context, name string, input []byte, result string, isError bool) (string, string) {
	if strings.EqualFold(name, "sleep") && !isError {
		return "", ""
	}
	poll := researchPollingTool(name)
	hash := progressSignature(name, result)
	key := researchFingerprint(name, input)
	r.mu.Lock()
	defer r.mu.Unlock()
	// A task's output may itself be evidence, unlike a pure status query.
	// Reuse unchanged results only within this turn and for the same input.
	if poll || name == "task_output" {
		if a := r.attempts[key]; !isError && a != nil && a.failures == 0 && a.resultHash == hash && a.evidence != "" {
			return a.evidence, ""
		}
	}
	id, err := r.memory.ObserveToolContext(ctx, name, json.RawMessage(input), result, isError)
	a := r.attempts[key]
	if a == nil {
		a = &researchAttempt{}
		r.attempts[key] = a
	}
	if a.resultHash == hash {
		a.repeats++
	} else {
		a.repeats = 1
	}
	a.resultHash, a.evidence = hash, id
	var stateErr error
	if r.supervisor != nil && !poll {
		stateErr = r.supervisor.observed(a.repeats == 1 && id != "")
	}
	if isError {
		a.failures++
	} else {
		a.failures = 0
	}
	note := ""
	if err != nil {
		note = "研究证据保存失败：" + err.Error() + "；不能把本次结果标记为已落盘。"
	}
	if stateErr != nil {
		note += "研究运行状态保存失败：" + stateErr.Error() + "；本次不能宣称完成状态已持久化。"
	}
	if poll {
		return id, note
	}
	r.observations++
	r.sinceCheckpoint++
	if a.failures >= 2 || a.repeats >= 3 {
		note += "停滞提示：相同参数未带来新的观察。先归纳失败原因与反证，再选择能区分假设的下一步；成功返回不等于任务已完成。"
	}
	if r.researchTask {
		note += r.observeProgress(hash, isError)
	}
	if r.supervisor != nil && r.sinceCheckpoint >= 24 && r.sinceCheckpoint%8 == 0 {
		note += "阶段检查点：请用 research_record 更新当前目标、关键反证及 next_steps，随后继续最有信息量的实验；保存记录不是结束任务。"
	}
	return id, note
}

func (r *researchRuntime) PostToolUse(ctx context.Context, name string, input, result []byte, isErr bool) {
	if r.base != nil {
		r.base.PostToolUse(ctx, name, input, result, isErr)
	}
	if name == "research_record" && !isErr {
		var v struct {
			Entry struct {
				Kind        string   `json:"kind"`
				EvidenceIDs []string `json:"evidence_ids"`
			} `json:"entry"`
		}
		_ = json.Unmarshal(input, &v)
		r.mu.Lock()
		r.checkpoint = true
		r.sinceCheckpoint = 0
		r.mu.Unlock()
		if v.Entry.Kind == "decision" && len(v.Entry.EvidenceIDs) > 0 {
			r.unlockDecision(result, v.Entry.EvidenceIDs)
		}
		return
	}
	if !r.wrapped[name] && !catalogOperation(name) && !strings.HasPrefix(name, "research_") {
		var out string
		if json.Unmarshal(result, &out) != nil {
			out = string(result)
		}
		_, _ = r.observe(ctx, name, input, out, isErr)
	}
}

// Only a new persisted decision citing BOTH this failure and a later successful
// observation unlocks that attempt. A replayed request or unrelated decision
// must not reset all failure counters and create an endless retry loop.
func (r *researchRuntime) unlockDecision(result []byte, ids []string) {
	var raw string
	if json.Unmarshal(result, &raw) != nil {
		raw = string(result)
	}
	var receipt ResearchRecordResult
	if json.Unmarshal([]byte(raw), &receipt) != nil || receipt.EntryID == "" || receipt.Duplicate {
		return
	}
	state, err := r.memory.Snapshot()
	if err != nil {
		return
	}
	linked := map[string]bool{}
	for _, id := range ids {
		linked[id] = true
	}
	positions := map[string]int{}
	latestSuccess := -1
	for i, o := range state.Observations {
		positions[o.ID] = i
		if linked[o.ID] && !o.IsError {
			latestSuccess = i
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.usedDecisions[receipt.EntryID] {
		return
	}
	r.usedDecisions[receipt.EntryID] = true
	for _, a := range r.attempts {
		index, ok := positions[a.evidence]
		if a.failures >= 3 && ok && linked[a.evidence] && latestSuccess > index {
			a.failures = 2
		}
	}
}

func (r *researchRuntime) Stop(ctx context.Context, msgs []llm.Message) (bool, []string, string) {
	if r.base != nil {
		p, b, m := r.base.Stop(ctx, msgs)
		if p || len(b) > 0 {
			return p, b, m
		}
	}
	if r.supervisor != nil {
		note, err := r.supervisor.continuation()
		if err != nil {
			return true, nil, err.Error()
		}
		if note != "" {
			return false, []string{note}, ""
		}
		return false, nil, ""
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.researchTask && !r.stopChecked && !r.checkpoint && r.observations >= 8 {
		r.stopChecked = true
		return false, []string{"结束前保存一份简短研究检查点：用 research_recall 获取真实证据编号，再以 research_record 记录事实/失败/未决问题和下一步。证据不足就记录 hypothesis，不能升级为已确认结论。不要为收尾重新执行已完成操作。"}, ""
	}
	return false, nil, ""
}

func (r *researchRuntime) FireUserPromptSubmit(ctx context.Context, prompt string) string {
	if b, ok := r.base.(interface {
		FireUserPromptSubmit(context.Context, string) string
	}); ok {
		return b.FireUserPromptSubmit(ctx, prompt)
	}
	return ""
}
func (r *researchRuntime) FireSessionStart(ctx context.Context) {
	if b, ok := r.base.(interface{ FireSessionStart(context.Context) }); ok {
		b.FireSessionStart(ctx)
	}
}
func (r *researchRuntime) FireSessionEnd(ctx context.Context) {
	if b, ok := r.base.(interface{ FireSessionEnd(context.Context) }); ok {
		b.FireSessionEnd(ctx)
	}
}

type researchObservedTool struct {
	actool.CoreTool
	runtime *researchRuntime
}

func (t *researchObservedTool) AcceptsRawInput() bool {
	b, ok := t.CoreTool.(interface{ AcceptsRawInput() bool })
	return ok && b.AcceptsRawInput()
}
func (t *researchObservedTool) Call(ctx context.Context, input json.RawMessage, tc *actool.ToolContext) (actool.Result, error) {
	res, err := t.CoreTool.Call(ctx, input, tc)
	if err != nil {
		res = actool.Errorf(err.Error())
	}
	name, params := researchTarget(t.Name(), input)
	id, note := t.runtime.observe(ctx, name, params, res.Flatten(), res.IsError)
	if id != "" {
		note = "[研究证据 evidence_id=" + id + "，非业务编号] " + note
	}
	if note != "" {
		res.Content = append(res.Content, llm.TextBlock("\n"+note))
	}
	return res, nil
}
