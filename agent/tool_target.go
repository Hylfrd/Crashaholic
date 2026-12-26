package agent

import (
	"encoding/json"
	"strings"

	actool "github.com/Autumn-27/norma/tool"
)

// toolTarget resolves Norma's deferred-tool wrapper to the real wire method
// and parameters used for activity reporting and tool identity.
func toolTarget(name string, input []byte) (string, []byte) {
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
