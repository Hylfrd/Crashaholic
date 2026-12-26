package auto

import "testing"

func TestEventDifficultyIsNormalizedForEnvironmentPriority(t *testing.T) {
	cases := []struct {
		name string
		data map[string]any
		want string
	}{
		{"missing", nil, ""},
		{"string easy", map[string]any{"difficulty": "Easy"}, "easy"},
		{"chinese medium", map[string]any{"difficulty": "中等"}, "medium"},
		{"hard nested", map[string]any{"difficulty": map[string]any{"name": "Hard"}}, "hard"},
		{"numeric one", map[string]any{"difficulty": float64(1)}, "easy"},
		{"numeric two", map[string]any{"difficulty": float64(2)}, "medium"},
		{"numeric three", map[string]any{"difficulty": float64(3)}, "hard"},
		{"level fallback", map[string]any{"level": "hard"}, "hard"},
		{"unknown stays empty", map[string]any{"difficulty": "unrated"}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := eventDifficulty(tc.data); got != tc.want {
				t.Fatalf("eventDifficulty(%v) = %q, want %q", tc.data, got, tc.want)
			}
		})
	}
}
