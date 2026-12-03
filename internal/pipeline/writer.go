package pipeline

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/gabe-l-hart/podcasts/internal/decision"
	"github.com/gabe-l-hart/podcasts/internal/documents"
	"github.com/gabe-l-hart/podcasts/internal/llm"
	"github.com/gabe-l-hart/podcasts/internal/prompts"
)

type pipelineConfig struct {
	TargetMinutes  int
	WordsPerMinute int
	WordBudget     int
}

var planSchema = map[string]any{
	"title": "EpisodePlan",
	"type":  "object",
	"properties": map[string]any{
		"title":   map[string]any{"type": "string"},
		"summary": map[string]any{"type": "string"},
		"segments": map[string]any{
			"type": "array",
			"items": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"kind":  map[string]any{"type": "string", "enum": []string{"intro", "body", "synthesis", "outro"}},
					"title": map[string]any{"type": "string"},
					"words": map[string]any{"type": "number"},
				},
				"required": []string{"kind", "title", "words"},
			},
		},
	},
	"required": []string{"title", "segments"},
}

// planCheckSchema is the constrained-decoding schema for the plan
// duplication check.
var planCheckSchema = map[string]any{
	"title": "PlanDuplicationCheck",
	"type":  "object",
	"properties": map[string]any{
		"duplicated": map[string]any{"type": "boolean"},
		"issues":     map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
	},
	"required": []string{"duplicated", "issues"},
}

// planCheck is the judge's verdict on a plan.
type planCheck struct {
	Duplicated bool     `json:"duplicated"`
	Issues     []string `json:"issues"`
}

// docsSummary renders a compact summary of the user's documents.
func docsSummary(docs []documents.Document) string {
	if len(docs) == 0 {
		return ""
	}
	var b strings.Builder
	for _, d := range docs {
		snippet := d.Text
		if len(snippet) > 700 {
			snippet = snippet[:700] + "…"
		}
		fmt.Fprintf(&b, "- %s (%s): %s\n", d.Title, d.Kind, snippet)
	}
	return strings.TrimRight(b.String(), "\n")
}

// plannedSegment is one section of the plan.
type plannedSegment struct {
	Kind  string // intro | body | synthesis | outro
	Title string
	Words int // target spoken words (≤450 enforced)
	Index int // for body segments: 1-based index
	Total int // for body segments: total body segments
}

// outline is the planned episode structure.
type outline struct {
	Title    string
	Summary  string
	Segments []plannedSegment
}

// fallbackOutline is the deterministic plan used when the planner fails:
// intro/synthesis/outro at a modest budget, and enough body segments to reach
// the total with each segment staying under 450 words (the per-call ceiling).
func fallbackOutline(target int, topic string) *outline {
	if target <= 0 {
		target = 2550
	}
	// plan ~12% over the budget so the writer's ~85% fill rate clears the gate
	target = target + target/8
	intro := clampInt(target*10/100, 80, 300)
	synth := clampInt(target*6/100, 80, 250)
	outro := clampInt(target*8/100, 60, 250)
	bodyBudget := target - intro - synth - outro
	const perBody = 450
	nBody := (bodyBudget + perBody - 1) / perBody
	if nBody < 3 {
		nBody = 3
	}
	if nBody > 24 {
		nBody = 24
	}
	per := bodyBudget / nBody
	out := &outline{
		Title: topic,
		Segments: []plannedSegment{
			{Kind: "intro", Title: "Intro", Words: intro},
		},
	}
	for i := 1; i <= nBody; i++ {
		out.Segments = append(out.Segments, plannedSegment{Kind: "body", Title: fmt.Sprintf("Body %d", i), Words: per, Index: i, Total: nBody})
	}
	out.Segments = append(out.Segments, plannedSegment{Kind: "synthesis", Title: "Synthesis", Words: synth})
	out.Segments = append(out.Segments, plannedSegment{Kind: "outro", Title: "Outro", Words: outro})
	return out
}

func clampInt(n, lo, hi int) int {
	if n < lo {
		return lo
	}
	if n > hi {
		return hi
	}
	return n
}

func max(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func parseOutline(content string) *outline {
	content = strings.TrimSpace(content)
	content = strings.TrimSuffix(content, "```")
	content = strings.TrimPrefix(content, "```json")
	content = strings.TrimPrefix(content, "```")
	content = strings.TrimSpace(content)
	start := strings.Index(content, "{")
	end := strings.LastIndex(content, "}")
	if start < 0 || end <= start {
		return nil
	}
	var raw struct {
		Title    string `json:"title"`
		Summary  string `json:"summary"`
		Segments []struct {
			Kind  string  `json:"kind"`
			Title string  `json:"title"`
			Words float64 `json:"words"`
		} `json:"segments"`
	}
	if err := json.Unmarshal([]byte(content[start:end+1]), &raw); err != nil {
		return nil
	}
	out := &outline{Title: strings.TrimSpace(raw.Title), Summary: strings.TrimSpace(raw.Summary)}
	bodyCount := 0
	for _, seg := range raw.Segments {
		kind := strings.ToLower(strings.TrimSpace(seg.Kind))
		if kind != "intro" && kind != "body" && kind != "synthesis" && kind != "outro" {
			continue
		}
		title := strings.TrimSpace(seg.Title)
		words := clampInt(int(seg.Words), 40, 450)
		if words == 0 {
			continue
		}
		pseg := plannedSegment{Kind: kind, Title: title, Words: words}
		if kind == "body" {
			bodyCount++
			pseg.Index = bodyCount
		}
		out.Segments = append(out.Segments, pseg)
	}
	// count and label body segments
	nBody := 0
	for _, seg := range out.Segments {
		if seg.Kind == "body" {
			nBody++
		}
	}
	for i := range out.Segments {
		if out.Segments[i].Kind == "body" {
			out.Segments[i].Total = nBody
		}
	}
	// minimum viable outline: intro + 1 body + outro (synthesis optional)
	have := map[string]bool{}
	for _, seg := range out.Segments {
		have[seg.Kind] = true
	}
	if !have["intro"] || !have["body"] || !have["outro"] || len(out.Segments) < 4 {
		return nil
	}
	return out
}

// tryPlanEpisode asks the model for an outline. It returns nil when the call
// or the parse fails or the outline is degenerate — callers decide what to do
// (fall back, keep the previous plan, etc.). issues carries feedback from a
// previous plan attempt (e.g. duplication complaints from the judge).
func tryPlanEpisode(ctx context.Context, llmClient LLM, registry *prompts.Registry, topic, summary string, cfg pipelineConfig, issues []string) *outline {
	system, err := registry.Render(prompts.ScriptPlanSystem, nil)
	if err != nil {
		return nil
	}
	issuesText := ""
	if len(issues) > 0 {
		issuesText = strings.Join(issues, "\n")
	}
	user, err := registry.Render(prompts.ScriptPlanUser, map[string]any{
		"Topic":          topic,
		"Summary":        summary,
		"TargetMinutes":  cfg.TargetMinutes,
		"WordBudget":     cfg.WordBudget,
		"WordsPerMinute": cfg.WordsPerMinute,
		"Issues":         issuesText,
	})
	if err != nil {
		return nil
	}
	resp, err := llmClient.Chat(ctx, []llm.Message{
		{Role: "system", Content: system},
		{Role: "user", Content: user},
	}, llm.ChatOptions{ResponseFormat: planSchema})
	if err != nil {
		return nil
	}
	plan := parseOutline(resp.Content)
	if plan == nil {
		return nil
	}
	if strings.TrimSpace(plan.Title) == "" {
		plan.Title = topic
	}
	return plan
}

// planEpisode asks the model for an outline. On any failure or degenerate
// outline it falls back to a deterministic plan.
func planEpisode(ctx context.Context, llmClient LLM, registry *prompts.Registry, topic, summary string, cfg pipelineConfig, issues []string) *outline {
	if plan := tryPlanEpisode(ctx, llmClient, registry, topic, summary, cfg, issues); plan != nil {
		return plan
	}
	return fallbackOutline(cfg.WordBudget, topic)
}

// PlanChecker is the independent llm-as-judge used to review a planned
// episode for duplication between segments. It may be nil — the check is then
// skipped entirely.
type PlanChecker interface {
	// DuplicationIssues returns the duplication issues found in plan, or nil
	// if the plan is clean (or the check could not be performed — the check
	// is advisory and never blocks the pipeline).
	DuplicationIssues(ctx context.Context, topic string, plan *outline) []string
}

// planSegmentsText renders the planned segments as a compact list.
func planSegmentsText(plan *outline) string {
	var segs strings.Builder
	for i, seg := range plan.Segments {
		label := seg.Kind
		if seg.Kind == "body" && seg.Total > 1 {
			label = fmt.Sprintf("%s %d/%d", seg.Kind, seg.Index, seg.Total)
		}
		fmt.Fprintf(&segs, "%d. [%s] %s — ~%d words\n", i+1, label, seg.Title, seg.Words)
	}
	return segs.String()
}

// llmPlanChecker is the critic-LLM-backed plan check.
type llmPlanChecker struct {
	llm      LLM
	registry *prompts.Registry
}

func (c *llmPlanChecker) DuplicationIssues(ctx context.Context, topic string, plan *outline) []string {
	system, err := c.registry.Render(prompts.ScriptPlanCheckSystem, nil)
	if err != nil {
		return nil
	}
	user, err := c.registry.Render(prompts.ScriptPlanCheckUser, map[string]any{
		"Topic":    topic,
		"Segments": planSegmentsText(plan),
	})
	if err != nil {
		return nil
	}
	resp, err := c.llm.Chat(ctx, []llm.Message{
		{Role: "system", Content: system},
		{Role: "user", Content: user},
	}, llm.ChatOptions{ResponseFormat: planCheckSchema})
	if err != nil {
		return nil
	}
	check := parsePlanCheck(resp.Content)
	if check == nil || !check.Duplicated || len(check.Issues) == 0 {
		return nil
	}
	return check.Issues
}

// planCheckerModel is the slice of the decision model the systemone
// implementation needs.
type planCheckerModel interface {
	CheckPlan(ctx context.Context, in decision.PlanInput) (bool, error)
}

// systemonePlanChecker is the systemone-backed plan check: the decision model
// scores a single "is the plan free of duplication?" question (see
// decision.CheckPlan) rather than returning free-text issues — the re-plan
// feedback is a generic message in that case.
type systemonePlanChecker struct {
	model planCheckerModel
}

func (c *systemonePlanChecker) DuplicationIssues(ctx context.Context, topic string, plan *outline) []string {
	in := decision.PlanInput{
		Topic:       topic,
		PlanSummary: planSegmentsText(plan),
	}
	duplicated, err := c.model.CheckPlan(ctx, in)
	if err != nil || !duplicated {
		return nil
	}
	return []string{"Segments appear to overlap — assign each segment a distinct job so the plan does not repeat itself."}
}

// parsePlanCheck extracts the judge's verdict from its (lenient) JSON output.
func parsePlanCheck(content string) *planCheck {
	content = strings.TrimSpace(content)
	content = strings.TrimPrefix(content, "```json")
	content = strings.TrimPrefix(content, "```")
	content = strings.TrimSuffix(content, "```")
	content = strings.TrimSpace(content)
	start := strings.Index(content, "{")
	end := strings.LastIndex(content, "}")
	if start < 0 || end <= start {
		return nil
	}
	var check planCheck
	if err := json.Unmarshal([]byte(content[start:end+1]), &check); err != nil {
		return nil
	}
	return &check
}

// priorSection is one already-written section, carried into later segments'
// prompts for continuity.
type priorSection struct {
	Kind  string
	Title string
	Text  string
	Index int // body segments: 1-based index
	Total int // body segments: total body segments
}

const (
	// priorFullWords caps the immediately previous section's text.
	priorFullWords = 450
	// priorExcerptWords caps earlier sections' excerpts.
	priorExcerptWords = 150
)

func boundedWords(text string, maxWords int) string {
	words := strings.Fields(text)
	if len(words) <= maxWords {
		return text
	}
	return strings.Join(words[:maxWords], " ") + " …"
}

// priorBlock renders previously written sections for continuity. The immediately
// previous section is included in full (capped at the per-segment ceiling);
// earlier sections are short excerpts so the prompt stays bounded.
func priorBlock(prior []priorSection) string {
	if len(prior) == 0 {
		return ""
	}
	var b strings.Builder
	for i, p := range prior {
		label := p.Kind
		if p.Kind == "body" && p.Total > 1 {
			label = fmt.Sprintf("%s %d/%d", p.Kind, p.Index, p.Total)
		}
		maxWords := priorExcerptWords
		if i == len(prior)-1 {
			maxWords = priorFullWords
		}
		fmt.Fprintf(&b, "[%s] %s\n%s\n\n", label, p.Title, boundedWords(p.Text, maxWords))
	}
	return strings.TrimRight(b.String(), "\n")
}

// WriteScript produces one script from the brief. It plans the episode (one
// call), the judge reviews the plan for duplication (advisory; on duplication
// the plan is re-planned once with the judge's issues), then each segment is
// written as raw markdown against its planned target with the earlier
// sections in context, stitching the pieces together.
//
// judge is the independent llm-as-judge used for the duplication check
// (typically the critic LLM; the systemone decision model when the decision
// path is "systemone"). It may be nil — the check is then skipped.
func WriteScript(ctx context.Context, llmClient LLM, judge PlanChecker, registry *prompts.Registry, topic, summary string, docs []documents.Document, issues []string, cfg pipelineConfig) (*Script, error) {
	plan := planEpisode(ctx, llmClient, registry, topic, summary, cfg, nil)
	if judge != nil {
		if dupIssues := judge.DuplicationIssues(ctx, topic, plan); len(dupIssues) > 0 {
			// Re-plan once with the judge's feedback. If the re-plan fails,
			// keep the original plan — the check is advisory and never
			// blocks the pipeline.
			if replanned := tryPlanEpisode(ctx, llmClient, registry, topic, summary, cfg, dupIssues); replanned != nil {
				plan = replanned
			}
		}
	}

	var segments []Segment
	var prior []priorSection
	for _, spec := range plan.Segments {
		seg, err := writeSegmentWithBudget(ctx, llmClient, registry, topic, summary, docs, spec, prior, issues, cfg)
		if err != nil {
			return nil, err
		}
		segments = append(segments, *seg)
		prior = append(prior, priorSection{
			Kind:  spec.Kind,
			Title: seg.Title,
			Text:  seg.Text,
			Index: spec.Index,
			Total: spec.Total,
		})
	}

	// Deterministic post-hoc cleaning: strip echoed instruction noise that
	// occasionally leaks into segments (e.g. "as plain paragraphs.") even
	// when the model otherwise follows the prompt. This runs unconditionally
	// and never meaningfully shortens — it only removes brief instruction
	// fragments, not substantive content.
	for i := range segments {
		segments[i].Text = cleanSegmentText(segments[i].Text)
	}

	// re-derive approx_sec from word count
	wpm := cfg.WordsPerMinute
	for i := range segments {
		wordCount := len(strings.Fields(segments[i].Text))
		sec := float64(wordCount) / float64(wpm) * 60
		if sec > 0 {
			segments[i].ApproxSec = sec
		}
	}
	return &Script{Title: plan.Title, Summary: plan.Summary, Segments: segments}, nil
}

// writeSegmentWithBudget writes one segment, re-writing it once with explicit
// deficit feedback if the draft falls far below its word budget.
func writeSegmentWithBudget(ctx context.Context, llmClient LLM, registry *prompts.Registry, topic, summary string, docs []documents.Document, spec plannedSegment, prior []priorSection, issues []string, cfg pipelineConfig) (*Segment, error) {
	iss := issues
	for attempt := 1; attempt <= 2; attempt++ {
		seg, err := writeSegment(ctx, llmClient, registry, topic, summary, docs, spec, prior, iss, cfg)
		if err != nil {
			return nil, err
		}
		words := len(strings.Fields(seg.Text))
		if attempt == 2 || words >= spec.Words*4/5 {
			return seg, nil
		}
		iss = append(append([]string{}, issues...), fmt.Sprintf("Your last draft of the %s segment was only %d words (target ~%d). Expand it with concrete detail — anecdotes, examples, technical specifics — do not stop early.", spec.Kind, words, spec.Words))
	}
	return nil, fmt.Errorf("unreachable")
}

// writeSegment produces one segment of the episode.
func writeSegment(ctx context.Context, llmClient LLM, registry *prompts.Registry, topic, summary string, docs []documents.Document, spec plannedSegment, prior []priorSection, issues []string, cfg pipelineConfig) (*Segment, error) {
	system, err := registry.Render(prompts.ScriptSegmentSystem, map[string]any{
		"TargetMinutes": cfg.TargetMinutes,
	})
	if err != nil {
		return nil, err
	}
	issuesText := ""
	if len(issues) > 0 {
		issuesText = strings.Join(issues, "\n")
	}
	user, err := registry.Render(prompts.ScriptSegmentUser, map[string]any{
		"Topic":       topic,
		"Summary":     summary,
		"DocsSummary": docsSummary(docs),
		"Kind":        spec.Kind,
		"Index":       spec.Index,
		"Total":       spec.Total,
		"TargetWords": spec.Words,
		"Prior":       priorBlock(prior),
		"Issues":      issuesText,
	})
	if err != nil {
		return nil, err
	}
	resp, err := llmClient.Chat(ctx, []llm.Message{
		{Role: "system", Content: system},
		{Role: "user", Content: user},
	}, llm.ChatOptions{})
	if err != nil {
		return nil, fmt.Errorf("script writer: %w", err)
	}
	seg, err := parseSegment(resp.Content, spec)
	if err != nil {
		return nil, fmt.Errorf("script writer: %w (content: %.300q)", err, resp.Content)
	}
	return seg, nil
}

// parseSegment turns the model's markdown output into a Segment.
func parseSegment(content string, spec plannedSegment) (*Segment, error) {
	content = strings.TrimSpace(content)
	// strip code fences if the model emitted any anyway
	content = strings.TrimSuffix(content, "```")
	content = strings.TrimPrefix(content, "```markdown")
	content = strings.TrimPrefix(content, "```md")
	content = strings.TrimPrefix(content, "```")
	content = strings.TrimSpace(content)
	// drop a leading title line the model may have echoed ("# ...")
	if strings.HasPrefix(content, "#") {
		if idx := strings.Index(content, "\n"); idx >= 0 {
			content = strings.TrimSpace(content[idx+1:])
		} else {
			content = ""
		}
	}
	// drop any markdown heading lines - they are not spoken text
	var paras []string
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "#") {
			continue
		}
		paras = append(paras, line)
	}
	content = strings.Join(paras, "\n\n")
	// remove markdown emphasis markers
	content = strings.NewReplacer("**", "", "__", "", "*", "", "_", "").Replace(content)
	if strings.TrimSpace(content) == "" {
		return nil, fmt.Errorf("segment missing text")
	}
	title := strings.TrimSpace(spec.Title)
	if title == "" {
		title = fallbackTitle(spec)
	}
	return &Segment{
		Kind:  spec.Kind,
		Title: title,
		Text:  content,
	}, nil
}

func fallbackTitle(spec plannedSegment) string {
	switch spec.Kind {
	case "intro":
		return "Intro"
	case "body":
		if spec.Total > 1 {
			return fmt.Sprintf("Body %d", spec.Index)
		}
		return "Body"
	case "synthesis":
		return "Synthesis"
	case "outro":
		return "Outro"
	}
	return spec.Kind
}
