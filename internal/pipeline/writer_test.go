package pipeline

import (
	"context"
	"strings"
	"testing"

	"github.com/gabe-l-hart/podcasts/internal/mock"
	"github.com/gabe-l-hart/podcasts/internal/prompts"
)

func TestParseOutlineValid(t *testing.T) {
	text := `{"title":"IBM Z Mainframe: The Future","summary":"A tour of IBM Z.","segments":[
		{"kind":"intro","title":"Setting the Stage","words":200},
		{"kind":"body","title":"The z16","words":400},
		{"kind":"body","title":"z/OS Deep Dive","words":400},
		{"kind":"synthesis","title":"Wrapping Up","words":200},
		{"kind":"outro","title":"Goodnight","words":150}
	]}`
	out := parseOutline(text)
	if out == nil {
		t.Fatal("expected a valid outline")
	}
	if out.Title != "IBM Z Mainframe: The Future" {
		t.Fatalf("title = %q", out.Title)
	}
	if out.Summary != "A tour of IBM Z." {
		t.Fatalf("summary = %q", out.Summary)
	}
	if len(out.Segments) != 5 {
		t.Fatalf("segments = %d, want 5: %+v", len(out.Segments), out.Segments)
	}
	if out.Segments[0].Kind != "intro" || out.Segments[0].Words != 200 {
		t.Fatalf("intro seg = %+v", out.Segments[0])
	}
	body := 0
	for i, seg := range out.Segments {
		if seg.Kind == "body" {
			body++
			if seg.Index != body {
				t.Fatalf("body index = %d, want %d", seg.Index, body)
			}
			if seg.Total != 2 {
				t.Fatalf("body total = %d, want 2", seg.Total)
			}
			if seg.Words != 400 {
				t.Fatalf("body words = %d", seg.Words)
			}
			_ = i
		}
	}
	total := 0
	for _, seg := range out.Segments {
		total += seg.Words
	}
	if total != 1350 {
		t.Fatalf("total words = %d, want 1350", total)
	}
}

func TestParseOutlineRejectsGarbage(t *testing.T) {
	for _, bad := range []string{
		"",
		"just some text",
		`{"title":"T","segments":[{"kind":"body","title":"x","words":400}]}`,
		`{"title":"T","segments":[{"kind":"intro","title":"x","words":100}]}`,
	} {
		if out := parseOutline(bad); out != nil {
			t.Fatalf("expected nil for %q, got %+v", bad, out)
		}
	}
}

func TestParseOutlineClampsWords(t *testing.T) {
	text := `{"title":"T","summary":"S","segments":[
		{"kind":"intro","title":"i","words":9999},
		{"kind":"body","title":"b","words":10},
		{"kind":"synthesis","title":"s","words":200},
		{"kind":"outro","title":"o","words":100}
	]}`
	out := parseOutline(text)
	if out == nil {
		t.Fatal("expected valid outline")
	}
	for _, seg := range out.Segments {
		if seg.Words > 450 {
			t.Fatalf("segment words %d exceed cap: %+v", seg.Words, seg)
		}
		if seg.Words < 40 {
			t.Fatalf("segment words %d below floor: %+v", seg.Words, seg)
		}
	}
}

func TestFallbackOutline(t *testing.T) {
	out := fallbackOutline(2550, "test topic")
	if out == nil {
		t.Fatal("expected non-nil fallback")
	}
	if out.Title != "test topic" {
		t.Fatalf("title = %q", out.Title)
	}
	var body, total int
	have := map[string]bool{}
	for _, seg := range out.Segments {
		have[seg.Kind] = true
		total += seg.Words
		if seg.Kind == "body" {
			body++
			if seg.Words > 450 {
				t.Fatalf("body words %d exceed cap: %+v", seg.Words, seg)
			}
		}
	}
	if !have["intro"] || !have["body"] || !have["synthesis"] || !have["outro"] {
		t.Fatalf("missing required segments: %+v", out.Segments)
	}
	if body < 3 {
		t.Fatalf("body segments = %d, want >= 3", body)
	}
	if total < 2000 || total > 3300 {
		t.Fatalf("total words = %d, want within budget", total)
	}
}

func TestParseSegmentStripsMarkdown(t *testing.T) {
	spec := plannedSegment{Kind: "body", Title: "Body 1", Words: 400, Index: 1, Total: 1}
	content := "# Echoed Title\n\n## Echoed Heading\n\nFirst paragraph one stays.\n\nSecond paragraph two stays."
	seg, err := parseSegment(content, spec)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(seg.Text, "#") {
		t.Fatalf("heading leaked into text: %q", seg.Text)
	}
	if !strings.Contains(seg.Text, "First paragraph one stays.") {
		t.Fatalf("first paragraph lost: %q", seg.Text)
	}
	if !strings.Contains(seg.Text, "Second paragraph two stays.") {
		t.Fatalf("second paragraph lost: %q", seg.Text)
	}
	if seg.Title != "Body 1" {
		t.Fatalf("title = %q", seg.Title)
	}
	if seg.Kind != "body" {
		t.Fatalf("kind = %q", seg.Kind)
	}
}

func TestParseSegmentRejectsEmpty(t *testing.T) {
	spec := plannedSegment{Kind: "body", Title: "b", Words: 400}
	if _, err := parseSegment("   ", spec); err == nil {
		t.Fatal("expected error for empty content")
	}
	if _, err := parseSegment("# only a title", spec); err == nil {
		t.Fatal("expected error for title-only content")
	}
}

func TestWriteScriptUsesPlanAndSegments(t *testing.T) {
	promptReg, err := prompts.New(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	m := mock.New(0)
	cfg := pipelineConfig{TargetMinutes: 17, WordsPerMinute: 150, WordBudget: 2550}
	script, err := WriteScript(context.Background(), m, promptReg, "test topic", "brief", nil, nil, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if script.Title == "" {
		t.Fatal("title empty")
	}
	if len(script.Segments) < 4 {
		t.Fatalf("segments = %d", len(script.Segments))
	}
	var body int
	for _, seg := range script.Segments {
		if strings.TrimSpace(seg.Text) == "" {
			t.Fatalf("empty segment text for %s", seg.Kind)
		}
		if seg.Kind == "body" {
			body++
		}
	}
	if body < 1 {
		t.Fatal("no body segments")
	}
}
