package server

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"

	"github.com/Autumn-27/artex/agent"
	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/llmrec"
	"github.com/Autumn-27/norma/transcript"
)

func (s *Server) initPersonalSettings() error {
	if s.m.pg == nil {
		return nil
	}
	if err := s.m.pg.EnsurePersonalSettings(); err != nil {
		return err
	}
	_, err := s.m.pg.Exec(`INSERT INTO agents(key,name,description,role,builtin,enabled,max_turns,run_seconds)
	 VALUES('personal','个人助手','在当前会话直接处理工作','assistant',true,true,40,900)
	 ON CONFLICT(key) DO NOTHING`)
	if err != nil {
		return err
	}
	a, err := s.m.pg.GetAgentByKey("personal")
	if err != nil {
		return err
	}
	if err := s.m.pg.SeedPromptIfEmpty(a.ID, agent.PersonalDefaultPrompt); err != nil {
		return err
	}
	return nil
}

func (s *Server) registerPersonalSettingsRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/personal/onboarding", s.personalOnboarding)
	mux.HandleFunc("PATCH /api/personal/onboarding", s.personalOnboarding)
	mux.HandleFunc("GET /api/personal/model-capabilities", s.personalModelCapabilities)
	mux.HandleFunc("POST /api/personal/model-capabilities", s.personalModelCapabilities)
	mux.HandleFunc("GET /api/conversations/{id}/research", s.personalResearchState)
}

type personalOnboardingState struct {
	Model string `json:"model"`
	Tools string `json:"tools"`
}

func (s *Server) personalOnboarding(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	state := personalOnboardingState{Model: "pending", Tools: "pending"}
	if value, _, _ := pg.GetSetting("personal_onboarding_v1"); value != "" {
		_ = json.Unmarshal([]byte(value), &state)
	}
	if state.Model == "pending" {
		if p, _ := pg.ActiveProfile(); p != nil && p.APIKey != "" {
			state.Model = "completed"
		}
	}
	if r.Method == http.MethodPatch {
		var req struct {
			Model *string `json:"model"`
			Tools *string `json:"tools"`
		}
		if !decodeConversationRequest(w, r, &req) {
			return
		}
		valid := func(v string) bool { return v == "pending" || v == "skipped" || v == "completed" }
		if req.Model != nil {
			if !valid(*req.Model) {
				writeErr(w, 400, "无效的模型引导状态")
				return
			}
			state.Model = *req.Model
		}
		if req.Tools != nil {
			if !valid(*req.Tools) {
				writeErr(w, 400, "无效的工具引导状态")
				return
			}
			state.Tools = *req.Tools
		}
		b, _ := json.Marshal(state)
		if err := pg.SetSetting("personal_onboarding_v1", string(b)); err != nil {
			writeErr(w, 500, err.Error())
			return
		}
	}
	writeJSON(w, 200, state)
}

// Candidate values are adapter hints, not proof that a remote model obeys them.
// A chosen value must pass the explicit request probe before it is persisted.
func reasoningCandidates(cfg agent.Config) []string {
	m := strings.ToLower(strings.TrimSpace(cfg.Model))
	// DeepSeek's current models default to thinking enabled. Expose its three
	// distinct effort levels, not aliases such as medium (which maps to high).
	// https://api-docs.deepseek.com/guides/thinking_mode
	if agent.IsDeepSeekFlash(m) || m == "deepseek-v4-pro" {
		return []string{"low", "high", "max"}
	}
	if strings.HasPrefix(m, "gpt-5") || strings.HasPrefix(m, "gpt-6") || strings.HasPrefix(m, "o3") || strings.HasPrefix(m, "o4") {
		return []string{"low", "medium", "high"}
	}
	if strings.HasPrefix(m, "claude-opus-4") || strings.HasPrefix(m, "claude-sonnet-4") {
		return []string{"low", "medium", "high"}
	}
	return []string{}
}

func capabilityKey(id int64, cfg agent.Config, effort string) string {
	b := fmt.Sprintf("%d\x00%s\x00%s\x00%s\x00%s\x00%s", id, cfg.Format, cfg.BaseURL, cfg.Model, cfg.APIKey, effort)
	h := sha256.Sum256([]byte(b))
	return "personal_effort_" + hex.EncodeToString(h[:])
}

func validEffort(v string) bool {
	switch v {
	case "", "minimal", "low", "medium", "high", "xhigh", "max":
		return true
	}
	return false
}

func (s *Server) personalModelCapabilities(w http.ResponseWriter, r *http.Request) {
	if s.pg(w) == nil {
		return
	}
	id, _ := strconv.ParseInt(r.URL.Query().Get("profile_id"), 10, 64)
	effort := ""
	if r.Method == http.MethodPost {
		var req struct {
			ProfileID       int64  `json:"profile_id"`
			ReasoningEffort string `json:"reasoning_effort"`
		}
		if !decodeConversationRequest(w, r, &req) {
			return
		}
		id, effort = req.ProfileID, req.ReasoningEffort
	}
	if id == 0 {
		if p, _ := s.m.pg.ActiveProfile(); p != nil {
			id = p.ID
		}
	}
	cfg, ok := s.loadProfileConfig(id)
	if !ok {
		if r.Method == http.MethodPost {
			writeErr(w, 400, "请先保存可用的模型配置")
			return
		}
		writeJSON(w, 200, map[string]any{"reasoning_efforts": []string{}, "verified": false, "source": "unknown"})
		return
	}
	values := reasoningCandidates(cfg)
	verified := false
	if r.Method == http.MethodPost {
		if !validEffort(effort) {
			writeErr(w, 400, "无效的思考强度")
			return
		}
		if effort != "" {
			cfg.ReasoningEffort = effort
		}
		if _, _, err := agent.TestConnection(r.Context(), cfg); err != nil {
			writeErr(w, 400, "该模型配置未通过此强度的请求验证："+redactPersonalError(err, cfg.APIKey))
			return
		}
		if err := s.m.pg.SetSetting(capabilityKey(id, cfg, effort), "true"); err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		verified = true
	}
	writeJSON(w, 200, map[string]any{"reasoning_efforts": values, "verified": verified, "source": "adapter", "profile_id": id, "model": cfg.Model, "research_optimized": agent.IsDeepSeekFlash(cfg.Model), "personal_version": "1.2.0"})
}

func redactPersonalError(err error, key string) string {
	msg := err.Error()
	if key != "" {
		msg = strings.ReplaceAll(msg, key, "[REDACTED]")
	}
	return msg
}

func (s *Server) validatePersonalEffort(c *db.Conversation, effort string) error {
	if !validEffort(effort) {
		return fmt.Errorf("无效的思考强度")
	}
	if effort == "" {
		return nil
	}
	cfg, id, ok := s.personalProfileConfig(c)
	if !ok {
		return fmt.Errorf("请先保存可用的模型配置")
	}
	verified, _, err := s.m.pg.GetSetting(capabilityKey(id, cfg, effort))
	if err != nil {
		return err
	}
	if verified != "true" {
		return fmt.Errorf("请先验证此模型配置的思考强度，再保存选择")
	}
	return nil
}

func (s *Server) personalProfileConfig(c *db.Conversation) (agent.Config, int64, bool) {
	if c.LLMProfileID != nil {
		cfg, ok := s.loadProfileConfig(*c.LLMProfileID)
		return cfg, *c.LLMProfileID, ok
	}
	// Legacy specialised conversations keep their existing default role binding.
	// An explicit conversation selection always wins above, while personal chats
	// deliberately have no hidden role-specific override.
	if c.AgentKey != "personal" {
		if id := s.effectiveProfileForAgent(c.AgentKey, nil); id != nil {
			if cfg, ok := s.loadProfileConfig(*id); ok {
				return cfg, *id, true
			}
		}
	}
	if p, _ := s.m.pg.ActiveProfile(); p != nil {
		cfg, ok := s.loadProfileConfig(p.ID)
		return cfg, p.ID, ok
	}
	_, cfg, ok := s.globalProvider()
	return cfg, 0, ok
}

func (s *Server) personalConversationSettings(id int64) db.PersonalConversationSettings {
	out, _ := s.m.pg.PersonalConversationSettings(id)
	return out
}

type personalConversationView struct {
	*db.Conversation
	Mode                     string `json:"mode"`
	ReasoningEffort          string `json:"reasoning_effort"`
	ResponseLanguage         string `json:"response_language"`
	EffectiveModel           string `json:"effective_model"`
	EffectiveProfileID       int64  `json:"effective_profile_id"`
	EffectiveReasoningEffort string `json:"effective_reasoning_effort"`
}

func (s *Server) personalConversationView(c *db.Conversation) personalConversationView {
	p := s.personalConversationSettings(c.ID)
	cfg, id, _ := s.personalProfileConfig(c)
	effort := p.ReasoningEffort
	if effort == "" {
		effort = cfg.ReasoningEffort
	}
	return personalConversationView{Conversation: c, Mode: workflowMode(c.AgentKey), ReasoningEffort: p.ReasoningEffort, ResponseLanguage: p.ResponseLanguage, EffectiveModel: cfg.Model, EffectiveProfileID: id, EffectiveReasoningEffort: effort}
}

func (s *Server) personalChatAgent(c *db.Conversation) *agent.ChatAgent {
	cfg, id, ok := s.personalProfileConfig(c)
	if !ok {
		return nil
	}
	settings := s.personalConversationSettings(c.ID)
	if settings.ReasoningEffort != "" {
		cfg.ReasoningEffort = settings.ReasoningEffort
	}
	prov, err := cfg.NewProviderWithLimiter(s.requestLimiterForProfile(id))
	if err != nil {
		return nil
	}
	prov = llmrec.Wrap(prov, s.m.Database(), cfg.Model, "personal", cfg.ThinkingType, cfg.ReasoningEffort, s.m.LLMRecordEnabled)
	ca := agent.NewChatAgent(prov, cfg.Model, s.m.dir, transcript.NewStore(filepath.Join(s.m.dir, "transcripts")), cfg.CompactionWindow())
	ca.SetProxy(s.m.ProxyAddr(), s.m.ProxyCACert())
	ca.SetWebSearch(s.m.WebSearchOpts())
	ca.SetGuard(s.chatGuard())
	ca.SetNonStreaming(nonStreamingResolver(cfg))
	ca.SetMaxTokens(maxTokensResolver(cfg))
	ca.SetNoaEnabled(s.m.NoaCompactionEnabled)
	return ca
}

func inferPersonalLanguage(message, previous string) string {
	low := strings.ToLower(message)
	if strings.Contains(low, "用英文") || strings.Contains(low, "reply in english") || strings.Contains(low, "respond in english") {
		return "en"
	}
	if strings.Contains(low, "用中文") || strings.Contains(low, "reply in chinese") || strings.Contains(low, "respond in chinese") {
		return "zh"
	}
	if previous != "" {
		return previous
	}
	han, letters := 0, 0
	for _, r := range message {
		if unicode.Is(unicode.Han, r) {
			han++
		}
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' {
			letters++
		}
	}
	if han > 0 {
		return "zh"
	}
	if letters >= 3 {
		return "en"
	}
	return "zh"
}

// The snapshot deliberately contains no API key. Credentials stay referenced by
// profile ID; model, endpoint and inference settings are frozen for this run.

func (s *Server) updatePersonalProfile(c *db.Conversation, profile *int64, effort, language string) error {
	tx, err := s.m.pg.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	result, err := tx.Exec(`UPDATE conversations SET llm_profile_id=$2,updated_at=(strftime('%Y-%m-%d %H:%M:%f','now')) WHERE id=$1`, c.ID, profile)
	if err != nil {
		return err
	}
	if n, _ := result.RowsAffected(); n != 1 {
		return sql.ErrNoRows
	}
	if _, err = tx.Exec(`INSERT INTO personal_conversation_settings(conversation_id,reasoning_effort,response_language) VALUES($1,$2,$3) ON CONFLICT(conversation_id) DO UPDATE SET reasoning_effort=EXCLUDED.reasoning_effort,response_language=EXCLUDED.response_language,updated_at=(strftime('%Y-%m-%d %H:%M:%f','now'))`, c.ID, effort, language); err != nil {
		return err
	}
	return tx.Commit()
}
