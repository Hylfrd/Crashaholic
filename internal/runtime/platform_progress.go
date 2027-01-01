package runtime

func (r *Engine) canonicalProgressData(server string, data map[string]any) map[string]any {
	if data == nil || server == "" {
		return data
	}
	profile, ok, err := r.platformProfile(server)
	if err != nil || !ok || profile.Bindings.Progress == nil {
		return data
	}
	out := make(map[string]any, len(data)+5)
	for key, value := range data {
		out[key] = value
	}
	binding := profile.Bindings.Progress
	copy := func(target, path string) {
		if path == "" {
			return
		}
		if value, err := jsonPointer(data, path); err == nil {
			out[target] = value
		}
	}
	copy("flag_count", binding.FlagCount)
	copy("correct_flag_count", binding.CorrectFlagCount)
	copy("is_completed", binding.Completed)
	copy("cumulative_score", binding.Score)
	copy("total_score", binding.TotalScore)
	return out
}
