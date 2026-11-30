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
	for _, name := range []string{ResearchSystem, ResearchUser, SummarizeSystem, SummarizeUser, ScriptSystem, ScriptUser, CriticSystem, CriticUser, DecisionInstructions, DecisionCriteriaTrue, DecisionCriteriaFalse} {
		data := map[string]any{
			"Topic": "test topic",
			"Brief": "brief text",
			"DocsSummary": "doc summary",
			"TrustedSources": "arxiv.org",
			"TargetMinutes": 17,
			"WordBudget": 2550,
			"WPM": 150,
			"PassThreshold": 0.8,
			"Script": "script text",
			"Issues": "issue one",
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
	out, err := r.Render(DecisionInstructions, map[string]any{"PassThreshold": 0.5})
	if err != nil {
		t.Fatal(err)
	}
	for _, must := range []string{"topic_fit", "accuracy", "coverage", "length", "engagement", "0.5", "0.25", "0.30", "0.20", "0.15", "0.10"} {
		if !strings.Contains(out, must) {
			t.Fatalf("decision instructions missing %q:\n%s", must, out)
		}
	}
	trueOut, err := r.Render(DecisionCriteriaTrue, map[string]any{"PassThreshold": 0.5})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(trueOut, "0.5") {
		t.Fatalf("criteria.true missing pass threshold: %q", trueOut)
	}
	f, err := r.Render(DecisionCriteriaFalse, map[string]any{"PassThreshold": 0.5})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f, "0.5") {
		t.Fatalf("criteria.false missing pass threshold: %q", f)
	}
}
