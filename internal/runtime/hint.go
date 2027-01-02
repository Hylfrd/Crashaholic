package runtime

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/Autumn-27/norma/tool"
	"github.com/Hylfrd/Crashaholic/internal/contest"
	"github.com/Hylfrd/Crashaholic/internal/project"
)

const bindHintToolName = "bind_hint_request"

type hintBinding struct {
	Server        string
	Method        string
	ChallengePath string
	Constants     map[string]any
	CostType      string
	CostValue     int
	CostScope     string
	CostNote      string
}

func (r *Engine) hintBinding(server string) (hintBinding, bool, error) {
	var b hintBinding
	var constants string
	err := r.P.DB.QueryRow(`SELECT server,method,challenge_path,constants,cost_type,cost_value,cost_scope,cost_note
 FROM hint_bindings WHERE server=?`, server).Scan(&b.Server, &b.Method, &b.ChallengePath, &constants,
		&b.CostType, &b.CostValue, &b.CostScope, &b.CostNote)
	if errors.Is(err, sql.ErrNoRows) {
		return hintBinding{}, false, nil
	}
	if err != nil {
		return hintBinding{}, false, err
	}
	if err = json.Unmarshal([]byte(constants), &b.Constants); err != nil || b.Constants == nil {
		return hintBinding{}, false, errors.New("保存的 Hint 常量无效，请由 Main 重新绑定")
	}
	return b, true, nil
}

func (r *Engine) bindHintTool(server string, discovery contest.Discovery) tool.CoreTool {
	return spec(bindHintToolName,
		"把当前平台真实的 Hint 兑换方法交给 Engine 接管。method 是平台原始方法名；challenge_path 是写入当前题号的 JSON Pointer；constants_json 是每次调用附带的 JSON 对象。首次绑定时必须按平台真实文档填写 hint 的分数成本：免费填 none，固定扣分填 fixed，按百分比影响后续得分填 percent，并写清 scope；无法确定就保持/填 unknown，Main 不会在成本未知时兑换。绑定后统一使用 redeem_hint。",
		[]field{
			{name: "method"},
			{name: "challenge_path", description: "JSON Pointer，例如 /challenge_id 或 /unique_code。"},
			{name: "constants_json", optional: true, description: "JSON 对象字符串，默认 {}。"},
			func() field {
				f := choice("cost_type", "unknown", "none", "fixed", "percent")
				f.optional = true
				f.description = "分数成本类型；默认 unknown。percent 的范围是 1-100。"
				return f
			}(),
			IntegerField("cost_value", "成本数值；percent 填百分比，fixed 填固定扣分，none/unknown 填 0。", 0, 1_000_000_000, true),
			TextField("cost_scope", "成本作用范围，例如 remaining_flags、challenge_score、total_score。fixed/percent 时必填。", true),
			TextField("cost_note", "可选：平台规则的简短原文依据，不超过 1000 字节。", true),
		}, func(a args) (any, error) {
			return r.bindHint(server, discovery, a)
		})
}

func (r *Engine) bindHint(server string, discovery contest.Discovery, a args) (any, error) {
	method := strings.TrimSpace(a["method"])
	challengePath := strings.TrimSpace(a["challenge_path"])
	def, ok := findContestTool(discovery, method)
	if !ok {
		return nil, errors.New("当前平台工具清单中没有该方法，请先用 discover_contest 核对原始方法名")
	}
	if err := validateInputPointer(def, challengePath, "challenge_path"); err != nil {
		return nil, err
	}
	constantsText := strings.TrimSpace(a["constants_json"])
	if constantsText == "" {
		constantsText = "{}"
	}
	constants, err := decodeObject(constantsText)
	if err != nil || len(constantsText) > 16<<10 {
		return nil, errors.New("constants_json 必须是大小不超过 16 KiB 的 JSON 对象")
	}
	costType := strings.TrimSpace(a["cost_type"])
	if costType == "" {
		costType = "unknown"
	}
	costValue := 0
	if strings.TrimSpace(a["cost_value"]) != "" {
		costValue, err = strconv.Atoi(a["cost_value"])
		if err != nil || costValue < 0 {
			return nil, errors.New("cost_value 必须是非负整数")
		}
	}
	costScope := strings.TrimSpace(a["cost_scope"])
	costNote := strings.TrimSpace(a["cost_note"])
	if len(costScope) > 200 || len(costNote) > 1000 {
		return nil, errors.New("cost_scope 不超过 200 字节，cost_note 不超过 1000 字节")
	}
	switch costType {
	case "unknown":
		costValue, costScope = 0, ""
	case "none":
		if costValue != 0 {
			return nil, errors.New("free Hint 的 cost_value 必须为 0")
		}
		if costScope == "" {
			costScope = "none"
		}
	case "fixed":
		if costValue < 0 || costScope == "" {
			return nil, errors.New("fixed Hint 需要非负 cost_value 和明确 cost_scope")
		}
	case "percent":
		if costValue < 1 || costValue > 100 || costScope == "" {
			return nil, errors.New("percent Hint 的 cost_value 必须在 1-100 且填写 cost_scope")
		}
	default:
		return nil, errors.New("cost_type 只能是 unknown、none、fixed 或 percent")
	}
	tokens, _ := pointerTokens(challengePath)
	if _, conflict := constants[tokens[0]]; conflict {
		return nil, fmt.Errorf("challenge_path 的顶层字段与 constants_json 冲突")
	}
	covered := map[string]bool{}
	addPointerRoot(covered, challengePath)
	for key := range constants {
		covered[key] = true
	}
	if err := validateRequiredInputCoverage(def, covered, "hint"); err != nil {
		return nil, err
	}
	if submission, bound, err := r.submissionBinding(server); err != nil {
		return nil, err
	} else if bound && submission.Method == method {
		return nil, errors.New("该方法已绑定为 Flag 提交接口，不能同时作为 Hint 方法")
	}
	rawConstants, _ := json.Marshal(constants)
	now := time.Now().UnixMilli()
	if _, err = r.P.DB.Exec(`INSERT INTO hint_bindings(server,method,challenge_path,constants,cost_type,cost_value,cost_scope,cost_note,updated_ms)
 VALUES(?,?,?,?,?,?,?,?,?)
 ON CONFLICT(server) DO UPDATE SET method=excluded.method,challenge_path=excluded.challenge_path,
 constants=excluded.constants,cost_type=excluded.cost_type,cost_value=excluded.cost_value,
 cost_scope=excluded.cost_scope,cost_note=excluded.cost_note,updated_ms=excluded.updated_ms`,
		server, method, challengePath, string(rawConstants), costType, costValue, costScope, costNote, now); err != nil {
		return nil, err
	}
	return map[string]any{
		"server": server, "method": method, "challenge_path": challengePath,
		"constants": constants, "bound": true, "cost_type": costType,
		"cost_value": costValue, "cost_scope": costScope, "cost_note": costNote,
	}, nil
}

func (r *Engine) redeemHintAvailable() bool {
	if r == nil || r.P == nil || !r.autonomousHints() {
		return false
	}
	return r.HintAvailable()
}

// HintAvailable reports whether the project has a selected platform whose
// Hint capability can be offered. The concrete Auto runtime decides whether
// Main should receive the autonomous redemption tool.
func (r *Engine) HintAvailable() bool {
	if r == nil || r.P == nil {
		return false
	}
	o, err := r.Options()
	return err == nil && strings.TrimSpace(o.Server) != ""
}

func (r *Engine) redeemHintTool() tool.CoreTool {
	return ctxSpec("redeem_hint",
		"由 Engine 兑换一道题的平台 Hint 并记录实际返回。Auto Main 在确认无进展、环境合适且剩余时间足够后，先调用 hint_board 计算时间、分数、容器名额和其他题目的机会成本；reason 必须写明为什么现在买比继续探索或转做别题更值得。成本未知时先重新绑定真实成本；同一个未知结果不要自动重试。",
		[]field{
			{name: "challenge_id", description: "本地题目 ID 或平台题号。"},
			{name: "reason", description: "为什么此刻值得兑换 Hint。"},
		}, func(ctx context.Context, a args) (any, error) {
			return r.RedeemHint(ctx, a["challenge_id"], a["reason"])
		})
}

// RedeemHint performs the guarded platform redemption. Authorization to expose
// this capability belongs to the concrete mode runtime.
func (r *Engine) RedeemHint(ctx context.Context, challengeID, reason string) (any, error) {
	c, err := r.resolveChallenge(challengeID)
	if err != nil {
		return nil, err
	}
	reason = strings.TrimSpace(reason)
	if reason == "" || len(reason) > 2000 {
		return nil, errors.New("reason 不能为空且不能超过 2000 字节")
	}
	o, err := r.Options()
	if err != nil {
		return nil, err
	}
	if c.ExternalID == "" || c.Source != o.Server {
		return nil, errors.New("该题没有绑定当前平台的题号")
	}
	binding, bound, err := r.hintBinding(o.Server)
	if err != nil {
		return nil, err
	}
	if !bound {
		return map[string]any{
			"challenge_id": c.ID, "status": "BINDING_REQUIRED", "redeemed": false,
			"message": "尚未绑定平台 Hint 方法；请按真实 schema 调用 bind_hint_request 后再兑换。",
		}, nil
	}
	if binding.CostType == "unknown" {
		return map[string]any{
			"challenge_id": c.ID, "status": "COST_UNKNOWN", "redeemed": false,
			"message": "尚未确认这道付费 Hint 的分数成本。请按平台真实文档重新调用 bind_hint_request 写入 cost_type/cost_value/cost_scope；Auto 不会在成本未知时扣分兑换。",
		}, nil
	}

	// Hint redemption can deduct score. Serialize the limit check and call so
	// concurrent Main turns cannot spend the same remaining slot twice.
	r.hintMu.Lock()
	defer r.hintMu.Unlock()
	limit, used, err := r.P.HintStatus(c.ID, c.Version)
	if err != nil {
		return nil, err
	}
	if limit > 0 && used >= limit {
		return map[string]any{
			"challenge_id": c.ID, "status": "LIMIT_REACHED", "redeemed": false,
			"hint_limit": limit, "hints_used": used,
		}, nil
	}
	if !r.live(o.Server) {
		return nil, errors.New("项目已暂停、未运行或平台绑定已变更，未兑换 Hint")
	}
	board, err := r.HintBoard(c.ID)
	if err != nil {
		return nil, fmt.Errorf("读取 Hint 机会成本失败，尚未兑换：%w", err)
	}
	decision := hintDecisionSnapshot(board, reason)
	rawArgs, err := buildHintArguments(binding, c)
	if err != nil {
		return nil, err
	}
	session, lease, err := runtimePlatformSessions.acquire(ctx, r.submissionSessionKey(o.Server), func() (platformSession, contest.Discovery, error) {
		client, openErr := r.openPlatform(ctx, o.Server)
		if openErr != nil {
			return nil, contest.Discovery{}, fmt.Errorf("平台连接失败，尚未兑换 Hint：%w", openErr)
		}
		discoveryCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		discovery, discoverErr := client.Discover(discoveryCtx)
		if discoverErr != nil {
			_ = client.Close()
			return nil, contest.Discovery{}, fmt.Errorf("读取平台 Hint schema 失败，尚未兑换：%w", discoverErr)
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
		return nil, errors.New("已绑定的 Hint 方法不在当前平台清单中，请重新绑定")
	}
	hintTool, err := client.ProjectTool(o.Server, def)
	if err != nil {
		discardSession = true
		return nil, errors.New("Hint 参数无法按平台 schema 编码，请重新绑定")
	}
	if err := tool.ValidateInput(hintTool.InputSchema(), rawArgs); err != nil {
		discardSession = true
		return nil, errors.New("Hint 参数不符合绑定后的平台 schema，尚未兑换")
	}
	if !r.live(o.Server) {
		return nil, errors.New("项目已暂停或平台绑定已变更，未兑换 Hint")
	}
	result, callErr := hintTool.Call(ctx, rawArgs, nil)
	if callErr != nil {
		discardSession = true
		out := map[string]any{
			"challenge_id": c.ID, "status": "UNKNOWN", "redeemed": false,
			"message": "Hint 调用中断，平台可能已经扣分；不要自动重试，先核对平台记录。",
		}
		// Preserve the uncertain attempt in the ledger so a restart or a later
		// Main turn cannot spend the same remaining Hint slot again.
		if record, recordErr := r.P.RecordHintDecision(c.ID, c.Version, reason, "兑换结果未知："+out["message"].(string), decision); recordErr == nil {
			out["hint_id"] = record.ID
			limit, used, _ := r.P.HintStatus(c.ID, c.Version)
			out["hint_limit"], out["hints_used"] = limit, used
		}
		return out, nil
	}
	if result.IsError {
		discardSession = true
		return map[string]any{
			"challenge_id": c.ID, "status": "FAILED", "redeemed": false,
			"message": excerpt(result.Flatten()),
		}, nil
	}
	text := strings.TrimSpace(result.Flatten())
	stored := text
	if len(stored) > 64<<10 {
		stored = prefixUTF8(stored, 64<<10)
	}
	record, recordErr := r.P.RecordHintDecision(c.ID, c.Version, reason, stored, decision)
	if recordErr != nil {
		// The platform call may already have deducted score, so return the
		// actual hint even if the local ledger write failed.
		return map[string]any{
			"challenge_id": c.ID, "status": "REDEEMED_UNRECORDED", "redeemed": true,
			"hint": hintOutput(text), "warning": recordErr.Error(),
		}, nil
	}
	limit, used, _ = r.P.HintStatus(c.ID, c.Version)
	return map[string]any{
		"challenge_id": c.ID, "status": "REDEEMED", "redeemed": true,
		"hint_id": record.ID, "hint": hintOutput(text),
		"hint_limit": limit, "hints_used": used,
	}, nil
}

func hintOutput(text string) string {
	if len(text) <= 24<<10 {
		return text
	}
	return prefixUTF8(text, 24<<10)
}

func buildHintArguments(binding hintBinding, c project.Challenge) (json.RawMessage, error) {
	raw, err := json.Marshal(binding.Constants)
	if err != nil {
		return nil, errors.New("保存的 Hint 常量无法编码")
	}
	payload, err := decodeObject(string(raw))
	if err != nil {
		return nil, errors.New("保存的 Hint 常量无效")
	}
	if err := setSubmissionPointer(payload, binding.ChallengePath, c.ExternalID); err != nil {
		return nil, fmt.Errorf("challenge_path 无效：%w", err)
	}
	rawArgs, err := json.Marshal(payload)
	if err != nil {
		return nil, errors.New("Hint 参数无法编码")
	}
	return rawArgs, nil
}
