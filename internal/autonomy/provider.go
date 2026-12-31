// Package autonomy contains the autonomous evaluation workflow. It deliberately
// does not import the interactive CTF runtime: model transport and low-level
// tools are shared, while lifecycle, flags, hints, and provider actions are not.
package autonomy

import (
	"context"
	"fmt"
	"time"
)

// Capabilities declares optional provider behavior. Orchestration must not
// infer these features from a provider name or from HTTP method semantics.
type Capabilities struct {
	MultipleFlags bool `json:"multiple_flags"`
	Hints         bool `json:"hints"`
	Environments  bool `json:"environments"`
	Scoring       bool `json:"scoring"`
}

// Provider is the only external benchmark boundary visible to the controller.
// HTTP APIs, SDKs, and MCP integrations implement this contract; model roles
// never receive the provider client or its credentials.
type Provider interface {
	Capabilities() Capabilities
	Snapshot(context.Context) (RunSnapshot, error)
	StartEnvironment(context.Context, string) (EnvironmentResult, error)
	CloseEnvironment(context.Context, string) error
	RedeemHint(context.Context, string) (HintResult, error)
	SubmitFlag(context.Context, string, string) (SubmissionResult, error)
}

// PlatformError preserves machine-readable provider failures without forcing
// the rest of the runtime to know a provider's status policy.
type PlatformError struct {
	Status    int
	Code      string
	Message   string
	Retryable bool
}

func (e *PlatformError) Error() string {
	if e == nil {
		return ""
	}
	if e.Code != "" {
		return fmt.Sprintf("%s: %s", e.Code, e.Message)
	}
	if e.Status != 0 {
		return fmt.Sprintf("provider HTTP %d: %s", e.Status, e.Message)
	}
	return e.Message
}

type RunSnapshot struct {
	Provider    string              `json:"provider"`
	Deadline    time.Time           `json:"deadline,omitempty"`
	TotalScore  int                 `json:"total_score"`
	TotalFlags  int                 `json:"total_flags"`
	Challenges  []ChallengeSnapshot `json:"challenges"`
	ObservedAt  time.Time           `json:"observed_at"`
	ProviderRaw map[string]any      `json:"-"`
}

type ChallengeSnapshot struct {
	ExternalID         string    `json:"external_id"`
	Name               string    `json:"name"`
	Description        string    `json:"description"`
	Difficulty         string    `json:"difficulty,omitempty"`
	Level              int       `json:"level,omitempty"`
	TotalScore         int       `json:"total_score,omitempty"`
	CumulativeScore    int       `json:"cumulative_score,omitempty"`
	FlagCount          int       `json:"flag_count"`
	CorrectFlagCount   int       `json:"correct_flag_count"`
	IsCompleted        bool      `json:"is_completed"`
	ContainerStatus    string    `json:"container_status,omitempty"`
	ContainerAddresses []string  `json:"container_addresses,omitempty"`
	UpdatedAt          time.Time `json:"updated_at,omitempty"`
}

type EnvironmentResult struct {
	ChallengeID string   `json:"challenge_id"`
	Addresses   []string `json:"addresses"`
	State       string   `json:"state"`
}

type HintResult struct {
	ChallengeID string `json:"challenge_id"`
	Text        string `json:"text"`
}

type SubmissionResult struct {
	ChallengeID      string `json:"challenge_id"`
	Correct          bool   `json:"correct"`
	Complete         bool   `json:"complete"`
	Duplicate        bool   `json:"duplicate,omitempty"`
	Awarded          int    `json:"awarded,omitempty"`
	CumulativeScore  int    `json:"cumulative_score,omitempty"`
	CorrectFlagCount int    `json:"correct_flag_count,omitempty"`
	TotalFlagCount   int    `json:"total_flag_count,omitempty"`
	MatchedFlagIndex *int   `json:"matched_flag_index,omitempty"`
	Receipt          string `json:"receipt,omitempty"`
}
