package prompts

import (
	"strings"
	"testing"
)

func TestDefaultsRender(t *testing.T) {
	r, err := New(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{ResearchSystem, ResearchUser, SummarizeSystem, SummarizeUser, ScriptPlanSystem, ScriptPlanUser, ScriptPlanCheckSystem, ScriptPlanCheckUser, ScriptSegmentSystem, ScriptSegmentUser, CriticSystem, CriticUser, DecisionTopicFit, DecisionAccuracy, DecisionCoverage, DecisionLength, DecisionEngagement, DecisionPlanDuplication} {
		data := map[string]any{
			"Topic": "test topic",
			"Summary": "brief text",
			"Brief": "brief text",
			"DocsSummary": "doc summary",
			"Docs": "doc summary",
			"TrustedSources": "arxiv.org",
			"TargetMinutes": 17,
			"WordBudget": 2550,
			"WPM": 150,
			"WordsPerMinute": 150,
			"PassThreshold": 0.8,
			"Script": "script text",
			"IntroWords": 255,
			"BodyWords": 1836,
			"SynthesisWords": 204,
			"OutroWords": 255,
			"Kind": "body",
			"Index": 1,
			"Total": 1,
			"TargetWords": 600,
			"Prior": "",
			"Issues": "issue one",
			"Segments": "1. [intro] Intro — ~200 words\n2. [body 1/3] Body 1 — ~400 words",
		}
		out, err := r.Render(name, data)
		if err != nil {
			t.Fatalf("render %s: %v", name, err)
		}
		if out == "" {
			t.Fatalf("render %s produced empty output", name)
		}
	}
}

func TestOverridePriority(t *testing.T) {
	r, err := New(map[string]string{CriticSystem: "inline-{{.Topic}}"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	out, err := r.Render(CriticSystem, map[string]any{"Topic": "X"})
	if err != nil {
		t.Fatal(err)
	}
	if out != "inline-X\n" {
		t.Fatalf("got %q", out)
	}
}

func TestUnknownPrompt(t *testing.T) {
	r, err := New(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Render("bogus", nil); err == nil {
		t.Fatal("expected error for unknown prompt")
	}
	if _, err := New(map[string]string{"bogus": "x"}, nil); err == nil {
		t.Fatal("expected error for bogus inline prompt")
	}
}

func TestDecisionPromptRendersCriteria(t *testing.T) {
	r, err := New(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	checks := map[string][]string{
		DecisionTopicFit:   {"topic"},
		DecisionAccuracy:   {"accurate", "grounded"},
		DecisionCoverage:   {"key findings"},
		DecisionLength:     {"target"},
		DecisionEngagement: {"listener"},
	}
	for name, musts := range checks {
		data := map[string]any{"TargetMinutes": 20}
		if name == DecisionTopicFit || name == DecisionAccuracy || name == DecisionCoverage || name == DecisionEngagement {
			data = nil
		}
		out, err := r.Render(name, data)
		if err != nil {
			t.Fatal(err)
		}
		for _, must := range musts {
			if !strings.Contains(strings.ToLower(out), strings.ToLower(must)) {
				t.Fatalf("prompt %s missing %q:\n%s", name, must, out)
			}
		}
	}
}
