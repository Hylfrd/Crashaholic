package runtime

import "strings"

func (r *Runtime) progress(id, message string) {
	_ = r.P.Emit("progress", id, r.P.Info.MainID, progressText(message))
}
func progressText(message string) string {
	message = strings.Join(strings.Fields(message), " ")
	if len([]rune(message)) > 400 {
		message = string([]rune(message)[:399]) + "…"
	}
	return message
}
