// Package decision implements the critic's pass/fail verdict through either
// the prompting+constrained-decoding path (built in the pipeline) or a
// TypeSafe Jev / llama.cpp /v1/systemone decision model endpoint.
//
// The systemone path judges each criterion of the pass/fail scheme
// independently as a 0-1 score (one score question per criterion, sharing a
// single state so the state is a cache hit across questions), then applies
// the deterministic weighted average and any programmatic checks in Go.
package decision

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/gabe-l-hart/podcasts/internal/prompts"
)

// Input is the payload the decision model evaluates.
type Input struct {
	Topic           string
	ScriptSummary   string
	CritiqueSummary string // compact JSON/text summary of the full critique
	WordCount       int    // total words in the draft script (for programmatic checks)
	TargetMinutes   int    // target duration in minutes (for length criterion)
}

// Result is the decision verdict.
type Result struct {
	Pass   bool               `json:"pass"`
	Source string             `json:"source"` // "llm" | "systemone"
	Score  float64            `json:"score"`  // weighted overall score
	Reason string             `json:"reason"`
	Scores map[string]float64 `json:"scores"` // per-criterion score, 0..1
}

// Model is the decision interface (systemone + future providers).
type Model interface {
	Decide(ctx context.Context, in Input) (*Result, error)
}

// Criterion is one independently-scored dimension of the pass/fail scheme.
type Criterion struct {
	Name       string  // question name, e.g. "topic_fit"
	Weight     float64 // weight in the deterministic overall score
	PromptName string  // prompts registry name of the per-criterion question
}

// DefaultCriteria returns the built-in judging scheme: five criteria with the
// same deterministic weights used by the llm-backed judge.
func DefaultCriteria() []Criterion {
	return []Criterion{
		{Name: "topic_fit", Weight: 0.25, PromptName: prompts.DecisionTopicFit},
		{Name: "accuracy", Weight: 0.30, PromptName: prompts.DecisionAccuracy},
		{Name: "coverage", Weight: 0.20, PromptName: prompts.DecisionCoverage},
		{Name: "length", Weight: 0.15, PromptName: prompts.DecisionLength},
		{Name: "engagement", Weight: 0.10, PromptName: prompts.DecisionEngagement},
	}
}

// ScoreLevels is the rubric for every criterion score question; each level's
// position is its score (0 and 1), so the expected score is a 0-1 value.
var ScoreLevels = []string{"fails", "fully meets"}

// Check is a programmatic gate evaluated against the input. It returns
// whether the check passed and, on failure, a short reason describing why.
// A failing check fails the decision regardless of the model scores.
type Check func(in Input) (bool, string)

// MinWordsCheck returns a Check that requires the script to be at least n
// words long.
func MinWordsCheck(n int) Check {
	return func(in Input) (bool, string) {
		if in.WordCount < n {
			return false, fmt.Sprintf("script is %d words (< minimum %d)", in.WordCount, n)
		}
		return true, ""
	}
}

// Systemone is a TypeSafe Jev / llama.cpp /v1/systemone client.
type Systemone struct {
	BaseURL   string
	Path      string // default "/v1/systemone"
	APIKey    string
	Model     string
	Threshold float64 // weighted score needed to pass (default 0.5)
	HTTP      *http.Client
	// Prompts supplies the per-criterion question instructions; all of it
	// lives in the centralized prompts registry. Required.
	Prompts *prompts.Registry
	// Criteria is the multi-criteria weighting scheme. Defaults to
	// DefaultCriteria(). Weights are deterministic — they are not part of the
	// prompt.
	Criteria []Criterion
	// Checks are programmatic gates evaluated in Go; every check must pass
	// for the decision to be a pass. Optional.
	Checks []Check
	// Verbose, when true, logs the JSON body of every outbound decision
	// request. The body contains the "model" field but no Authorization header,
	// so no secrets are emitted.
	Verbose bool
}

type systemoneRequest struct {
	Model     string                  `json:"model"`
	State     string                  `json:"state"`
	Questions map[string]questionSpec `json:"questions"`
}

type questionSpec struct {
	Type         string `json:"type"`
	Instructions string `json:"instructions"`
	Criteria     any    `json:"criteria,omitempty"`
}

// answerType is one parsed systemone answer.
type answerType struct {
	Type       string  `json:"type"`
	Noul       float64 `json:"noul"`
	Choice     string  `json:"choice"`
	Score      float64 `json:"score"`
	Confidence float64 `json:"confidence"`
}

type systemoneResponse struct {
	Answers map[string]answerType `json:"answers"`
}

// NewSystemone builds the adapter with sane defaults. verbose controls whether
// the JSON body of each outbound Decide request is written to the standard
// logger (it carries the "model" field but no Authorization header). registry
// supplies the per-criterion decision prompts; it must not be nil.
func NewSystemone(baseURL, model, path, apiKey string, threshold float64, registry *prompts.Registry, httpClient *http.Client, verbose bool) *Systemone {
	if path == "" {
		path = "/v1/systemone"
	}
	if threshold == 0 {
		threshold = 0.5
	}
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 2 * time.Minute}
	}
	return &Systemone{BaseURL: baseURL, Model: model, Path: path, APIKey: apiKey, Threshold: threshold, Prompts: registry, Criteria: DefaultCriteria(), HTTP: httpClient, Verbose: verbose}
}

// PlanInput is the payload the plan-duplication check evaluates.
type PlanInput struct {
	Topic       string
	PlanSummary string // rendered planned segments (kind, title, target words)
}

// CheckPlan asks the model whether the plan duplicates itself (two segments
// covering the same ground). The verdict is driven by a single score question,
// framed positively: a high score means the plan is clean. It returns true
// when the plan appears to duplicate — that is, the model's score falls below
// the model's threshold.
func (s *Systemone) CheckPlan(ctx context.Context, in PlanInput) (bool, error) {
	if s.Prompts == nil {
		return false, fmt.Errorf("systemone: prompts registry is required")
	}
	instructions, err := s.Prompts.Render(prompts.DecisionPlanDuplication, nil)
	if err != nil {
		return false, fmt.Errorf("systemone: %w", err)
	}
	state := in.Topic
	if in.PlanSummary != "" {
		state += "\n\nPlan:\n" + in.PlanSummary
	}
	questions := map[string]questionSpec{
		"plan_duplication": {
			Type:         "score",
			Instructions: instructions,
			Criteria:     ScoreLevels,
		},
	}
	answers, err := s.postQuestions(ctx, state, questions)
	if err != nil {
		return false, err
	}
	a, ok := answers["plan_duplication"]
	if !ok {
		return false, fmt.Errorf("systemone: no answer for question %q", "plan_duplication")
	}
	if a.Type != "score" {
		return false, fmt.Errorf("systemone: unexpected answer type %q for question %q (want \"score\")", a.Type, "plan_duplication")
	}
	score := a.Score
	if score < 0 {
		score = 0
	}
	if score > 1 {
		score = 1
	}
	return score < s.Threshold, nil
}

// postQuestions posts a state + question set to the decision endpoint and
// returns the answers keyed by question name.
func (s *Systemone) postQuestions(ctx context.Context, state string, questions map[string]questionSpec) (map[string]answerType, error) {
	if s.BaseURL == "" {
		return nil, fmt.Errorf("systemone: base_url is empty")
	}
	if len(state) > 4000 {
		state = state[:4000] + " ... [truncated]"
	}
	reqBody := systemoneRequest{
		Model:     s.Model,
		State:     state,
		Questions: questions,
	}
	payload, err := json.Marshal(reqBody)
	if err != nil {
		return nil, fmt.Errorf("systemone: encode request: %w", err)
	}
	if s.Verbose {
		log.Printf("systemone request body: %s", string(payload))
	}
	url := strings.TrimRight(s.BaseURL, "/") + s.Path
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(string(payload)))
	if err != nil {
		return nil, fmt.Errorf("systemone: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if s.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+s.APIKey)
	}
	resp, err := s.HTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("systemone: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, fmt.Errorf("systemone: read response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("systemone: HTTP %d: %s", resp.StatusCode, truncate(string(raw), 400))
	}
	var parsed systemoneResponse
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, fmt.Errorf("systemone: parse response: %w (body: %s)", err, truncate(string(raw), 200))
	}
	return parsed.Answers, nil
}

// Decide posts the state to the decision endpoint.
func (s *Systemone) Decide(ctx context.Context, in Input) (*Result, error) {
	if s.Prompts == nil {
		return nil, fmt.Errorf("systemone: prompts registry is required")
	}
	if len(s.Criteria) == 0 {
		return nil, fmt.Errorf("systemone: no criteria configured")
	}
	state := in.Topic
	if in.CritiqueSummary != "" {
		state += "\n\nCritic summary: " + in.CritiqueSummary
	}
	if in.ScriptSummary != "" {
		state += "\n\nScript:\n" + in.ScriptSummary
	}

	// One question per criterion, all sharing the same state. The state
	// expands at the beginning of the prompt, so every question hits the
	// same prefix cache (Granite Switch and most open decision models).
	questions := make(map[string]questionSpec, len(s.Criteria))
	for _, c := range s.Criteria {
		data := map[string]any{}
		if in.TargetMinutes != 0 {
			data["TargetMinutes"] = in.TargetMinutes
		}
		instructions, err := s.Prompts.Render(c.PromptName, data)
		if err != nil {
			return nil, fmt.Errorf("systemone: %w", err)
		}
		questions[c.Name] = questionSpec{
			Type:         "score",
			Instructions: instructions,
			Criteria:     ScoreLevels,
		}
	}

	parsed, err := s.postQuestions(ctx, state, questions)
	if err != nil {
		return nil, err
	}

	// Apply the deterministic weighting in Go. The model never sees the
	// weights or the threshold.
	scores := make(map[string]float64, len(s.Criteria))
	var weighted, weights float64
	for _, c := range s.Criteria {
		q, ok := parsed[c.Name]
		if !ok {
			return nil, fmt.Errorf("systemone: no answer for question %q", c.Name)
		}
		if q.Type != "score" {
			return nil, fmt.Errorf("systemone: unexpected answer type %q for question %q (want \"score\")", q.Type, c.Name)
		}
		score := q.Score
		if score < 0 {
			score = 0
		}
		if score > 1 {
			score = 1
		}
		scores[c.Name] = score
		weighted += c.Weight * score
		weights += c.Weight
	}
	if weights == 0 {
		return nil, fmt.Errorf("systemone: criteria weights sum to zero")
	}
	ws := weighted / weights

	// Programmatic checks: a failing check fails the decision outright.
	var checkFailures []string
	for _, check := range s.Checks {
		if ok, reason := check(in); !ok {
			checkFailures = append(checkFailures, reason)
		}
	}
	pass := ws >= s.Threshold && len(checkFailures) == 0

	reason := fmt.Sprintf("weighted=%.3f (threshold=%.2f)", ws, s.Threshold)
	if len(checkFailures) > 0 {
		reason += "; check failed: " + strings.Join(checkFailures, "; ")
	}
	return &Result{
		Pass:   pass,
		Source: "systemone",
		Score:  ws,
		Reason: reason,
		Scores: scores,
	}, nil
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
