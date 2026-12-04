// Package mock provides a deterministic LLM for offline development and tests.
// It implements the pipeline/research LLM interfaces — no HTTP calls are made.
package mock

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/gabe-l-hart/podcasts/internal/llm"
)

// Client is a deterministic mock of the primary LLM. Behavior depends on the
// system prompt: the research agent gets a brief, the planner gets a markdown
// outline, the segment writer gets plain markdown text, the critic gets a JSON
// critique.
type Client struct {
	// CriticFailures is how many critic calls should fail first.
	CriticFailures int
	criticCalls    int
	// ResearchStep tracks the research agent's tool-call sequence.
	ResearchStep *int
	// PlanCheckDuplicated makes the plan-duplication judge report duplication.
	PlanCheckDuplicated bool
	// PlanCheckCalls counts the calls to the plan-duplication check.
	PlanCheckCalls int
	// PlanCalls counts the calls to the episode planner.
	PlanCalls int
	// PolishShort makes the polish mock return a meaningfully shortened script
	// to exercise the length-guard fallback.
	PolishShort bool
	// PolishCalls counts polish invocations.
	PolishCalls int
}

// New constructs a mock that fails the first CriticFailures critic calls (pass=false).
func New(criticFailures int) *Client {
	return &Client{CriticFailures: criticFailures, ResearchStep: new(int)}
}

// Chat implements llm.Client (struct) — this satisfies the interface via value.
func (c *Client) Chat(ctx context.Context, msgs []llm.Message, opts llm.ChatOptions) (*llm.Response, error) {
	system := ""
	for _, m := range msgs {
		if m.Role == "system" {
			system = m.Content.(string)
			break
		}
	}

	// Research agent: return the final brief directly (no tool calls)
	if strings.Contains(system, "research assistant") {
		return &llm.Response{Content: "## Key findings\n- Mock finding one [1]\n- Mock finding two [2]\n\n## Worthy of a podcast moment\n- The surprise at the end [1]\n\n## Sources\n- [1] https://arxiv.org/abs/1706.03762 — Mock paper one\n- [2] https://example.org/mock — Mock paper two"}, nil
	}

	// Summarizer: pass through the brief
	if strings.Contains(system, "summarizer for a podcast producer") {
		for _, m := range msgs {
			if m.Role == "user" {
				if s, ok := m.Content.(string); ok && strings.Contains(s, "Research brief") {
					// echo back a short summary
					idx := strings.Index(s, "Research brief:\n")
					summary := strings.TrimSpace(s[idx+len("Research brief:\n"):])
					if len(summary) > 800 {
						summary = summary[:800] + "…"
					}
					return &llm.Response{Content: summary}, nil
				}
			}
		}
		return &llm.Response{Content: "Mock summary"}, nil
	}

	// Plan-duplication judge: report clean by default; when PlanCheckDuplicated
	// is set, report a duplicate so the re-plan path is exercised.
	if strings.Contains(system, "duplication") {
		c.PlanCheckCalls++
		wire := map[string]any{"duplicated": false, "issues": []string{}}
		if c.PlanCheckDuplicated {
			wire["duplicated"] = true
			wire["issues"] = []string{"Body 1 and Body 2 cover the same ground"}
		}
		b, _ := json.Marshal(wire)
		return &llm.Response{Content: string(b)}, nil
	}

	// Planner: return a deterministic JSON plan
	if strings.Contains(system, "plan the structure") {
		c.PlanCalls++
		b, _ := json.Marshal(map[string]any{
			"title":   "Mock Episode",
			"summary": "A mock episode used to exercise the pipeline.",
			"segments": []map[string]any{
				{"kind": "intro", "title": "Intro", "words": 80},
				{"kind": "body", "title": "Body 1", "words": 160},
				{"kind": "body", "title": "Body 2", "words": 160},
				{"kind": "synthesis", "title": "Synthesis", "words": 80},
				{"kind": "outro", "title": "Outro", "words": 80},
			},
		})
		return &llm.Response{Content: string(b)}, nil
	}

	// Segment writer: return one segment as plain markdown text
	if strings.Contains(system, "Write ONE segment") {
		return &llm.Response{Content: "Welcome to this mock episode, where today we explore the topic thoroughly and look at why it matters for the listener."}, nil
	}

	// Polish pass: echo the input segments back with minor edits (deterministic).
	// When PolishShort is set, return a meaningfully shortened version to test
	// the length guard.
	if strings.Contains(system, "polishing a draft") || strings.Contains(system, "polish") {
		c.PolishCalls++
		if c.PolishShort {
			// Return a single short segment to trigger the guard.
			b, _ := json.Marshal(map[string]any{
				"title": "Mock Episode (polished)",
				"segments": []map[string]any{
					{"kind": "intro", "title": "Intro", "text": "Short."},
				},
			})
			return &llm.Response{Content: string(b)}, nil
		}
		// Normal polish: return a plausible polished shape.
		b, _ := json.Marshal(map[string]any{
			"title": "Mock Episode (polished)",
			"segments": []map[string]any{
				{"kind": "intro", "title": "Intro", "text": "Welcome to this mock episode, where today we explore the topic thoroughly and look at why it matters for the listener. Polished for continuity."},
				{"kind": "body", "title": "Body 1", "text": "In our first idea we unpack the core concept with extra concrete detail and a smooth transition from the intro, preserving all substance."},
				{"kind": "body", "title": "Body 2", "text": "Building on that, the second idea extends the story without repeating the intro, keeping every fact and example intact."},
				{"kind": "synthesis", "title": "Synthesis", "text": "Together these ideas show a coherent through-line, with the polished version tying them in one voice."},
				{"kind": "outro", "title": "Outro", "text": "Thanks for listening to this polished mock episode — we kept everything and only smoothed the edges."},
			},
		})
		return &llm.Response{Content: string(b)}, nil
	}

	// Critic: return a JSON critique; first CriticFailures calls fail
	if strings.Contains(system, "critical editor") {
		c.criticCalls++
		pass := c.criticCalls > c.CriticFailures
		critique := map[string]any{
			"score":      pick(0.42, 0.86, pass),
			"topic_fit":  pick(0.4, 0.9, pass),
			"accuracy":   pick(0.4, 0.85, pass),
			"coverage":   pick(0.4, 0.88, pass),
			"length":     pick(0.4, 0.8, pass),
			"engagement": pick(0.4, 0.87, pass),
			"issues":     []string{"Make the body segment longer and cite the evidence more concretely."},
			"pass":       pass,
		}
		if pass {
			critique["issues"] = []string{}
		}
		b, _ := json.Marshal(critique)
		return &llm.Response{Content: string(b)}, nil
	}

	// Fallback
	return &llm.Response{Content: "Mock: unsupported prompt"}, nil
}

func pick(fail, success float64, pass bool) float64 {
	if pass {
		return success
	}
	return fail
}

var _ = fmt.Sprintf
