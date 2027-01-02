package runtime

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Hylfrd/Crashaholic/internal/contest"
	"github.com/Hylfrd/Crashaholic/internal/settings"
)

func (r *Engine) platformProfile(server string) (contest.Profile, bool, error) {
	path, pathErr := r.globalPlatformProfilePath(server)
	if pathErr != nil {
		return contest.Profile{}, false, pathErr
	}
	if file, readErr := os.ReadFile(path); readErr == nil {
		profile, digest, parseErr := loadPlatformProfile(server, file)
		if parseErr != nil {
			return contest.Profile{}, false, fmt.Errorf("共享平台 profile 无效：%w", parseErr)
		}
		var localDigest string
		localErr := r.P.DB.QueryRow("SELECT digest FROM platform_profiles WHERE server=?", server).Scan(&localDigest)
		if localErr != nil && !errors.Is(localErr, sql.ErrNoRows) {
			return contest.Profile{}, false, localErr
		}
		if localErr != nil || localDigest != digest {
			if saveErr := r.savePlatformProfile(server, profile, digest); saveErr != nil {
				return contest.Profile{}, false, saveErr
			}
		}
		return profile, true, nil
	} else if !errors.Is(readErr, os.ErrNotExist) {
		return contest.Profile{}, false, readErr
	}
	var raw string
	err := r.P.DB.QueryRow("SELECT profile FROM platform_profiles WHERE server=?", server).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return contest.Profile{}, false, nil
	}
	if err != nil {
		return contest.Profile{}, false, err
	}
	profile, _, parseErr := decodePlatformProfile(server, []byte(raw), false)
	if parseErr != nil {
		return contest.Profile{}, false, fmt.Errorf("保存的平台 profile 无效：%w（请由 Main 重新生成）", parseErr)
	}
	return profile, true, nil
}

func (r *Engine) platformVersion(server string) string {
	kind, id := settings.SplitPlatformKey(server)
	if kind == settings.AccessAdapter {
		record, ok, err := r.activeAdapter(id)
		if err != nil || !ok {
			return "adapter:missing"
		}
		return record.Digest
	}
	if kind == settings.AccessAPI || kind == settings.AccessSDK {
		if _, configured, err := r.platformProfile(server); err != nil || !configured {
			return "profile:missing"
		}
		var digest string
		if err := r.P.DB.QueryRow("SELECT digest FROM platform_profiles WHERE server=?", server).Scan(&digest); err == nil {
			return digest
		}
		return "profile:missing"
	}
	r.mu.Lock()
	cfg := r.Config
	r.mu.Unlock()
	var value any
	if serverConfig, ok := cfg.Servers[id]; ok {
		value = []any{serverConfig.URL, serverConfig.Command, serverConfig.Args, serverConfig.TokenEnv}
	}
	raw, _ := json.Marshal(value)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:12])
}

func parsePlatformProfile(server string, raw []byte) (contest.Profile, string, error) {
	return decodePlatformProfile(server, raw, true)
}

// loadPlatformProfile intentionally skips semantic binding validation so an
// existing project with a bad submission/hint binding still loads and lets
// Main inspect and repair it instead of deadlocking every platform operation.
func loadPlatformProfile(server string, raw []byte) (contest.Profile, string, error) {
	return decodePlatformProfile(server, raw, false)
}

func decodePlatformProfile(server string, raw []byte, enforceBindings bool) (contest.Profile, string, error) {
	if len(bytes.TrimSpace(raw)) == 0 || len(raw) > 1<<20 {
		return contest.Profile{}, "", errors.New("platform profile 必须是 1 字节到 1 MiB 的 JSON")
	}
	var profile contest.Profile
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&profile); err != nil {
		return contest.Profile{}, "", fmt.Errorf("platform profile JSON 无效：%w", err)
	}
	if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
		return contest.Profile{}, "", errors.New("platform profile 包含额外内容")
	}
	profile.Normalize()
	if err := profile.CanonicalizeHTTPAuth(); err != nil {
		return contest.Profile{}, "", err
	}
	canonicalizeProfileBindings(&profile)
	if err := profile.Validate(); err != nil {
		return contest.Profile{}, "", err
	}
	kind, _ := settings.SplitPlatformKey(server)
	if kind == settings.AccessAPI && profile.Transport != contest.TransportHTTP {
		return contest.Profile{}, "", errors.New("API 接入必须使用 http transport")
	}
	if kind == settings.AccessSDK && profile.Transport != contest.TransportPython {
		return contest.Profile{}, "", errors.New("SDK 接入必须使用 python transport")
	}
	if enforceBindings {
		if err := validateProfileBindings(profile); err != nil {
			return contest.Profile{}, "", err
		}
	} else if err := validateSnapshotBinding(profile); err != nil {
		return contest.Profile{}, "", err
	}
	canonical, err := json.Marshal(profile)
	if err != nil {
		return contest.Profile{}, "", err
	}
	sum := sha256.Sum256(canonical)
	return profile, hex.EncodeToString(sum[:]), nil
}

// canonicalizeProfileBindings fills an unambiguous submission challenge_path.
// When the profile already declares the snapshot id at /unique_code and the
// submit schema requires the same unique_code without another source, using
// that declared id as the submission challenge argument is structural, not a
// platform-name guess. Anything less exact is left for validation to reject.
func canonicalizeProfileBindings(profile *contest.Profile) {
	snapshot := profile.Bindings.Snapshot
	submission := profile.Bindings.Submission
	if snapshot == nil || submission == nil || submission.ChallengePath != "" {
		return
	}
	tokens, err := pointerTokens(snapshot.IDPath)
	if err != nil || len(tokens) == 0 {
		return
	}
	root := tokens[0]
	def, ok := profile.Tool(submission.Method)
	if !ok {
		return
	}
	props, _ := def.InputSchema["properties"].(map[string]any)
	if _, exists := props[root]; !exists {
		return
	}
	required := false
	for _, name := range requiredFields(def.Tool) {
		if name == root {
			required = true
			break
		}
	}
	if !required {
		return
	}
	covered := map[string]bool{}
	addPointerRoot(covered, submission.FlagPath)
	for key := range submission.Constants {
		covered[key] = true
	}
	if covered[root] {
		return
	}
	submission.ChallengePath = "/" + strings.NewReplacer("~", "~0", "/", "~1").Replace(root)
}

func validateProfileBindings(profile contest.Profile) error {
	if err := validateSnapshotBinding(profile); err != nil {
		return err
	}
	if binding := profile.Bindings.Submission; binding != nil {
		def, _ := profile.Tool(binding.Method)
		if err := validateInputPointer(def.Tool, binding.FlagPath, "flag_path"); err != nil {
			return err
		}
		if binding.ChallengePath != "" {
			if binding.ChallengePath == binding.FlagPath {
				return errors.New("submission challenge_path cannot equal flag_path")
			}
			if err := validateInputPointer(def.Tool, binding.ChallengePath, "challenge_path"); err != nil {
				return err
			}
		}
		if err := validateVerdictSides(binding.AcceptedValues, binding.RejectedValues); err != nil {
			return err
		}
		if err := validateVerdictSides(binding.AcceptedValues, binding.DuplicateValues); err != nil {
			return err
		}
		if err := validateVerdictSides(binding.RejectedValues, binding.DuplicateValues); err != nil {
			return err
		}
		if binding.VerdictPath != "" {
			if _, err := pointerTokens(binding.VerdictPath); err != nil {
				return errors.New("submission verdict_path must be a JSON Pointer")
			}
		} else if len(binding.AcceptedValues)+len(binding.RejectedValues) != 0 {
			return errors.New("submission accepted/rejected values require verdict_path")
		}
		covered := map[string]bool{}
		addPointerRoot(covered, binding.FlagPath)
		addPointerRoot(covered, binding.ChallengePath)
		for key := range binding.Constants {
			covered[key] = true
		}
		if err := validateRequiredInputCoverage(def.Tool, covered, "submission"); err != nil {
			return err
		}
		for _, path := range []string{binding.FlagPath, binding.ChallengePath} {
			if path == "" {
				continue
			}
			if tokens, err := pointerTokens(path); err == nil && len(tokens) > 0 {
				if _, conflict := binding.Constants[tokens[0]]; conflict {
					return fmt.Errorf("submission %s 的顶层字段与 constants 冲突", path)
				}
			}
		}
	}
	if binding := profile.Bindings.Hint; binding != nil {
		def, _ := profile.Tool(binding.Method)
		if err := validateInputPointer(def.Tool, binding.ChallengePath, "challenge_path"); err != nil {
			return err
		}
		if binding.Method == profile.Bindings.SubmissionMethod() {
			return errors.New("submission and hint cannot bind the same tool")
		}
		covered := map[string]bool{}
		addPointerRoot(covered, binding.ChallengePath)
		for key := range binding.Constants {
			covered[key] = true
		}
		if err := validateRequiredInputCoverage(def.Tool, covered, "hint"); err != nil {
			return err
		}
		if tokens, err := pointerTokens(binding.ChallengePath); err == nil && len(tokens) > 0 {
			if _, conflict := binding.Constants[tokens[0]]; conflict {
				return errors.New("hint challenge_path 的顶层字段与 constants 冲突")
			}
		}
		costType := strings.TrimSpace(binding.CostType)
		if costType == "" {
			costType = "unknown"
		}
		switch costType {
		case "unknown":
			if binding.CostValue != 0 || binding.CostScope != "" {
				return errors.New("unknown hint cost must use cost_value=0 and empty cost_scope")
			}
		case "none":
			if binding.CostValue != 0 {
				return errors.New("free hint must use cost_value=0")
			}
		case "fixed":
			if binding.CostValue < 0 || binding.CostScope == "" {
				return errors.New("fixed hint cost requires a non-negative value and cost_scope")
			}
		case "percent":
			if binding.CostValue < 1 || binding.CostValue > 100 || binding.CostScope == "" {
				return errors.New("percent hint cost requires 1-100 and cost_scope")
			}
		default:
			return errors.New("hint cost_type must be unknown, none, fixed, or percent")
		}
	}
	if binding := profile.Bindings.Progress; binding != nil {
		for _, path := range []string{binding.FlagCount, binding.CorrectFlagCount, binding.Completed, binding.Score, binding.TotalScore} {
			if path != "" {
				if _, err := pointerTokens(path); err != nil {
					return errors.New("progress binding paths must be JSON Pointers")
				}
			}
		}
	}
	return nil
}

func validateSnapshotBinding(profile contest.Profile) error {
	binding := profile.Bindings.Snapshot
	if binding == nil {
		return nil
	}
	def, ok := profile.Tool(binding.Method)
	if !ok || def.Annotations["readOnlyHint"] != true {
		return errors.New("snapshot source must bind a read-only profile tool")
	}
	for label, path := range map[string]string{
		"items_path": binding.ItemsPath, "id_path": binding.IDPath,
		"name_path": binding.NamePath, "difficulty_path": binding.DifficultyPath,
		"hidden_path": binding.HiddenPath,
		"next_path":   binding.NextPath,
	} {
		if path == "" {
			continue
		}
		if _, err := pointerTokens(path); err != nil {
			return fmt.Errorf("snapshot %s must be a JSON Pointer", label)
		}
	}
	if binding.NextPath != "" && binding.CursorArgument == "" {
		return errors.New("snapshot next_path requires cursor_argument")
	}
	covered := map[string]bool{}
	for key := range binding.Arguments {
		covered[key] = true
	}
	if binding.CursorArgument != "" {
		covered[binding.CursorArgument] = true
	}
	if err := validateRequiredInputCoverage(def.Tool, covered, "snapshot"); err != nil {
		return err
	}
	if props, ok := def.InputSchema["properties"].(map[string]any); ok && len(props) > 0 {
		for key := range binding.Arguments {
			if _, exists := props[key]; !exists {
				return fmt.Errorf("snapshot arguments 引用了方法 %q 输入 schema 中不存在的字段 %q", binding.Method, key)
			}
		}
	}
	return nil
}

func addPointerRoot(set map[string]bool, path string) {
	if strings.TrimSpace(path) == "" {
		return
	}
	if tokens, err := pointerTokens(path); err == nil && len(tokens) > 0 {
		set[tokens[0]] = true
	}
}

// validateRequiredInputCoverage catches a binding whose bound method needs
// model-supplied arguments. Host-driven snapshot, submission and hint calls
// never receive those arguments, so such a binding is guaranteed to fail.
func validateRequiredInputCoverage(def contest.Tool, covered map[string]bool, label string) error {
	for _, name := range requiredFields(def) {
		if covered[name] {
			continue
		}
		var hint string
		switch label {
		case "snapshot":
			hint = "请把固定值写入 snapshot.arguments，或改用无必填参数的只读列表方法"
		case "submission":
			hint = "请用 challenge_path / flag_path / constants 覆盖该字段"
		case "hint":
			hint = "请用 challenge_path / constants 覆盖该字段"
		default:
			hint = "请通过绑定参数覆盖该字段"
		}
		return fmt.Errorf("%s 绑定的方法 %q 需要必填输入 %q，但宿主调用不会从模型参数填充；%s", label, def.Name, name, hint)
	}
	return nil
}

func validateVerdictSides(a, b []string) error {
	seen := map[string]bool{}
	for _, value := range a {
		seen[strings.ToLower(strings.TrimSpace(value))] = true
	}
	for _, value := range b {
		if seen[strings.ToLower(strings.TrimSpace(value))] {
			return errors.New("submission verdict value lists must be disjoint")
		}
	}
	return nil
}

func (r *Engine) savePlatformProfile(server string, profile contest.Profile, digest string) error {
	raw, err := json.Marshal(profile)
	if err != nil {
		return err
	}
	if resolved, resolveErr := r.Config.ResolvePlatform(server); resolveErr == nil && len(resolved.Token) >= 4 &&
		bytes.Contains(raw, []byte(resolved.Token)) {
		return errors.New("platform profile 包含凭据明文；请改为 credentials 环境变量引用")
	}
	for _, reference := range profile.Credentials {
		if resolution, secretErr := settings.ResolveSecret(r.Config.Root, reference.Env); secretErr == nil &&
			len(resolution.Value) >= 4 && bytes.Contains(raw, []byte(resolution.Value)) {
			return errors.New("platform profile 包含凭据明文；请改用 $secret 引用")
		}
	}
	var previousDigest string
	previousErr := r.P.DB.QueryRow("SELECT digest FROM platform_profiles WHERE server=?", server).Scan(&previousDigest)
	changed := previousErr != nil || previousDigest != digest
	if previousErr != nil && !errors.Is(previousErr, sql.ErrNoRows) {
		return previousErr
	}
	tx, err := r.P.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := time.Now().UnixMilli()
	if _, err := tx.Exec(`INSERT INTO platform_profiles(server,profile,digest,updated_ms)
 VALUES(?,?,?,?) ON CONFLICT(server) DO UPDATE SET
 profile=excluded.profile,digest=excluded.digest,updated_ms=excluded.updated_ms`,
		server, string(raw), digest, now); err != nil {
		return err
	}
	if _, err := tx.Exec("DELETE FROM platform_sources WHERE server=?", server); err != nil {
		return err
	}
	if changed {
		if _, err := tx.Exec("DELETE FROM platform_snapshot_seen WHERE server=?", server); err != nil {
			return err
		}
		if _, err := tx.Exec("UPDATE platform_sync SET cursor='',last_error='',updated_ms=? WHERE server=?", now, server); err != nil {
			return err
		}
	}
	if binding := profile.Bindings.Snapshot; binding != nil {
		args, _ := json.Marshal(binding.Arguments)
		if binding.Arguments == nil {
			args = []byte("{}")
		}
		if _, err := tx.Exec(`INSERT INTO platform_sources
 (server,method,arguments,items_path,id_path,name_path,difficulty_path,hidden_path,next_path,cursor_argument,updated_ms)
 VALUES(?,?,?,?,?,?,?,?,?,?,?)`, server, binding.Method, string(args), binding.ItemsPath,
			binding.IDPath, binding.NamePath, binding.DifficultyPath, binding.HiddenPath, binding.NextPath,
			binding.CursorArgument, now); err != nil {
			return err
		}
	}
	if _, err := tx.Exec("DELETE FROM submission_bindings WHERE server=?", server); err != nil {
		return err
	}
	if binding := profile.Bindings.Submission; binding != nil {
		constants, _ := json.Marshal(binding.Constants)
		if binding.Constants == nil {
			constants = []byte("{}")
		}
		accepted, _ := json.Marshal(binding.AcceptedValues)
		rejected, _ := json.Marshal(binding.RejectedValues)
		duplicate, _ := json.Marshal(binding.DuplicateValues)
		if _, err := tx.Exec(`INSERT INTO submission_bindings
 (server,method,flag_path,challenge_path,constants,verdict_path,accepted_values,rejected_values,duplicate_values,updated_ms)
 VALUES(?,?,?,?,?,?,?,?,?,?)`, server, binding.Method, binding.FlagPath, binding.ChallengePath,
			string(constants), binding.VerdictPath, string(accepted), string(rejected), string(duplicate), now); err != nil {
			return err
		}
	}
	if _, err := tx.Exec("DELETE FROM hint_bindings WHERE server=?", server); err != nil {
		return err
	}
	if binding := profile.Bindings.Hint; binding != nil {
		constants, _ := json.Marshal(binding.Constants)
		if binding.Constants == nil {
			constants = []byte("{}")
		}
		costType := strings.TrimSpace(binding.CostType)
		if costType == "" {
			costType = "unknown"
		}
		if _, err := tx.Exec(`INSERT INTO hint_bindings
 (server,method,challenge_path,constants,cost_type,cost_value,cost_scope,cost_note,updated_ms)
 VALUES(?,?,?,?,?,?,?,?,?)`, server, binding.Method, binding.ChallengePath, string(constants),
			costType, binding.CostValue, binding.CostScope, binding.CostNote, now); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	path, err := r.globalPlatformProfilePath(server)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+"-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if _, err = file.Write(raw); err == nil {
		err = file.Sync()
	}
	if err = errors.Join(err, file.Close()); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}

func (r *Engine) globalPlatformProfilePath(server string) (string, error) {
	return platformProfilePath(r.Config.Root, server)
}

func platformProfilePath(root, server string) (string, error) {
	kind, id := settings.SplitPlatformKey(server)
	if kind != settings.AccessAPI && kind != settings.AccessSDK {
		return "", errors.New("only API and SDK profiles are shared through config")
	}
	name := kind + "_" + id + ".json"
	base := filepath.Join(root, "config", "platform_profiles")
	path := filepath.Join(base, name)
	relative, err := filepath.Rel(base, path)
	if err != nil || filepath.IsAbs(relative) || strings.HasPrefix(relative, "..") || strings.ContainsAny(relative, `\/`) {
		return "", errors.New("invalid platform profile path")
	}
	return path, nil
}

type platformSourceBinding struct {
	Method, ItemsPath, IDPath, NamePath, DifficultyPath, HiddenPath, NextPath, CursorArgument string
	Arguments                                                                                 map[string]any
}

func platformSourceBindingFromContest(binding *contest.SnapshotBinding) platformSourceBinding {
	if binding == nil {
		return platformSourceBinding{}
	}
	arguments := map[string]any{}
	for key, value := range binding.Arguments {
		arguments[key] = value
	}
	return platformSourceBinding{
		Method: binding.Method, ItemsPath: binding.ItemsPath, IDPath: binding.IDPath,
		NamePath: binding.NamePath, DifficultyPath: binding.DifficultyPath, HiddenPath: binding.HiddenPath,
		NextPath: binding.NextPath, CursorArgument: binding.CursorArgument, Arguments: arguments,
	}
}

func (r *Engine) platformSource(server string) (platformSourceBinding, bool, error) {
	var b platformSourceBinding
	var raw string
	err := r.P.DB.QueryRow(`SELECT method,arguments,items_path,id_path,name_path,difficulty_path,hidden_path,next_path,cursor_argument
 FROM platform_sources WHERE server=?`, server).Scan(
		&b.Method, &raw, &b.ItemsPath, &b.IDPath, &b.NamePath, &b.DifficultyPath, &b.HiddenPath, &b.NextPath, &b.CursorArgument,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return b, false, nil
	}
	if err != nil {
		return b, false, err
	}
	if json.Unmarshal([]byte(raw), &b.Arguments) != nil || b.Arguments == nil {
		return b, false, errors.New("保存的平台快照参数无效")
	}
	return b, true, nil
}
