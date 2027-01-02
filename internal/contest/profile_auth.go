package contest

import (
	"fmt"
	"strings"
)

type profileAuthPlacement struct {
	In   string
	Name string
}

// CanonicalizeHTTPAuth upgrades legacy HTTP profiles that placed the platform
// token inside per-call header/query templates. The runtime only performs
// authentication through the top-level Auth declaration; accepting the old
// shape would otherwise save a profile whose every call fails at runtime.
//
// A token template is unambiguous when it uses {"$connection":"token"}.
// A {"$arg":"token"} header/query value is migrated only when the argument is
// used nowhere else in that operation and both the field and its name look
// authentication-related. Anything ambiguous is left for Validate to reject
// instead of guessing.
func (p *Profile) CanonicalizeHTTPAuth() error {
	if p.Transport != TransportHTTP {
		return nil
	}
	type toolAuth struct {
		placement profileAuthPlacement
		arg       string
	}
	toolRefs := make([]map[string]toolAuth, len(p.Tools))
	placements := map[string]profileAuthPlacement{}
	for i := range p.Tools {
		call := p.Tools[i].Call.HTTP
		if call == nil {
			continue
		}
		refs := map[string]toolAuth{}
		scan := func(in string, values map[string]any) {
			for name, raw := range values {
				if isConnectionTokenTemplate(raw) {
					place := profileAuthPlacement{In: in, Name: name}
					refs[in+"\x00"+name] = toolAuth{placement: place}
					placements[in+"\x00"+strings.ToLower(name)] = place
					continue
				}
				arg, ok := singleArgTemplate(raw)
				if !ok || !authLikeName(name) || !authLikeName(arg) {
					continue
				}
				if templateArgUses(&p.Tools[i], arg, in, name) != 0 {
					continue
				}
				place := profileAuthPlacement{In: in, Name: name}
				refs[in+"\x00"+name] = toolAuth{placement: place, arg: arg}
				placements[in+"\x00"+strings.ToLower(name)] = place
			}
		}
		scan("header", call.Headers)
		scan("query", call.Query)
		toolRefs[i] = refs
	}
	if len(placements) == 0 {
		return nil
	}
	if len(placements) > 1 {
		names := make([]string, 0, len(placements))
		for _, place := range placements {
			names = append(names, place.In+" "+place.Name)
		}
		return fmt.Errorf("HTTP profile 在模板中使用了多个认证位置（%s）；请改用顶层 auth 字段统一声明", strings.Join(names, "、"))
	}
	var place profileAuthPlacement
	for _, chosen := range placements {
		place = chosen
	}
	if p.Auth != nil {
		if p.Auth.In != place.In || !strings.EqualFold(strings.TrimSpace(p.Auth.Name), strings.TrimSpace(place.Name)) {
			return fmt.Errorf("HTTP profile 的顶层 auth（%s %s）与模板中的认证位置（%s %s）不一致",
				p.Auth.In, p.Auth.Name, place.In, place.Name)
		}
	} else {
		p.Auth = &ProfileAuth{In: place.In, Name: place.Name}
	}
	for i := range p.Tools {
		refs := toolRefs[i]
		call := p.Tools[i].Call.HTTP
		if call == nil || len(refs) == 0 {
			continue
		}
		for _, ref := range refs {
			if ref.placement.In == "header" {
				delete(call.Headers, ref.placement.Name)
			} else {
				delete(call.Query, ref.placement.Name)
			}
			if ref.arg != "" {
				removeSchemaProperty(p.Tools[i].InputSchema, ref.arg)
			}
		}
		if len(call.Headers) == 0 {
			call.Headers = nil
		}
		if len(call.Query) == 0 {
			call.Query = nil
		}
	}
	return nil
}

func isConnectionTokenTemplate(value any) bool {
	object, ok := value.(map[string]any)
	if !ok || len(object) != 1 {
		return false
	}
	name, ok := object["$connection"].(string)
	return ok && name == "token"
}

func singleArgTemplate(value any) (string, bool) {
	object, ok := value.(map[string]any)
	if !ok || len(object) != 1 {
		return "", false
	}
	name, ok := object["$arg"].(string)
	return name, ok && name != ""
}

func authLikeName(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	compact := strings.NewReplacer("_", "", "-", "", ".", "").Replace(lower)
	for _, marker := range []string{"token", "authorization", "apikey", "accesskey", "secret"} {
		if strings.Contains(compact, marker) {
			return true
		}
	}
	return false
}

// templateArgUses counts references to arg in one HTTP operation while
// ignoring the header/query entry currently being tested as an auth template.
func templateArgUses(tool *ProfileTool, arg, skipIn, skipName string) int {
	call := tool.Call.HTTP
	if call == nil {
		return 0
	}
	total := 0
	for _, match := range templateArgument.FindAllStringSubmatch(call.Path, -1) {
		if match[1] == arg {
			total++
		}
	}
	for name, value := range call.Query {
		if skipIn == "query" && name == skipName {
			continue
		}
		total += templateArgCount(value, arg)
	}
	for name, value := range call.Headers {
		if skipIn == "header" && name == skipName {
			continue
		}
		total += templateArgCount(value, arg)
	}
	total += templateArgCount(call.Body, arg)
	return total
}

func templateArgCount(value any, arg string) int {
	switch v := value.(type) {
	case map[string]any:
		if raw, ok := v["$arg"].(string); ok && len(v) == 1 {
			if raw == arg {
				return 1
			}
			return 0
		}
		total := 0
		for _, child := range v {
			total += templateArgCount(child, arg)
		}
		return total
	case []any:
		total := 0
		for _, child := range v {
			total += templateArgCount(child, arg)
		}
		return total
	default:
		return 0
	}
}

func removeSchemaProperty(schema map[string]any, name string) {
	if schema == nil {
		return
	}
	if props, ok := schema["properties"].(map[string]any); ok {
		delete(props, name)
	}
	switch required := schema["required"].(type) {
	case []any:
		kept := make([]any, 0, len(required))
		for _, raw := range required {
			if text, ok := raw.(string); ok && text == name {
				continue
			}
			kept = append(kept, raw)
		}
		if len(kept) == 0 {
			delete(schema, "required")
		} else {
			schema["required"] = kept
		}
	case []string:
		kept := make([]string, 0, len(required))
		for _, text := range required {
			if text != name {
				kept = append(kept, text)
			}
		}
		if len(kept) == 0 {
			delete(schema, "required")
		} else {
			schema["required"] = kept
		}
	}
}

// containsConnectionToken reports whether a template reads the legacy raw
// connection token. HTTP runtime only exposes endpoint through $connection;
// authentication must go through Profile.Auth.
func containsConnectionToken(value any) bool {
	switch v := value.(type) {
	case map[string]any:
		if raw, ok := v["$connection"].(string); ok && len(v) == 1 && raw == "token" {
			return true
		}
		for _, child := range v {
			if containsConnectionToken(child) {
				return true
			}
		}
	case []any:
		for _, child := range v {
			if containsConnectionToken(child) {
				return true
			}
		}
	}
	return false
}
