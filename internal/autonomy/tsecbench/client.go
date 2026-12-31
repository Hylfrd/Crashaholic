// Package tsecbench adapts the TSecBench HTTP API to autonomy.Provider.
package tsecbench

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/Hylfrd/Crashaholic/internal/autonomy"
)

const (
	maxResponseBytes = 8 << 20
	defaultTimeout   = 30 * time.Second
)

type Config struct {
	BaseURL  string
	Token    string
	Deadline time.Time
	Client   *http.Client
}

type Client struct {
	baseURL  *url.URL
	token    string
	deadline time.Time
	http     *http.Client
}

func New(cfg Config) (*Client, error) {
	raw := strings.TrimSpace(cfg.BaseURL)
	token := strings.TrimSpace(cfg.Token)
	if raw == "" {
		return nil, errors.New("TSecBench base URL is required")
	}
	if token == "" || strings.ContainsAny(token, "\r\n\x00") {
		return nil, errors.New("BENCHMARK_TOKEN is required")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" || u.User != nil ||
		u.Opaque != "" || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("invalid TSecBench base URL")
	}
	if u.Scheme != "https" && !(u.Scheme == "http" && isLoopback(u.Hostname())) {
		return nil, errors.New("TSecBench base URL must use HTTPS or loopback HTTP")
	}
	u.Path = strings.TrimRight(u.Path, "/")
	client := cfg.Client
	if client == nil {
		client = &http.Client{Timeout: defaultTimeout}
	}
	return &Client{
		baseURL: u, token: token, deadline: cfg.Deadline, http: client,
	}, nil
}

func isLoopback(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func (c *Client) Capabilities() autonomy.Capabilities {
	return autonomy.Capabilities{
		MultipleFlags: true,
		Hints:         true,
		Environments:  true,
		Scoring:       true,
	}
}

type challengeResponse struct {
	UniqueCode       string   `json:"unique_code"`
	Description      *string  `json:"description"`
	Difficulty       string   `json:"difficulty"`
	Level            int      `json:"level"`
	TotalScore       int      `json:"total_score"`
	FlagCount        int      `json:"flag_count"`
	CorrectFlagCount int      `json:"correct_flag_count"`
	IsCompleted      bool     `json:"is_completed"`
	ContainerStatus  string   `json:"container_status"`
	ContainerAddr    []string `json:"container_addr"`
}

func (c *Client) Snapshot(ctx context.Context) (autonomy.RunSnapshot, error) {
	var rows []challengeResponse
	if err := c.do(ctx, http.MethodGet, "/openapi/v1/challenges", nil, &rows); err != nil {
		return autonomy.RunSnapshot{}, err
	}
	now := time.Now().UTC()
	out := autonomy.RunSnapshot{
		Provider: "tsecbench", Deadline: c.deadline, ObservedAt: now,
		Challenges: make([]autonomy.ChallengeSnapshot, 0, len(rows)),
	}
	seen := make(map[string]bool, len(rows))
	for _, row := range rows {
		if strings.TrimSpace(row.UniqueCode) == "" {
			return autonomy.RunSnapshot{}, invalidResponse("challenge is missing unique_code")
		}
		if seen[row.UniqueCode] {
			return autonomy.RunSnapshot{}, invalidResponse("challenge list contains a duplicate unique_code")
		}
		seen[row.UniqueCode] = true
		description := ""
		if row.Description != nil {
			description = *row.Description
		}
		out.Challenges = append(out.Challenges, autonomy.ChallengeSnapshot{
			ExternalID:         row.UniqueCode,
			Name:               row.UniqueCode,
			Description:        description,
			Difficulty:         row.Difficulty,
			Level:              row.Level,
			TotalScore:         row.TotalScore,
			FlagCount:          row.FlagCount,
			CorrectFlagCount:   row.CorrectFlagCount,
			IsCompleted:        row.IsCompleted,
			ContainerStatus:    row.ContainerStatus,
			ContainerAddresses: append([]string(nil), row.ContainerAddr...),
			UpdatedAt:          now,
		})
		out.TotalScore += row.TotalScore
		out.TotalFlags += row.FlagCount
	}
	return out, nil
}

func (c *Client) StartEnvironment(ctx context.Context, uniqueCode string) (autonomy.EnvironmentResult, error) {
	uniqueCode = strings.TrimSpace(uniqueCode)
	if uniqueCode == "" {
		return autonomy.EnvironmentResult{}, errors.New("unique_code is required")
	}
	var response struct {
		UniqueCode    string   `json:"unique_code"`
		ContainerAddr []string `json:"container_addr"`
	}
	if err := c.doQuery(ctx, http.MethodPost, "/openapi/v1/challenges/start", uniqueCode, nil, &response); err != nil {
		return autonomy.EnvironmentResult{}, err
	}
	if response.UniqueCode != "" && response.UniqueCode != uniqueCode {
		return autonomy.EnvironmentResult{}, invalidResponse("start response challenge does not match request")
	}
	state := "pending"
	if len(response.ContainerAddr) > 0 {
		state = "available"
	}
	return autonomy.EnvironmentResult{
		ChallengeID: uniqueCode, Addresses: append([]string(nil), response.ContainerAddr...), State: state,
	}, nil
}

func (c *Client) CloseEnvironment(ctx context.Context, uniqueCode string) error {
	uniqueCode = strings.TrimSpace(uniqueCode)
	if uniqueCode == "" {
		return errors.New("unique_code is required")
	}
	var response struct {
		UniqueCode string `json:"unique_code"`
		Closed     bool   `json:"closed"`
	}
	if err := c.doQuery(ctx, http.MethodPost, "/openapi/v1/challenges/close", uniqueCode, nil, &response); err != nil {
		return err
	}
	if !response.Closed {
		return invalidResponse("close response did not confirm closure")
	}
	if response.UniqueCode != "" && response.UniqueCode != uniqueCode {
		return invalidResponse("close response challenge does not match request")
	}
	return nil
}

func (c *Client) RedeemHint(ctx context.Context, uniqueCode string) (autonomy.HintResult, error) {
	uniqueCode = strings.TrimSpace(uniqueCode)
	if uniqueCode == "" {
		return autonomy.HintResult{}, errors.New("unique_code is required")
	}
	var response struct {
		UniqueCode string  `json:"unique_code"`
		Hint       *string `json:"hint"`
	}
	if err := c.doQuery(ctx, http.MethodGet, "/openapi/v1/challenges/hint", uniqueCode, nil, &response); err != nil {
		return autonomy.HintResult{}, err
	}
	if response.UniqueCode != "" && response.UniqueCode != uniqueCode {
		return autonomy.HintResult{}, invalidResponse("hint response challenge does not match request")
	}
	text := ""
	if response.Hint != nil {
		text = *response.Hint
	}
	return autonomy.HintResult{ChallengeID: uniqueCode, Text: text}, nil
}

type submitResponse struct {
	Correct          *bool `json:"correct"`
	Awarded          int   `json:"awarded"`
	CumulativeScore  int   `json:"cumulative_score"`
	CorrectFlagCount int   `json:"correct_flag_count"`
	TotalFlagCount   int   `json:"total_flag_count"`
	MatchedFlagIndex *int  `json:"matched_flag_index"`
}

func (c *Client) SubmitFlag(ctx context.Context, uniqueCode, value string) (autonomy.SubmissionResult, error) {
	uniqueCode = strings.TrimSpace(uniqueCode)
	if uniqueCode == "" {
		return autonomy.SubmissionResult{}, errors.New("unique_code is required")
	}
	if value == "" {
		return autonomy.SubmissionResult{}, errors.New("flag is required")
	}
	body := map[string]string{"unique_code": uniqueCode, "flag": value}
	raw, status, err := c.request(ctx, http.MethodPost, "/openapi/v1/challenges/submit", nil, body)
	if err != nil {
		return autonomy.SubmissionResult{}, err
	}
	if status == http.StatusConflict {
		platformErr := decodePlatformError(status, raw)
		if platformErr.Code == "duplicate" {
			return c.reconcileDuplicate(ctx, uniqueCode, string(raw))
		}
		return autonomy.SubmissionResult{}, platformErr
	}
	if status < 200 || status >= 300 {
		return autonomy.SubmissionResult{}, decodePlatformError(status, raw)
	}
	var response submitResponse
	if err := json.Unmarshal(raw, &response); err != nil || response.Correct == nil {
		return autonomy.SubmissionResult{}, invalidResponse("invalid submit response")
	}
	complete := *response.Correct && response.TotalFlagCount > 0 &&
		response.CorrectFlagCount == response.TotalFlagCount
	return autonomy.SubmissionResult{
		ChallengeID:      uniqueCode,
		Correct:          *response.Correct,
		Complete:         complete,
		Awarded:          response.Awarded,
		CumulativeScore:  response.CumulativeScore,
		CorrectFlagCount: response.CorrectFlagCount,
		TotalFlagCount:   response.TotalFlagCount,
		MatchedFlagIndex: response.MatchedFlagIndex,
		Receipt:          string(raw),
	}, nil
}

func (c *Client) reconcileDuplicate(ctx context.Context, uniqueCode, receipt string) (autonomy.SubmissionResult, error) {
	snapshot, err := c.Snapshot(ctx)
	if err != nil {
		return autonomy.SubmissionResult{}, err
	}
	for _, challenge := range snapshot.Challenges {
		if challenge.ExternalID != uniqueCode {
			continue
		}
		return autonomy.SubmissionResult{
			ChallengeID:      uniqueCode,
			Correct:          true,
			Complete:         challenge.IsCompleted,
			Duplicate:        true,
			CorrectFlagCount: challenge.CorrectFlagCount,
			TotalFlagCount:   challenge.FlagCount,
			Receipt:          receipt,
		}, nil
	}
	return autonomy.SubmissionResult{}, invalidResponse("duplicate challenge is absent from snapshot")
}

func (c *Client) doQuery(
	ctx context.Context,
	method, path, uniqueCode string,
	body, out any,
) error {
	query := url.Values{"unique_code": []string{uniqueCode}}
	raw, status, err := c.request(ctx, method, path, query, body)
	if err != nil {
		return err
	}
	return decodeResponse(status, raw, out)
}

func (c *Client) do(ctx context.Context, method, path string, body, out any) error {
	raw, status, err := c.request(ctx, method, path, nil, body)
	if err != nil {
		return err
	}
	return decodeResponse(status, raw, out)
}

func decodeResponse(status int, raw []byte, out any) error {
	if status < 200 || status >= 300 {
		return decodePlatformError(status, raw)
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return invalidResponse("invalid JSON response")
	}
	return nil
}

func (c *Client) request(
	ctx context.Context,
	method, path string,
	extraQuery url.Values,
	body any,
) ([]byte, int, error) {
	target := *c.baseURL
	target.Path = strings.TrimRight(target.Path, "/") + path
	if extraQuery != nil {
		target.RawQuery = extraQuery.Encode()
	}
	var payload io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return nil, 0, fmt.Errorf("encode TSecBench request: %w", err)
		}
		payload = bytes.NewReader(encoded)
	}
	req, err := http.NewRequestWithContext(ctx, method, target.String(), payload)
	if err != nil {
		return nil, 0, errors.New("could not build TSecBench request")
	}
	req.Header.Set("BENCHMARK_TOKEN", c.token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, 0, &autonomy.PlatformError{
			Code: "request_failed", Message: "TSecBench request failed", Retryable: true,
		}
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return nil, resp.StatusCode, &autonomy.PlatformError{
			Code: "request_failed", Message: "could not read TSecBench response", Retryable: true,
		}
	}
	if len(raw) > maxResponseBytes {
		return nil, resp.StatusCode, invalidResponse("TSecBench response is too large")
	}
	return raw, resp.StatusCode, nil
}

func decodePlatformError(status int, raw []byte) *autonomy.PlatformError {
	var envelope struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	}
	if json.Unmarshal(raw, &envelope) != nil {
		envelope.Code, envelope.Message = "", ""
	}
	if envelope.Message == "" {
		envelope.Message = http.StatusText(status)
	}
	return &autonomy.PlatformError{
		Status: status, Code: envelope.Code, Message: envelope.Message,
		Retryable: status == http.StatusServiceUnavailable,
	}
}

func invalidResponse(message string) *autonomy.PlatformError {
	return &autonomy.PlatformError{Code: "invalid_response", Message: message}
}
