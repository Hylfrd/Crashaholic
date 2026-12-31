package autonomy

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/Autumn-27/norma/tool"
	"github.com/google/uuid"
)

func (r *Runtime) SetFlagPolicy(challengeID, rule string, hintLimit int) (FlagPolicy, error) {
	policy, err := r.store.setFlagPolicy(strings.TrimSpace(challengeID), strings.TrimSpace(rule), hintLimit)
	if err != nil {
		return FlagPolicy{}, err
	}
	_, _ = r.store.recordEvent("flag_policy_changed", challengeID, r.mainID(), fmt.Sprintf("%s hints=%d", rule, hintLimit))
	return policy, nil
}

func (r *Runtime) ReportCandidate(challengeID, value, evidence string) (Submission, error) {
	sub, err := r.store.reportCandidate(challengeID, value, evidence)
	if err != nil {
		return Submission{}, err
	}
	if sub.State == "candidate" {
		_, _ = r.store.recordEvent("flag_candidate", challengeID, sub.ID, "candidate awaiting autonomous submission")
		r.enqueue(fmt.Sprintf("[flag candidate queued]\nchallenge=%s submission=%s. Review it and decide whether to submit.",
			challengeID, sub.ID))
	}
	return sub, nil
}

func (r *Runtime) SubmitCandidate(ctx context.Context, submissionID string) (Submission, error) {
	return r.submitCandidate(ctx, strings.TrimSpace(submissionID))
}

func (r *Runtime) submitCandidate(ctx context.Context, submissionID string) (Submission, error) {
	r.providerMu.Lock()
	defer r.providerMu.Unlock()
	sub, err := r.store.submission(submissionID)
	if err != nil {
		return Submission{}, err
	}
	switch sub.State {
	case "accepted":
		return sub, nil
	case "rejected":
		return sub, fmt.Errorf("candidate %s was already rejected by the provider", sub.ID)
	case "candidate":
	default:
		return sub, fmt.Errorf("candidate %s is not submit-ready (%s)", sub.ID, sub.State)
	}
	challenge, err := r.store.challenge(sub.ChallengeID)
	if err != nil {
		return Submission{}, err
	}
	if r.effectiveComplete(challenge) {
		return Submission{}, fmt.Errorf("challenge %s is already complete", sub.ChallengeID)
	}
	result, err := r.provider.SubmitFlag(ctx, sub.ChallengeID, sub.Value)
	if err != nil {
		return Submission{}, err
	}
	updated, err := r.store.recordSubmission(sub, result)
	if err != nil {
		return Submission{}, err
	}
	kind := "flag_rejected"
	if result.Correct && result.Complete {
		kind = "flag_completed_challenge"
	} else if result.Correct {
		kind = "flag_accepted"
	}
	_, _ = r.store.recordEvent(kind, sub.ChallengeID, sub.ID,
		fmt.Sprintf("correct=%t complete=%t progress=%d/%d", result.Correct, result.Complete,
			result.CorrectFlagCount, result.TotalFlagCount))
	return updated, nil
}

func (r *Runtime) StartEnvironment(ctx context.Context, challengeID string) (EnvironmentState, error) {
	challengeID = strings.TrimSpace(challengeID)
	r.providerMu.Lock()
	defer r.providerMu.Unlock()
	c, err := r.store.challenge(challengeID)
	if err != nil {
		return EnvironmentState{}, err
	}
	if r.effectiveComplete(c) {
		return EnvironmentState{}, fmt.Errorf("challenge %s is complete", challengeID)
	}
	if env, err := r.store.environment(challengeID); err == nil && (env.State == "starting" || env.State == "ready") {
		return env, nil
	}
	active, err := r.store.activeEnvironments()
	if err != nil {
		return EnvironmentState{}, err
	}
	if len(active) >= r.opts.MaxEnvironments {
		return EnvironmentState{}, fmt.Errorf("environment capacity is full (%d/%d)", len(active), r.opts.MaxEnvironments)
	}
	leaseID := uuid.NewString()
	startState := EnvironmentState{ChallengeID: challengeID, LeaseID: leaseID, State: "starting", UpdatedMS: nowMS()}
	if err = r.store.saveEnvironment(startState); err != nil {
		return EnvironmentState{}, err
	}
	_, _ = r.store.recordEvent("environment_starting", challengeID, leaseID, "host acquired an environment lease")
	var result EnvironmentResult
	err = retryProvider(ctx, 3, func() error {
		var callErr error
		result, callErr = r.provider.StartEnvironment(ctx, challengeID)
		return callErr
	})
	if err != nil {
		_, _ = r.store.db.Exec(`DELETE FROM auto_environments WHERE challenge_id=? AND lease_id=?`, challengeID, leaseID)
		_, _ = r.store.recordEvent("environment_failed", challengeID, leaseID, err.Error())
		return EnvironmentState{}, err
	}
	state := strings.TrimSpace(result.State)
	if state == "" {
		state = "ready"
	}
	env := EnvironmentState{ChallengeID: challengeID, LeaseID: leaseID, State: state, Addresses: result.Addresses, UpdatedMS: nowMS()}
	if err = r.store.saveEnvironment(env); err != nil {
		return EnvironmentState{}, err
	}
	_, _ = r.store.recordEvent("environment_ready", challengeID, leaseID, strings.Join(result.Addresses, ","))
	return env, nil
}

func (r *Runtime) CloseEnvironment(ctx context.Context, challengeID string) error {
	challengeID = strings.TrimSpace(challengeID)
	r.providerMu.Lock()
	defer r.providerMu.Unlock()
	env, err := r.store.environment(challengeID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	env.State = "closing"
	env.UpdatedMS = nowMS()
	_ = r.store.saveEnvironment(env)
	if err = retryProvider(ctx, 3, func() error { return r.provider.CloseEnvironment(ctx, challengeID) }); err != nil {
		_, _ = r.store.recordEvent("environment_close_failed", challengeID, env.LeaseID, err.Error())
		return err
	}
	_, _ = r.store.db.Exec(`DELETE FROM auto_environments WHERE challenge_id=?`, challengeID)
	_, _ = r.store.recordEvent("environment_closed", challengeID, env.LeaseID, "environment released")
	return nil
}

func (r *Runtime) RedeemHint(ctx context.Context, challengeID, reason string) (HintResult, error) {
	challengeID, reason = strings.TrimSpace(challengeID), strings.TrimSpace(reason)
	if reason == "" {
		return HintResult{}, errors.New("hint request requires a reason")
	}
	if len(reason) > 2000 {
		return HintResult{}, errors.New("hint reason exceeds 2000 characters")
	}
	if !r.provider.Capabilities().Hints {
		return HintResult{}, errors.New("provider does not support hints")
	}
	r.providerMu.Lock()
	defer r.providerMu.Unlock()
	c, err := r.store.challenge(challengeID)
	if err != nil {
		return HintResult{}, err
	}
	if r.effectiveComplete(c) {
		return HintResult{}, fmt.Errorf("challenge %s is already complete", challengeID)
	}
	if c.HintLimit > 0 && c.HintsUsed >= c.HintLimit {
		return HintResult{}, fmt.Errorf("hint limit reached for %s (%d/%d)", challengeID, c.HintsUsed, c.HintLimit)
	}
	result, err := r.provider.RedeemHint(ctx, challengeID)
	if err != nil {
		return HintResult{}, err
	}
	if err = r.store.addHint(challengeID, reason, result.Text); err != nil {
		return HintResult{}, err
	}
	_, _ = r.store.recordEvent("hint_redeemed", challengeID, r.mainID(), reason)
	return result, nil
}

func retryProvider(ctx context.Context, attempts int, call func() error) error {
	var err error
	delay := 250 * time.Millisecond
	for i := 0; i < attempts; i++ {
		err = call()
		if err == nil {
			return nil
		}
		var platform *PlatformError
		if errors.As(err, &platform) && !platform.Retryable {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if i == attempts-1 {
			break
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
		delay *= 2
	}
	return err
}

func (r *Runtime) DelegateSolver(ctx context.Context, challengeID, task string) (SessionRecord, error) {
	challengeID, task = strings.TrimSpace(challengeID), strings.TrimSpace(task)
	if task == "" {
		return SessionRecord{}, errors.New("solver task is empty")
	}
	if _, err := r.store.challenge(challengeID); err != nil {
		return SessionRecord{}, err
	}
	r.mu.RLock()
	active := r.started && !r.closed
	r.mu.RUnlock()
	if !active {
		return SessionRecord{}, errors.New("autonomous run is not active")
	}
	running, err := r.store.runningSessions()
	if err != nil {
		return SessionRecord{}, err
	}
	if running >= r.opts.MaxSolvers {
		return SessionRecord{}, fmt.Errorf("solver capacity is full (%d/%d)", running, r.opts.MaxSolvers)
	}
	id := "solver-" + uuid.NewString()
	session, err := r.store.createSession(id, "solver", challengeID, task)
	if err != nil {
		return SessionRecord{}, err
	}
	turn, err := r.store.queueTurn(id, "solver", challengeID, "system", task)
	if err != nil {
		return SessionRecord{}, err
	}
	session.TurnID = turn.ID
	r.wg.Add(1)
	go r.runSolver(id)
	_, _ = r.store.recordEvent("solver_queued", challengeID, id, task)
	return session, nil
}

func (r *Runtime) runSolver(id string) {
	defer r.wg.Done()
	session, err := r.store.session(id)
	if err != nil {
		return
	}
	if err = r.store.startSession(id); err != nil {
		return
	}
	if session.TurnID > 0 {
		if err = r.store.startTurn(session.TurnID); err != nil {
			return
		}
	}
	work, transcript, source, shared := r.solverDirs(id)
	if err = errors.Join(os.MkdirAll(work, 0700), os.MkdirAll(transcript, 0700),
		os.MkdirAll(source, 0700), os.MkdirAll(shared, 0700)); err != nil {
		_ = r.store.finishTurn(session.TurnID, "", err)
		_ = r.store.finishSession(id, "", err)
		r.enqueue("[solver failed]\n" + err.Error())
		return
	}
	challenge, err := r.store.challenge(session.ChallengeID)
	if err != nil {
		_ = r.store.finishTurn(session.TurnID, "", err)
		_ = r.store.finishSession(id, "", err)
		return
	}
	env, _ := r.store.environment(session.ChallengeID)
	tools := []tool.CoreTool{tool.NewBash()}
	tools = append(tools, autonomyFileTools(work, source, shared, r.cfg.Tools)...)
	tools = append(tools, automaticTool("report_flag",
		"登记本题一个真实候选 Flag 及可复核证据；这不会向平台提交。Main 会审查后决定是否 submit。",
		[]toolField{required("value", "原始候选 Flag，不得改写"), required("evidence", "产生和验证候选的具体证据")},
		false, func(_ context.Context, args map[string]any) (any, error) {
			return r.ReportCandidate(session.ChallengeID, stringArg(args, "value"), stringArg(args, "evidence"))
		}))
	onTool, emit := r.turnCallbacks(session.TurnID, id)
	result, runErr := r.runner.Run(r.ctx, TurnRequest{
		ID: id, Role: "solver", ChallengeID: session.ChallengeID,
		Prompt: autonomySolverPrompt(challenge, env), Message: session.Task,
		WorkDir: work, TranscriptDir: transcript, Tools: tools,
		OnTool: onTool, Emit: emit,
	})
	_ = r.store.finishTurn(session.TurnID, result, runErr)
	_ = r.store.finishSession(id, result, runErr)
	kind := "solver_finished"
	if runErr != nil {
		kind = "solver_failed"
	}
	_, _ = r.store.recordEvent(kind, session.ChallengeID, id, "")
	r.enqueue(fmt.Sprintf("[solver %s] session=%s challenge=%s\nInspect candidates, evidence, and progress before the next decision.",
		strings.TrimPrefix(kind, "solver_"), id, session.ChallengeID))
}

func (r *Runtime) runMainTurn(turnID int64, message string) error {
	work, transcript, err := r.ensureMainWorkspace()
	if err != nil {
		_ = r.store.finishTurn(turnID, "", err)
		return err
	}
	if err = r.store.startTurn(turnID); err != nil {
		return err
	}
	onTool, emit := r.turnCallbacks(turnID, r.mainID())
	result, err := r.runner.Run(r.ctx, TurnRequest{
		ID: r.mainID(), Role: "main", Prompt: autonomyMainPrompt(), Message: message,
		WorkDir: work, TranscriptDir: transcript, Tools: r.mainTools(),
		OnTool: onTool, Emit: emit,
	})
	_ = r.store.finishTurn(turnID, result, err)
	return err
}

func (r *Runtime) mainTools() []tool.CoreTool {
	return []tool.CoreTool{
		automaticTool("auto_status", "读取本次自主评测的权威状态，包括 deadline、分数、Flag 进度、环境和 worker。",
			nil, true, func(_ context.Context, _ map[string]any) (any, error) { return r.Status() }),
		automaticTool("list_challenges", "列出 Provider 当前题集和本地多 Flag/环境状态。",
			nil, true, func(_ context.Context, _ map[string]any) (any, error) { return r.challengeViews() }),
		automaticTool("get_challenge", "读取一道题的描述、进度、当前环境、候选提交和 Solver。",
			[]toolField{required("challenge_id", "Provider 的题目唯一 ID")}, true, func(_ context.Context, args map[string]any) (any, error) {
				return r.challengeView(stringArg(args, "challenge_id"))
			}),
		automaticTool("set_flag_policy", "修改一题的完成规则与 Hint 上限。provider 表示以平台完成状态为准；any 表示任意 Accepted；all 表示达到 flag_count。hint_limit=0 表示无额外次数上限。",
			[]toolField{required("challenge_id", "题目 ID"), required("completion_rule", "provider|any|all"),
				integer("hint_limit", "允许的 Hint 次数；0 表示平台可用时不设额外上限")}, false,
			func(_ context.Context, args map[string]any) (any, error) {
				return r.SetFlagPolicy(stringArg(args, "challenge_id"), stringArg(args, "completion_rule"), intArg(args, "hint_limit"))
			}),
		automaticTool("start_environment", "为题目启动或获取目标环境。宿主保证不超过评测环境容量并等待可重试错误。",
			[]toolField{required("challenge_id", "题目 ID")}, false, func(ctx context.Context, args map[string]any) (any, error) {
				return r.StartEnvironment(ctx, stringArg(args, "challenge_id"))
			}),
		automaticTool("close_environment", "关闭题目环境并释放平台资源。",
			[]toolField{required("challenge_id", "题目 ID")}, false, func(ctx context.Context, args map[string]any) (any, error) {
				id := stringArg(args, "challenge_id")
				return map[string]any{"challenge_id": id, "closed": true}, r.CloseEnvironment(ctx, id)
			}),
		automaticTool("redeem_hint", "自主兑换一道题的 Hint。这是可能扣分的决策：先结合剩余时间、分数、难度和已有证据判断是否值得；宿主执行平台预算/上限。",
			[]toolField{required("challenge_id", "题目 ID"), required("reason", "为什么现在值得消耗分数预算换取提示")}, false,
			func(ctx context.Context, args map[string]any) (any, error) {
				return r.RedeemHint(ctx, stringArg(args, "challenge_id"), stringArg(args, "reason"))
			}),
		automaticTool("submit_flag", "提交一个已登记的 candidate。宿主去重、调用 Provider，并按 Provider/Flag 配置更新多 Flag 进度。",
			[]toolField{required("submission_id", "flag candidate 的 submission ID")}, false,
			func(ctx context.Context, args map[string]any) (any, error) {
				return r.SubmitCandidate(ctx, stringArg(args, "submission_id"))
			}),
		automaticTool("delegate_solver", "为一道题创建独立 Solver。Solver 只调查和报告候选，不接触 Provider 凭证，也不能直接启停环境、兑换 Hint 或提交。",
			[]toolField{required("challenge_id", "题目 ID"), required("task", "明确目标、当前证据、边界和交付方式")}, false,
			func(ctx context.Context, args map[string]any) (any, error) {
				return r.DelegateSolver(ctx, stringArg(args, "challenge_id"), stringArg(args, "task"))
			}),
		automaticTool("list_solvers", "列出本次 Run 的 Auto Solver 会话及结果。", nil, true,
			func(_ context.Context, _ map[string]any) (any, error) { return r.Sessions() }),
	}
}

func (r *Runtime) challengeViews() ([]map[string]any, error) {
	all, err := r.store.challenges()
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, len(all))
	for _, c := range all {
		view, _ := r.challengeView(c.ExternalID)
		if m, ok := view.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out, nil
}

func (r *Runtime) challengeView(id string) (any, error) {
	c, err := r.store.challenge(strings.TrimSpace(id))
	if err != nil {
		return nil, err
	}
	env, envErr := r.store.environment(c.ExternalID)
	if envErr != nil && !errors.Is(envErr, sql.ErrNoRows) {
		return nil, envErr
	}
	sessions, err := r.store.sessions()
	if err != nil {
		return nil, err
	}
	var challengeSessions []SessionRecord
	for _, session := range sessions {
		if session.ChallengeID == c.ExternalID {
			challengeSessions = append(challengeSessions, session)
		}
	}
	var candidates []Submission
	rows, err := r.store.db.Query(`SELECT id FROM auto_submissions WHERE challenge_id=? ORDER BY created_ms DESC,id DESC LIMIT 50`, c.ExternalID)
	if err != nil {
		return nil, err
	}
	var ids []string
	for rows.Next() {
		var subID string
		if err = rows.Scan(&subID); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, subID)
	}
	if err = rows.Close(); err != nil {
		return nil, err
	}
	for _, subID := range ids {
		sub, subErr := r.store.submission(subID)
		if subErr != nil {
			return nil, subErr
		}
		candidates = append(candidates, sub)
	}
	return map[string]any{"challenge": c, "complete": r.effectiveComplete(c), "environment": env,
		"sessions": challengeSessions, "candidates": candidates}, nil
}
