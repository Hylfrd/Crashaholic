package contest

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
)

const ProfileVersion = 1

const (
	TransportHTTP   = "http"
	TransportPython = "python"
)

// Profile is the transport-neutral description consumed by the automatic
// platform runtime. It contains no credential values. A profile describes real
// operations and optional semantic bindings; Runtime never infers a platform
// from its name, package, URL, or response field spelling.
type Profile struct {
	Version               int             `json:"version"`
	Title                 string          `json:"title,omitempty"`
	Transport             string          `json:"transport"`
	Auth                  *ProfileAuth    `json:"auth,omitempty"`
	Credentials           []ProfileSecret `json:"credentials,omitempty"`
	Factory               string          `json:"factory,omitempty"`
	ConstructorPositional []any           `json:"constructor_positional,omitempty"`
	Constructor           map[string]any  `json:"constructor,omitempty"`
	Tools                 []ProfileTool   `json:"tools"`
	Bindings              ProfileBindings `json:"bindings,omitempty"`
}

type ProfileAuth struct {
	In     string `json:"in"`               // header or query
	Name   string `json:"name,omitempty"`   // header/query name
	Secret string `json:"secret,omitempty"` // credential reference; empty uses legacy token_env
	Prefix string `json:"prefix,omitempty"`
}

type ProfileSecret struct {
	Name string `json:"name"`
	Env  string `json:"env"`
}

type ProfileTool struct {
	Tool
	Call ProfileCall `json:"call"`
}

type ProfileCall struct {
	HTTP   *HTTPCall   `json:"http,omitempty"`
	Python *PythonCall `json:"python,omitempty"`
}

type HTTPCall struct {
	Method  string         `json:"method"`
	Path    string         `json:"path"`
	Query   map[string]any `json:"query,omitempty"`
	Headers map[string]any `json:"headers,omitempty"`
	Body    any            `json:"body,omitempty"`
}

type PythonCall struct {
	Method     string         `json:"method,omitempty"`
	Positional []any          `json:"positional,omitempty"`
	Keyword    map[string]any `json:"keyword,omitempty"`
}

type ProfileBindings struct {
	Snapshot   *SnapshotBinding   `json:"snapshot,omitempty"`
	Submission *SubmissionBinding `json:"submission,omitempty"`
	Hint       *HintBinding       `json:"hint,omitempty"`
	Progress   *ProgressBinding   `json:"progress,omitempty"`
}

type SnapshotBinding struct {
	Method         string         `json:"method"`
	Arguments      map[string]any `json:"arguments,omitempty"`
	ItemsPath      string         `json:"items_path,omitempty"`
	IDPath         string         `json:"id_path"`
	NamePath       string         `json:"name_path,omitempty"`
	DifficultyPath string         `json:"difficulty_path,omitempty"`
	HiddenPath     string         `json:"hidden_path,omitempty"`
	NextPath       string         `json:"next_path,omitempty"`
	CursorArgument string         `json:"cursor_argument,omitempty"`
}

type SubmissionBinding struct {
	Method          string         `json:"method"`
	FlagPath        string         `json:"flag_path"`
	ChallengePath   string         `json:"challenge_path,omitempty"`
	Constants       map[string]any `json:"constants,omitempty"`
	VerdictPath     string         `json:"verdict_path,omitempty"`
	AcceptedValues  []string       `json:"accepted_values,omitempty"`
	RejectedValues  []string       `json:"rejected_values,omitempty"`
	DuplicateValues []string       `json:"duplicate_values,omitempty"`
}

type HintBinding struct {
	Method        string         `json:"method"`
	ChallengePath string         `json:"challenge_path"`
	Constants     map[string]any `json:"constants,omitempty"`
	CostType      string         `json:"cost_type,omitempty"`
	CostValue     int            `json:"cost_value,omitempty"`
	CostScope     string         `json:"cost_scope,omitempty"`
	CostNote      string         `json:"cost_note,omitempty"`
}

type ProgressBinding struct {
	FlagCount        string `json:"flag_count,omitempty"`
	CorrectFlagCount string `json:"correct_flag_count,omitempty"`
	Completed        string `json:"completed,omitempty"`
	Score            string `json:"score,omitempty"`
	TotalScore       string `json:"total_score,omitempty"`
}

var (
	profileIdentifier = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.-]{0,127}$`)
	pythonFactory     = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.]*:[A-Za-z_][A-Za-z0-9_.]*$`)
	profileEnvName    = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)
)

func (p *Profile) Normalize() {
	p.Title = strings.TrimSpace(p.Title)
	p.Transport = strings.ToLower(strings.TrimSpace(p.Transport))
	if p.Auth != nil {
		p.Auth.In = strings.ToLower(strings.TrimSpace(p.Auth.In))
		p.Auth.Name = strings.TrimSpace(p.Auth.Name)
	}
	for i := range p.Tools {
		p.Tools[i].Name = strings.TrimSpace(p.Tools[i].Name)
		p.Tools[i].Description = strings.TrimSpace(p.Tools[i].Description)
		if p.Tools[i].InputSchema == nil {
			p.Tools[i].InputSchema = map[string]any{"type": "object", "properties": map[string]any{}}
		}
		if p.Tools[i].Call.HTTP != nil {
			p.Tools[i].Call.HTTP.Method = strings.ToUpper(strings.TrimSpace(p.Tools[i].Call.HTTP.Method))
			p.Tools[i].Call.HTTP.Path = strings.TrimSpace(p.Tools[i].Call.HTTP.Path)
		}
		if p.Tools[i].Call.Python != nil {
			p.Tools[i].Call.Python.Method = strings.TrimSpace(p.Tools[i].Call.Python.Method)
		}
	}
}

func (p Profile) Validate() error {
	if p.Version != ProfileVersion {
		return fmt.Errorf("platform profile version must be %d", ProfileVersion)
	}
	if p.Transport != TransportHTTP && p.Transport != TransportPython {
		return errors.New("platform profile transport must be http or python")
	}
	if len(p.Title) > 256 {
		return errors.New("platform profile title exceeds 256 bytes")
	}
	if len(p.Tools) == 0 || len(p.Tools) > 128 {
		return errors.New("platform profile must define between 1 and 128 tools")
	}
	if len(mustJSON(p)) > 1<<20 {
		return errors.New("platform profile is larger than 1 MiB")
	}
	if p.Auth != nil {
		if p.Auth.In != "header" && p.Auth.In != "query" {
			return errors.New("profile auth.in must be header or query")
		}
		if p.Auth.Name == "" || strings.ContainsAny(p.Auth.Name, "\r\n\x00") {
			return errors.New("profile auth.name is required and must be one line")
		}
	}
	credentials := map[string]bool{}
	for _, secret := range p.Credentials {
		if !profileIdentifier.MatchString(secret.Name) || !profileEnvName.MatchString(secret.Env) {
			return errors.New("profile credentials require a valid name and environment variable")
		}
		if credentials[secret.Name] {
			return fmt.Errorf("duplicate profile credential %q", secret.Name)
		}
		credentials[secret.Name] = true
	}
	if p.Auth != nil && p.Auth.Secret != "" && !credentials[p.Auth.Secret] {
		return errors.New("profile auth.secret is not declared in credentials")
	}
	for key, value := range p.Constructor {
		if err := validateTemplate(value, map[string]any{}, credentials); err != nil {
			return fmt.Errorf("constructor %q: %w", key, err)
		}
		if hasTemplateNode(value, "$arg") {
			return fmt.Errorf("constructor %q cannot reference operation inputs", key)
		}
	}
	for i, value := range p.ConstructorPositional {
		if err := validateTemplate(value, map[string]any{}, credentials); err != nil {
			return fmt.Errorf("constructor_positional[%d]: %w", i, err)
		}
		if hasTemplateNode(value, "$arg") {
			return fmt.Errorf("constructor_positional[%d] cannot reference operation inputs", i)
		}
	}
	if p.Transport == TransportHTTP {
		if p.Factory != "" || len(p.Constructor) != 0 || len(p.ConstructorPositional) != 0 {
			return errors.New("http profile cannot define a python factory")
		}
	} else {
		if p.Factory == "" {
			return errors.New("python profile requires a module:attribute factory")
		}
		if !pythonFactory.MatchString(p.Factory) {
			return errors.New("python factory must use module:attribute syntax")
		}
	}
	seen := make(map[string]bool, len(p.Tools))
	for i, item := range p.Tools {
		if !profileIdentifier.MatchString(item.Name) {
			return fmt.Errorf("tool %d has an invalid name", i+1)
		}
		if seen[item.Name] {
			return fmt.Errorf("duplicate platform tool %q", item.Name)
		}
		seen[item.Name] = true
		if item.Description == "" || len(item.Description) > 4096 {
			return fmt.Errorf("tool %q needs a description of at most 4096 bytes", item.Name)
		}
		if item.InputSchema["type"] != "object" {
			return fmt.Errorf("tool %q input_schema must describe an object", item.Name)
		}
		if len(mustJSON(item.InputSchema)) > 64<<10 {
			return fmt.Errorf("tool %q input_schema exceeds 64 KiB", item.Name)
		}
		if err := item.validateCall(p.Transport, credentials); err != nil {
			return fmt.Errorf("tool %q: %w", item.Name, err)
		}
	}
	if p.Bindings.Snapshot != nil {
		if err := p.validateBindingMethod(p.Bindings.Snapshot.Method, true); err != nil {
			return fmt.Errorf("snapshot binding: %w", err)
		}
		if p.Bindings.Snapshot.IDPath == "" {
			return errors.New("snapshot binding requires id_path")
		}
	}
	if p.Bindings.Submission != nil {
		if err := p.validateBindingMethod(p.Bindings.Submission.Method, false); err != nil {
			return fmt.Errorf("submission binding: %w", err)
		}
		if p.Bindings.Submission.FlagPath == "" {
			return errors.New("submission binding requires flag_path")
		}
	}
	if p.Bindings.Hint != nil {
		if err := p.validateBindingMethod(p.Bindings.Hint.Method, false); err != nil {
			return fmt.Errorf("hint binding: %w", err)
		}
		if p.Bindings.Hint.Method == p.Bindings.SubmissionMethod() {
			return errors.New("submission and hint bindings must use different tools")
		}
	}
	return nil
}

func (b ProfileBindings) SubmissionMethod() string {
	if b.Submission == nil {
		return ""
	}
	return b.Submission.Method
}

func (p Profile) validateBindingMethod(name string, readOnly bool) error {
	t, ok := p.Tool(name)
	if !ok {
		return fmt.Errorf("method %q is not in the profile", name)
	}
	isReadOnly := t.Annotations["readOnlyHint"] == true
	if readOnly && (!isReadOnly || t.Annotations["destructiveHint"] == true) {
		return fmt.Errorf("method %q must declare readOnlyHint=true", name)
	}
	if !readOnly && isReadOnly {
		return fmt.Errorf("method %q is marked read-only", name)
	}
	return nil
}

func (p Profile) Tool(name string) (ProfileTool, bool) {
	for _, item := range p.Tools {
		if item.Name == name {
			return item, true
		}
	}
	return ProfileTool{}, false
}

func (t ProfileTool) validateCall(transport string, credentials map[string]bool) error {
	if transport == TransportHTTP {
		if t.Call.HTTP == nil || t.Call.Python != nil {
			return errors.New("tool must contain exactly one http call")
		}
		method := t.Call.HTTP.Method
		if !slices.Contains([]string{"GET", "POST", "PUT", "PATCH", "DELETE", "HEAD"}, method) {
			return errors.New("unsupported HTTP method")
		}
		path := t.Call.HTTP.Path
		if !strings.HasPrefix(path, "/") || strings.HasPrefix(path, "//") || strings.ContainsAny(path, "\r\n\x00\\") {
			return errors.New("HTTP path must be an absolute service-relative path")
		}
		if _, err := url.Parse(path); err != nil {
			return errors.New("invalid HTTP path")
		}
		if !strings.Contains(path, "{") && strings.Contains(path, "}") {
			return errors.New("invalid path template")
		}
		if props, ok := t.InputSchema["properties"].(map[string]any); ok {
			for _, match := range templateArgument.FindAllStringSubmatch(path, -1) {
				if _, exists := props[match[1]]; !exists {
					return fmt.Errorf("HTTP path references unknown input %q", match[1])
				}
			}
		}
		for _, value := range []any{t.Call.HTTP.Query, t.Call.HTTP.Headers, t.Call.HTTP.Body} {
			if err := validateTemplate(value, t.InputSchema, credentials); err != nil {
				return err
			}
			if containsConnectionToken(value) {
				return errors.New("HTTP template cannot use $connection token; declare the credential in top-level auth")
			}
		}
	} else {
		if t.Call.Python == nil || t.Call.HTTP != nil {
			return errors.New("tool must contain exactly one python call")
		}
		if t.Call.Python.Method != "" && !profileIdentifier.MatchString(t.Call.Python.Method) {
			return errors.New("invalid python method")
		}
		for _, value := range []any{t.Call.Python.Positional, t.Call.Python.Keyword} {
			if err := validateTemplate(value, t.InputSchema, credentials); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateTemplate(value any, schema map[string]any, credentials map[string]bool) error {
	switch v := value.(type) {
	case map[string]any:
		if raw, ok := v["$arg"]; ok && len(v) == 1 {
			name, ok := raw.(string)
			if !ok || name == "" {
				return errors.New("template $arg must name an input field")
			}
			if props, ok := schema["properties"].(map[string]any); ok && len(props) != 0 {
				if _, exists := props[name]; !exists {
					return fmt.Errorf("template references unknown input %q", name)
				}
			}
			return nil
		}
		if raw, ok := v["$secret"]; ok && len(v) == 1 {
			name, ok := raw.(string)
			if !ok || !credentials[name] {
				return errors.New("template $secret must reference a declared credential")
			}
			return nil
		}
		if raw, ok := v["$connection"]; ok && len(v) == 1 {
			name, ok := raw.(string)
			if !ok || name != "endpoint" && name != "token" {
				return errors.New("template $connection must be endpoint or token")
			}
			return nil
		}
		for _, child := range v {
			if err := validateTemplate(child, schema, credentials); err != nil {
				return err
			}
		}
	case []any:
		for _, child := range v {
			if err := validateTemplate(child, schema, credentials); err != nil {
				return err
			}
		}
	}
	return nil
}

func hasTemplateNode(value any, key string) bool {
	switch v := value.(type) {
	case map[string]any:
		if _, ok := v[key]; ok {
			return true
		}
		for _, child := range v {
			if hasTemplateNode(child, key) {
				return true
			}
		}
	case []any:
		for _, child := range v {
			if hasTemplateNode(child, key) {
				return true
			}
		}
	}
	return false
}

func mustJSON(value any) []byte {
	raw, _ := json.Marshal(value)
	return raw
}
