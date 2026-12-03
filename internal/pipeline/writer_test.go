package pipeline

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/gabe-l-hart/podcasts/internal/decision"
	"github.com/gabe-l-hart/podcasts/internal/llm"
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
	script, err := WriteScript(context.Background(), m, nil, promptReg, "test topic", "brief", nil, nil, cfg)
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

// recordingLLM records the user prompts it receives and answers the planner
// and segment writer deterministically with distinct per-segment text.
type recordingLLM struct {
	planJSON string
	prompts  []string
}

func (r *recordingLLM) Chat(ctx context.Context, msgs []llm.Message, opts llm.ChatOptions) (*llm.Response, error) {
	system := ""
	user := ""
	for _, m := range msgs {
		if m.Role == "system" {
			system = m.Content.(string)
		}
		if m.Role == "user" {
			user = m.Content.(string)
		}
	}
	if strings.Contains(system, "plan the structure") {
		return &llm.Response{Content: r.planJSON}, nil
	}
	if strings.Contains(system, "duplication") {
		return &llm.Response{Content: `{"duplicated": false, "issues": []}`}, nil
	}
	if strings.Contains(system, "Write ONE segment") {
		r.prompts = append(r.prompts, user)
		idx := len(r.prompts)
		text := fmt.Sprintf("This is the actual written text of segment number %d.", idx)
		text += " " + strings.Repeat("detail word ", 200)
		return &llm.Response{Content: text}, nil
	}
	return &llm.Response{Content: "unsupported"}, nil
}

func TestPriorSegmentTextReachesWriter(t *testing.T) {
	reg, err := prompts.New(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	rec := &recordingLLM{planJSON: `{"title":"T","summary":"S","segments":[
		{"kind":"intro","title":"Intro","words":60},
		{"kind":"body","title":"Body 1","words":120},
		{"kind":"body","title":"Body 2","words":120},
		{"kind":"synthesis","title":"Synthesis","words":60},
		{"kind":"outro","title":"Outro","words":60}
	]}`}
	cfg := pipelineConfig{TargetMinutes: 17, WordsPerMinute: 150, WordBudget: 2550}
	script, err := WriteScript(context.Background(), rec, nil, reg, "test topic", "brief", nil, nil, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if len(script.Segments) != 5 {
		t.Fatalf("segments = %d", len(script.Segments))
	}
	// the first segment's prompt must not carry any prior sections
	if strings.Contains(rec.prompts[0], "Previous sections") {
		t.Fatalf("first segment prompt carries prior sections: %.400q", rec.prompts[0])
	}
	// the second segment's prompt must carry the first segment's actual text
	if !strings.Contains(rec.prompts[1], "This is the actual written text of segment number 1.") {
		t.Fatalf("second segment prompt missing prior segment text: %.500q", rec.prompts[1])
	}
	// the third segment's prompt must carry the second segment's text (now the
	// immediately previous section) and an excerpt or title of the first
	if !strings.Contains(rec.prompts[2], "This is the actual written text of segment number 2.") {
		t.Fatalf("third segment prompt missing immediately-previous segment text: %.500q", rec.prompts[2])
	}
}

func TestPriorBlockBoundsLengths(t *testing.T) {
	full := strings.Repeat("word ", 600)
	prior := []priorSection{
		{Kind: "intro", Title: "Intro", Text: full, Index: 0, Total: 0},
		{Kind: "body", Title: "Body 1", Text: full, Index: 1, Total: 2},
		{Kind: "body", Title: "Body 2", Text: full, Index: 2, Total: 2},
	}
	out := priorBlock(prior)
	// earlier segments capped at excerpt words (150) — count occurrences of the
	// filler word, not bytes
	parts := strings.Split(out, "\n\n")
	for i, p := range parts {
		n := strings.Count(p, "word")
		if i < len(parts)-1 && n > 150 {
			t.Fatalf("earlier segment excerpt has %d words, want <= 150", n)
		}
	}
	if n := strings.Count(out, "word"); n > priorFullWords+2*priorExcerptWords {
		t.Fatalf("prior block too large: %d word-tokens", n)
	}
}

func TestParsePlanCheck(t *testing.T) {
	if check := parsePlanCheck(`{"duplicated": true, "issues": ["A and B overlap"]}`); check == nil || !check.Duplicated || len(check.Issues) != 1 {
		t.Fatalf("check = %+v", check)
	}
	if check := parsePlanCheck(`{"duplicated": false, "issues": []}`); check == nil || check.Duplicated {
		t.Fatalf("check = %+v", check)
	}
	if check := parsePlanCheck("not json at all"); check != nil {
		t.Fatalf("expected nil, got %+v", check)
	}
	if check := parsePlanCheck("```json\n{\"duplicated\": true, \"issues\": [\"x\"]}\n```"); check == nil || !check.Duplicated {
		t.Fatalf("check = %+v", check)
	}
}

func TestPlanCheckReplansOnDuplication(t *testing.T) {
	reg, err := prompts.New(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	m := mock.New(0)
	m.PlanCheckDuplicated = true
	cfg := pipelineConfig{TargetMinutes: 17, WordsPerMinute: 150, WordBudget: 2550}
	script, err := WriteScript(context.Background(), m, &llmPlanChecker{llm: m, registry: reg}, reg, "test topic", "brief", nil, nil, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if script == nil || len(script.Segments) == 0 {
		t.Fatalf("script = %+v", script)
	}
	if m.PlanCheckCalls != 1 {
		t.Fatalf("PlanCheckCalls = %d, want 1", m.PlanCheckCalls)
	}
	if m.PlanCalls != 2 {
		t.Fatalf("PlanCalls = %d, want 2 (initial + re-plan)", m.PlanCalls)
	}
}

func TestPlanCheckCleanKeepsPlan(t *testing.T) {
	reg, err := prompts.New(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	m := mock.New(0) // clean by default
	cfg := pipelineConfig{TargetMinutes: 17, WordsPerMinute: 150, WordBudget: 2550}
	script, err := WriteScript(context.Background(), m, &llmPlanChecker{llm: m, registry: reg}, reg, "test topic", "brief", nil, nil, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if script == nil {
		t.Fatal("script nil")
	}
	if m.PlanCheckCalls != 1 {
		t.Fatalf("PlanCheckCalls = %d, want 1", m.PlanCheckCalls)
	}
	if m.PlanCalls != 1 {
		t.Fatalf("PlanCalls = %d, want 1 (no re-plan)", m.PlanCalls)
	}
}

func TestNilJudgeSkipsCheck(t *testing.T) {
	reg, err := prompts.New(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	m := mock.New(0)
	cfg := pipelineConfig{TargetMinutes: 17, WordsPerMinute: 150, WordBudget: 2550}
	if _, err := WriteScript(context.Background(), m, nil, reg, "test topic", "brief", nil, nil, cfg); err != nil {
		t.Fatal(err)
	}
	if m.PlanCheckCalls != 0 {
		t.Fatalf("PlanCheckCalls = %d, want 0", m.PlanCheckCalls)
	}
	if m.PlanCalls != 1 {
		t.Fatalf("PlanCalls = %d, want 1", m.PlanCalls)
	}
}

// stubSystemoneModel implements decision.Model (Decide) plus the CheckPlan
// the systemone plan check needs.
type stubSystemoneModel struct {
	planCalls  int
	duplicated bool
	err        error
}

func (s *stubSystemoneModel) Decide(ctx context.Context, in decision.Input) (*decision.Result, error) {
	return &decision.Result{Pass: true, Source: "systemone", Reason: "stub"}, nil
}

func (s *stubSystemoneModel) CheckPlan(ctx context.Context, in decision.PlanInput) (bool, error) {
	s.planCalls++
	return s.duplicated, s.err
}

func TestRunnerPlanCheckerUsesSystemoneWhenConfigured(t *testing.T) {
	r, _ := setupRunner(t, 0, 1)
	stub := &stubSystemoneModel{duplicated: true}
	r.Decision = stub
	r.Cfg.Critic.Decision = "systemone"

	judge := r.planChecker()
	if judge == nil {
		t.Fatal("expected a plan checker")
	}
	if _, ok := judge.(*systemonePlanChecker); !ok {
		t.Fatalf("judge = %T, want systemonePlanChecker", judge)
	}
	plan := &outline{Segments: []plannedSegment{
		{Kind: "intro", Title: "Intro", Words: 100},
		{Kind: "body", Title: "Body", Words: 200, Index: 1, Total: 1},
		{Kind: "outro", Title: "Outro", Words: 100},
	}}
	issues := judge.DuplicationIssues(context.Background(), "topic", plan)
	if len(issues) == 0 {
		t.Fatal("expected feedback issues for a duplicated plan")
	}
	if stub.planCalls != 1 {
		t.Fatalf("stub.planCalls = %d, want 1", stub.planCalls)
	}
}

func TestRunnerPlanCheckerFallsBackToCriticLLM(t *testing.T) {
	r, _ := setupRunner(t, 0, 1)
	r.Decision = nil
	r.Cfg.Critic.Decision = "systemone"
	judge := r.planChecker()
	if _, ok := judge.(*llmPlanChecker); !ok {
		t.Fatalf("judge = %T, want llmPlanChecker (no systemone model available)", judge)
	}
}

func TestSystemonePlanCheckerWiredThroughWriteScript(t *testing.T) {
	reg, err := prompts.New(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	stub := &stubSystemoneModel{duplicated: true}
	m := mock.New(0)
	cfg := pipelineConfig{TargetMinutes: 17, WordsPerMinute: 150, WordBudget: 2550}
	script, err := WriteScript(context.Background(), m, &systemonePlanChecker{model: stub}, reg, "test topic", "brief", nil, nil, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if script == nil || len(script.Segments) == 0 {
		t.Fatal("script incomplete")
	}
	if stub.planCalls != 1 {
		t.Fatalf("stub.planCalls = %d, want 1", stub.planCalls)
	}
	if m.PlanCalls != 2 {
		t.Fatalf("PlanCalls = %d, want 2 (initial + re-plan from duplication feedback)", m.PlanCalls)
	}
}

func TestSystemonePlanCheckerFailsOpen(t *testing.T) {
	reg, err := prompts.New(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	// a broken systemone model must not block the pipeline nor trigger a re-plan
	stub := &stubSystemoneModel{duplicated: true, err: fmt.Errorf("boom")}
	m := mock.New(0)
	cfg := pipelineConfig{TargetMinutes: 17, WordsPerMinute: 150, WordBudget: 2550}
	script, err := WriteScript(context.Background(), m, &systemonePlanChecker{model: stub}, reg, "test topic", "brief", nil, nil, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if script == nil {
		t.Fatal("script nil")
	}
	if stub.planCalls != 1 {
		t.Fatalf("stub.planCalls = %d, want 1", stub.planCalls)
	}
	if m.PlanCalls != 1 {
		t.Fatalf("PlanCalls = %d, want 1 (fail open: no re-plan)", m.PlanCalls)
	}
}

func TestLoopWithSystemonePlanChecker(t *testing.T) {
	r, _ := setupRunner(t, 1, 4)
	stub := &stubSystemoneModel{duplicated: true}
	r.Decision = stub
	r.Cfg.Critic.Decision = "systemone"
	res, err := r.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !res.Decision.Pass {
		t.Fatalf("expected pass, got %+v", res.Decision)
	}
	if stub.planCalls < 1 {
		t.Fatalf("plan check never ran (planCalls=%d)", stub.planCalls)
	}
}
