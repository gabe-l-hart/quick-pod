package pipeline

import (
	"context"
	"strings"
	"testing"

	"github.com/gabe-l-hart/podcasts/internal/llm"
	"github.com/gabe-l-hart/podcasts/internal/mock"
	"github.com/gabe-l-hart/podcasts/internal/prompts"
)

func TestCleanSegmentTextStripsNoise(t *testing.T) {
	cases := []struct {
		in   string
		want string
		fail bool
	}{
		{in: "as plain paragraphs. Welcome to today's episode where we dive in.", want: "Welcome to today's episode where we dive in."},
		{in: "As plain paragraphs. Welcome to today's episode.", want: "Welcome to today's episode."},
		{in: "as plain paragraphs Welcome to the show", want: "Welcome to the show"},
		{in: "Sure, here's the body segment: as plain paragraphs. The core idea is X.", want: "The core idea is X."},
		{in: "Here is the intro segment: Welcome to the show.", want: "Welcome to the show."},
		{in: "Do not wrap your output in code fences — write the spoken text as plain paragraphs. Welcome.", want: "Welcome."},
		{in: "```\nWelcome to the show.\n```", want: "Welcome to the show."},
		{in: "Welcome to the show. as plain paragraphs. More text stays.", want: "Welcome to the show. as plain paragraphs. More text stays."}, // mid-text noise should NOT be stripped
		{in: "Welcome to the show.", want: "Welcome to the show."},
	}
	for i, tc := range cases {
		got := cleanSegmentText(tc.in)
		if !strings.Contains(got, tc.want) || strings.HasPrefix(strings.ToLower(got), "as plain paragraphs") {
			t.Fatalf("case %d: cleanSegmentText(%q) = %q, want to contain %q and not start with noise", i, tc.in, got, tc.want)
		}
	}
}

func TestCleanSegmentTextPreservesHeadingRemoval(t *testing.T) {
	in := "# Echoed Title\n\nWelcome to the show.\n\n## Heading\n\nSecond paragraph."
	got := cleanSegmentText(in)
	if strings.Contains(got, "#") {
		t.Fatalf("heading leaked: %q", got)
	}
	if !strings.Contains(got, "Welcome to the show.") || !strings.Contains(got, "Second paragraph.") {
		t.Fatalf("lost content: %q", got)
	}
}

func TestCleanScriptNeverEmpties(t *testing.T) {
	script := &Script{
		Title: "T",
		Segments: []Segment{
			{Kind: "intro", Title: "Intro", Text: "as plain paragraphs."},
			{Kind: "body", Title: "Body", Text: "Welcome to the show."},
		},
	}
	cleaned := CleanScript(script)
	if cleaned == nil || len(cleaned.Segments) != 2 {
		t.Fatalf("cleaned = %+v", cleaned)
	}
	// First segment was only noise — cleanSegmentText should fallback to original rather than empty.
	if strings.TrimSpace(cleaned.Segments[0].Text) == "" {
		t.Fatalf("cleaned first segment empty, should fallback: %q", cleaned.Segments[0].Text)
	}
}

func TestWriteScriptCleansNoise(t *testing.T) {
	reg, err := prompts.New(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	// recordingLLM that returns a segment prefixed with noise.
	m := &noiseMock{planJSON: `{"title":"T","summary":"S","segments":[{"kind":"intro","title":"Intro","words":60},{"kind":"body","title":"Body","words":120},{"kind":"synthesis","title":"Synthesis","words":60},{"kind":"outro","title":"Outro","words":60}]}`}
	cfg := pipelineConfig{TargetMinutes: 17, WordsPerMinute: 150, WordBudget: 2550}
	script, err := WriteScript(context.Background(), m, nil, reg, "topic", "brief", nil, nil, cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, seg := range script.Segments {
		if strings.HasPrefix(strings.ToLower(strings.TrimSpace(seg.Text)), "as plain paragraphs") {
			t.Fatalf("segment %s still starts with noise: %q", seg.Kind, seg.Text)
		}
	}
}

type noiseMock struct {
	planJSON string
}

func (m *noiseMock) Chat(ctx context.Context, msgs []llm.Message, opts llm.ChatOptions) (*llm.Response, error) {
	system := ""
	for _, msg := range msgs {
		if msg.Role == "system" {
			system = msg.Content.(string)
			break
		}
	}
	if strings.Contains(system, "plan the structure") {
		return &llm.Response{Content: m.planJSON}, nil
	}
	if strings.Contains(system, "duplication") {
		return &llm.Response{Content: `{"duplicated": false, "issues": []}`}, nil
	}
	if strings.Contains(system, "Write ONE segment") {
		return &llm.Response{Content: "as plain paragraphs. Welcome to this mock episode, where today we explore the topic thoroughly and look at why it matters for the listener."}, nil
	}
	return &llm.Response{Content: "unsupported"}, nil
}

func TestPolishScriptDisabledOnlyCleans(t *testing.T) {
	reg, _ := prompts.New(nil, nil)
	m := mock.New(0)
	script := &Script{
		Title: "T",
		Segments: []Segment{
			{Kind: "intro", Title: "Intro", Text: "as plain paragraphs. Welcome to the show. We have many words here to test length preservation across segments."},
			{Kind: "body", Title: "Body 1", Text: "This is the body with substantive content that must be preserved in full during any polish pass."},
			{Kind: "outro", Title: "Outro", Text: "Thanks for listening."},
		},
	}
	origWords := script.TotalWords()
	polished, err := PolishScript(context.Background(), m, reg, "topic", script, polishConfig{Enabled: false, MinRatio: 0.95})
	if err != nil {
		t.Fatal(err)
	}
	if polished == nil {
		t.Fatal("polished nil")
	}
	if m.PolishCalls != 0 {
		t.Fatalf("PolishCalls = %d, want 0 when disabled", m.PolishCalls)
	}
	// Disabled should still clean the noise.
	for _, seg := range polished.Segments {
		if strings.HasPrefix(strings.ToLower(strings.TrimSpace(seg.Text)), "as plain paragraphs") {
			t.Fatalf("disabled polish still leaves noise: %q", seg.Text)
		}
	}
	// Cleaning only removes a few words — word count should be close to original.
	if polished.TotalWords() > origWords {
		t.Fatalf("cleaned has more words than original: %d > %d", polished.TotalWords(), origWords)
	}
	if polished.TotalWords() < origWords-5 {
		t.Fatalf("cleaned shortened too much: %d vs %d", polished.TotalWords(), origWords)
	}
}

func TestPolishScriptEnabledCallsLLM(t *testing.T) {
	reg, _ := prompts.New(nil, nil)
	m := mock.New(0)
	script := &Script{
		Title: "T",
		Segments: []Segment{
			{Kind: "intro", Title: "Intro", Text: "Welcome to this mock episode, where today we explore the topic thoroughly and look at why it matters for the listener."},
			{Kind: "body", Title: "Body 1", Text: "This is the core idea with plenty of detail that must be preserved during polishing and not shortened away."},
			{Kind: "outro", Title: "Outro", Text: "Thanks for listening."},
		},
	}
	polished, err := PolishScript(context.Background(), m, reg, "topic", script, polishConfig{Enabled: true, MinRatio: 0.5}) // low ratio so mock's extra words still pass
	if err != nil {
		t.Fatal(err)
	}
	if polished == nil {
		t.Fatal("polished nil")
	}
	if m.PolishCalls != 1 {
		t.Fatalf("PolishCalls = %d, want 1", m.PolishCalls)
	}
	// Mock polish returns 5 segments with polished text — should be accepted.
	if len(polished.Segments) == 0 {
		t.Fatal("no polished segments")
	}
	if polished.Title == "" {
		t.Fatal("polished title empty")
	}
}

func TestPolishScriptLengthGuardRejectsShort(t *testing.T) {
	reg, _ := prompts.New(nil, nil)
	m := mock.New(0)
	m.PolishShort = true
	script := &Script{
		Title: "T",
		Segments: []Segment{
			{Kind: "intro", Title: "Intro", Text: strings.Repeat("word ", 500)},
			{Kind: "body", Title: "Body", Text: strings.Repeat("word ", 500)},
		},
	}
	origWords := script.TotalWords()
	polished, err := PolishScript(context.Background(), m, reg, "topic", script, polishConfig{Enabled: true, MinRatio: 0.95})
	if err != nil {
		t.Fatal(err)
	}
	if polished == nil {
		t.Fatal("polished nil")
	}
	// Short polish (1 word) should be rejected — we should get back the cleaned original.
	if polished.TotalWords() < origWords*95/100 {
		t.Fatalf("length guard failed: polished %d words vs orig %d, should have fallen back to original", polished.TotalWords(), origWords)
	}
	if polished.TotalWords() != CleanScript(script).TotalWords() {
		t.Fatalf("expected fallback to cleaned original (%d words), got %d words", CleanScript(script).TotalWords(), polished.TotalWords())
	}
}

func TestParsePolished(t *testing.T) {
	orig := &Script{Title: "Orig", Segments: []Segment{{Kind: "intro", Title: "Intro", Text: "Hello"}}}
	jsonStr := `{"title":"Polished","segments":[{"kind":"intro","title":"Intro","text":"Hello polished"},{"kind":"outro","title":"Outro","text":"Bye polished"}]}`
	parsed, err := parsePolished(jsonStr, orig)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Title != "Polished" {
		t.Fatalf("title = %q", parsed.Title)
	}
	if len(parsed.Segments) != 2 {
		t.Fatalf("segments = %d", len(parsed.Segments))
	}
	if parsed.Segments[0].Text != "Hello polished" {
		t.Fatalf("text = %q", parsed.Segments[0].Text)
	}
}
