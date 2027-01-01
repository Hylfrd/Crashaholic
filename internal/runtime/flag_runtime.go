package runtime

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"strings"

	"github.com/Hylfrd/Crashaholic/internal/project"
)

func (r *Engine) challengeComplete(challengeID string) (bool, error) {
	if r == nil || r.P == nil {
		return false, nil
	}
	c, err := r.P.Challenge(challengeID)
	if err != nil {
		return false, err
	}
	accepted, err := r.P.AcceptedFlagCount(c.ID, c.Version)
	if err != nil {
		return false, err
	}
	progress, err := r.P.FlagProgress(c.ID, c.Version)
	if errors.Is(err, sql.ErrNoRows) {
		return r.completion(nil, accepted), nil
	}
	if err != nil {
		return false, err
	}
	return r.completion(&progress, accepted), nil
}

func (r *Engine) applySubmissionProgress(flag project.Flag, status string, data map[string]any) error {
	c, err := r.P.Challenge(flag.ChallengeID)
	if err != nil {
		return err
	}
	if options, optionErr := r.Options(); optionErr == nil {
		data = r.canonicalProgressData(options.Server, data)
	}
	progress, progressErr := r.P.FlagProgress(c.ID, c.Version)
	if progressErr != nil && !errors.Is(progressErr, sql.ErrNoRows) {
		return progressErr
	}
	hasProgress := progressErr == nil
	sawMulti := false
	if value, ok := autoInt(data, "flag_count", "total_flag_count", "totalFlagCount"); ok {
		progress.FlagCount, sawMulti = value, true
	}
	if value, ok := autoInt(data, "correct_flag_count", "correctFlagCount"); ok {
		progress.CorrectFlagCount, sawMulti = value, true
	}
	if value, ok := autoInt(data, "cumulative_score", "cumulativeScore"); ok {
		progress.CumulativeScore = value
	}
	if value, ok := autoInt(data, "total_score", "totalScore"); ok {
		progress.TotalScore = value
	}
	if value, ok := autoBool(data, "is_completed", "completed", "complete"); ok {
		progress.IsCompleted, sawMulti = value, true
	}
	if strings.EqualFold(status, "ACCEPTED") && !progress.IsCompleted {
		accepted, countErr := r.P.AcceptedFlagCount(c.ID, c.Version)
		if countErr != nil {
			return countErr
		}
		if accepted > progress.CorrectFlagCount {
			progress.CorrectFlagCount = accepted
		}
		if !sawMulti && !hasProgress {
			// Compatibility for a single-Flag MCP platform that exposes no
			// count or completion fields.
			progress.FlagCount, progress.CorrectFlagCount, progress.IsCompleted = 1, 1, true
		}
	}
	if !hasProgress && !sawMulti {
		return nil
	}
	progress.ChallengeID, progress.Version = c.ID, c.Version
	_, err = r.P.SetFlagProgress(progress)
	return err
}

func (r *Engine) resolveChallenge(id string) (project.Challenge, error) {
	id = strings.TrimSpace(id)
	c, err := r.P.Challenge(id)
	if err == nil {
		return c, nil
	}
	all, listErr := r.P.Challenges()
	if listErr != nil {
		return project.Challenge{}, listErr
	}
	for _, candidate := range all {
		if candidate.ExternalID == id {
			return candidate, nil
		}
	}
	return project.Challenge{}, err
}

// ingestPlatformProgress updates progress from any platform response that
// carries both a challenge identifier and recognized progress fields. Engine
// owns this normalization so Main and solving roles never maintain a second
// progress ledger.
func (r *Engine) ingestPlatformProgress(server string, data any) {
	r.walkPlatformProgress(server, "", data)
}

func (r *Engine) ingestPlatformProgressFor(server, externalID string, data any) {
	r.walkPlatformProgress(server, strings.TrimSpace(externalID), data)
}

func (r *Engine) walkPlatformProgress(server, currentExternalID string, data any) {
	switch value := data.(type) {
	case map[string]any:
		value = r.canonicalProgressData(server, value)
		if externalID := platformExternalID(value); externalID != "" {
			currentExternalID = externalID
		}
		if currentExternalID != "" {
			if progress, ok := platformProgressObject(value); ok {
				if c, err := r.challengeByExternalID(server, currentExternalID); err == nil {
					_ = r.applyPlatformProgress(c, progress)
				}
			}
		}
		for _, nested := range value {
			r.walkPlatformProgress(server, currentExternalID, nested)
		}
	case []any:
		for _, nested := range value {
			r.walkPlatformProgress(server, currentExternalID, nested)
		}
	}
}

func (r *Engine) challengeByExternalID(server, externalID string) (project.Challenge, error) {
	all, err := r.P.Challenges()
	if err != nil {
		return project.Challenge{}, err
	}
	for _, candidate := range all {
		if candidate.Source == server && candidate.ExternalID == externalID {
			return candidate, nil
		}
	}
	return project.Challenge{}, sql.ErrNoRows
}

func platformExternalID(data map[string]any) string {
	for _, key := range []string{"unique_code", "external_id", "challenge_id"} {
		if value, ok := data[key]; ok {
			if text, ok := scalarText(value); ok {
				return strings.TrimSpace(text)
			}
		}
	}
	return ""
}

func platformProgressObject(data map[string]any) (map[string]any, bool) {
	out := map[string]any{}
	recognized := false
	if value, ok := autoInt(data, "flag_count", "total_flag_count", "totalFlagCount"); ok {
		out["flag_count"] = value
		recognized = true
	}
	if value, ok := autoInt(data, "correct_flag_count", "correctFlagCount"); ok {
		out["correct_flag_count"] = value
		recognized = true
	}
	if value, ok := autoBool(data, "is_completed", "completed", "complete"); ok {
		out["is_completed"] = value
		recognized = true
	}
	if value, ok := autoInt(data, "cumulative_score", "cumulativeScore"); ok {
		out["cumulative_score"] = value
		recognized = true
	}
	if value, ok := autoInt(data, "total_score", "totalScore"); ok {
		out["total_score"] = value
		recognized = true
	}
	return out, recognized
}

func (r *Engine) applyPlatformProgress(c project.Challenge, data map[string]any) error {
	progress, err := r.P.FlagProgress(c.ID, c.Version)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if value, ok := autoInt(data, "flag_count", "total_flag_count", "totalFlagCount"); ok {
		progress.FlagCount = value
	}
	if value, ok := autoInt(data, "correct_flag_count", "correctFlagCount"); ok {
		progress.CorrectFlagCount = value
	}
	if value, ok := autoInt(data, "cumulative_score", "cumulativeScore"); ok {
		progress.CumulativeScore = value
	}
	if value, ok := autoInt(data, "total_score", "totalScore"); ok {
		progress.TotalScore = value
	}
	if value, ok := autoBool(data, "is_completed", "completed", "complete"); ok {
		progress.IsCompleted = value
	}
	progress.ChallengeID, progress.Version = c.ID, c.Version
	if progress.Evidence == "" {
		progress.Evidence = excerpt(marshal(data))
	}
	_, err = r.P.SetFlagProgress(progress)
	return err
}

func autoInt(data map[string]any, keys ...string) (int, bool) {
	for _, key := range keys {
		if value, ok := autoValue(data, key); ok {
			switch n := value.(type) {
			case float64:
				return int(n), true
			case int:
				return n, true
			case json.Number:
				v, err := strconv.Atoi(n.String())
				return v, err == nil
			}
		}
	}
	return 0, false
}

func autoBool(data map[string]any, keys ...string) (bool, bool) {
	for _, key := range keys {
		if value, ok := autoValue(data, key); ok {
			if b, ok := value.(bool); ok {
				return b, true
			}
		}
	}
	return false, false
}

func autoValue(data map[string]any, key string) (any, bool) {
	if data == nil {
		return nil, false
	}
	if value, ok := data[key]; ok {
		return value, true
	}
	for _, value := range data {
		switch nested := value.(type) {
		case map[string]any:
			if value, ok := autoValue(nested, key); ok {
				return value, true
			}
		case []any:
			for _, item := range nested {
				if object, ok := item.(map[string]any); ok {
					if value, ok := autoValue(object, key); ok {
						return value, true
					}
				}
			}
		}
	}
	return nil, false
}
