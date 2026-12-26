package agent

func ValidProjectRole(role string) bool {
	switch role {
	case "main", "writeup", "triage", "command", "solver", "gpt_helper", "gemini_helper":
		return true
	}
	return false
}
