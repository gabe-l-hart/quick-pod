package pipeline

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/gabe-l-hart/podcasts/internal/documents"
	"github.com/gabe-l-hart/podcasts/internal/llm"
	"github.com/gabe-l-hart/podcasts/internal/prompts"
)

var metaSchema = map[string]any{
	"title": "EpisodeMeta",
	"type":  "object",
	"properties": map[string]any{
		"title":   map[string]any{"type": "string"},
		"summary": map[string]any{"type": "string"},
	},
	"required": []string{"title"},
}

var segmentSchema = map[string]any{
	"title": "Segment",
	"type":  "object",
	"properties": map[string]any{
		"kind":       map[string]any{"type": "string", "enum": []string{"intro", "body", "synthesis", "outro"}},
		"title":      map[string]any{"type": "string"},
		"text":       map[string]any{"type": "string"},
		"approx_sec": map[string]any{"type": "number"},
	},
	"required": []string{"kind", "text"},
}

type pipelineConfig struct {
	TargetMinutes   int
	WordsPerMinute  int
	WordBudget      int
}

// docsSummary renders a compact summary of the user's documents.
func docsSummary(docs []documents.Document) string {
	if len(docs) == 0 {
		return "(none)"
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

type segmentSpec struct {
	Kind     string // intro | body | synthesis | outro
	Words    int    // target words
	Index    int    // 1-based index within this kind
	Total    int    // total segments of this kind
}

// segmentPlan splits the word budget across the episode's segments. Body
// carries the bulk so the model (a small one) cannot underwrite a single
// long call — each segment is written separately with its own budget.
func segmentPlan(budget int) []segmentSpec {
	if budget <= 0 {
		budget = 2550
	}
	intro := budget * 10 / 100
	body := budget * 72 / 100
	synth := budget * 8 / 100
	outro := budget - intro - body - synth
	if intro < 40 {
		intro = 40
	}
	if synth < 40 {
		synth = 40
	}
	if outro < 40 {
		outro = 40
	}
	const bodySegments = 4
	perBody := body / bodySegments
	plan := []segmentSpec{{Kind: "intro", Words: intro, Index: 1, Total: 1}}
	for i := 1; i <= bodySegments; i++ {
		plan = append(plan, segmentSpec{Kind: "body", Words: perBody, Index: i, Total: bodySegments})
	}
	plan = append(plan, segmentSpec{Kind: "synthesis", Words: synth, Index: 1, Total: 1})
	plan = append(plan, segmentSpec{Kind: "outro", Words: outro, Index: 1, Total: 1})
	return plan
}

// WriteScript produces one script from the brief. It writes the title and
// summary first, then each segment in order — one model call per segment,
// each with an explicit word budget — and stitches the pieces together.
func WriteScript(ctx context.Context, llmClient LLM, registry *prompts.Registry, topic, summary string, docs []documents.Document, issues []string, cfg pipelineConfig) (*Script, error) {
	meta, err := writeMeta(ctx, llmClient, registry, topic, summary)
	if err != nil {
		return nil, err
	}
	plan := segmentPlan(cfg.WordBudget)
	prior := ""
	var segments []Segment
	for _, spec := range plan {
		seg, err := writeSegmentWithBudget(ctx, llmClient, registry, topic, summary, docs, spec, prior, issues, cfg)
		if err != nil {
			return nil, err
		}
		segments = append(segments, *seg)
		prior = appendPrior(prior, seg.Kind, seg.Title, seg.Text)
	}
	// re-derive approx_sec from word count
	wpm := cfg.WordsPerMinute
	for i := range segments {
		wordCount := len(strings.Fields(segments[i].Text))
		sec := float64(wordCount) / float64(wpm) * 60
		if segments[i].ApproxSec <= 0 {
			segments[i].ApproxSec = sec
		}
	}
	return &Script{Title: meta.Title, Summary: meta.Summary, Segments: segments}, nil
}

type episodeMeta struct{ Title, Summary string }

// writeMeta produces the episode title and one-sentence description.
func writeMeta(ctx context.Context, llmClient LLM, registry *prompts.Registry, topic, summary string) (*episodeMeta, error) {
	system, err := registry.Render(prompts.ScriptMetaSystem, nil)
	if err != nil {
		return nil, err
	}
	user, err := registry.Render(prompts.ScriptMetaUser, map[string]any{
		"Topic":   topic,
		"Summary": summary,
	})
	if err != nil {
		return nil, err
	}
	resp, err := llmClient.Chat(ctx, []llm.Message{
		{Role: "system", Content: system},
		{Role: "user", Content: user},
	}, llm.ChatOptions{ResponseFormat: metaSchema})
	if err != nil {
		return nil, fmt.Errorf("script meta: %w", err)
	}
	raw, err := parseJSONObject(resp.Content, "script meta")
	if err != nil {
		return nil, err
	}
	var m episodeMeta
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("script meta: invalid JSON: %w", err)
	}
	if strings.TrimSpace(m.Title) == "" {
		return nil, fmt.Errorf("script meta: missing title")
	}
	return &m, nil
}

// appendPrior keeps a compact record of what earlier segments covered so each
// segment knows where it sits in the episode.
func appendPrior(prior string, kind, title, text string) string {
	snippet := strings.Join(strings.Fields(strings.TrimSpace(text)), " ")
	if len(snippet) > 140 {
		snippet = snippet[:140] + "…"
	}
	line := fmt.Sprintf("[%s] %s — %s", kind, title, snippet)
	if prior == "" {
		return line
	}
	return prior + "\n" + line
}

// writeSegmentWithBudget writes one segment, re-writing it once with explicit
// deficit feedback if the draft falls far below its word budget.
func writeSegmentWithBudget(ctx context.Context, llmClient LLM, registry *prompts.Registry, topic, summary string, docs []documents.Document, spec segmentSpec, prior string, issues []string, cfg pipelineConfig) (*Segment, error) {
	iss := issues
	for attempt := 1; attempt <= 2; attempt++ {
		seg, err := writeSegment(ctx, llmClient, registry, topic, summary, docs, spec, prior, iss, cfg)
		if err != nil {
			return nil, err
		}
		words := len(strings.Fields(seg.Text))
		if attempt == 2 || words >= spec.Words*3/4 {
			return seg, nil
		}
		iss = append(append([]string{}, issues...), fmt.Sprintf("Your last draft of the %s segment was only %d words (target ~%d). Expand it with concrete detail — anecdotes, examples, technical specifics — do not stop early.", spec.Kind, words, spec.Words))
	}
	return nil, fmt.Errorf("unreachable")
}

// writeSegment produces one segment of the episode.
func writeSegment(ctx context.Context, llmClient LLM, registry *prompts.Registry, topic, summary string, docs []documents.Document, spec segmentSpec, prior string, issues []string, cfg pipelineConfig) (*Segment, error) {
	system, err := registry.Render(prompts.ScriptSegmentSystem, nil)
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
		"Prior":       prior,
		"Issues":      issuesText,
	})
	if err != nil {
		return nil, err
	}
	resp, err := llmClient.Chat(ctx, []llm.Message{
		{Role: "system", Content: system},
		{Role: "user", Content: user},
	}, llm.ChatOptions{ResponseFormat: segmentSchema})
	if err != nil {
		return nil, fmt.Errorf("script writer: %w", err)
	}
	seg, err := parseSegment(resp.Content, spec.Kind)
	if err != nil {
		return nil, fmt.Errorf("script writer: %w (content: %.300q)", err, resp.Content)
	}
	return seg, nil
}

// parseSegment decodes one segment, tolerating code fences and prose.
func parseSegment(content, kind string) (*Segment, error) {
	content = strings.TrimSpace(content)
	content = strings.TrimPrefix(content, "```json")
	content = strings.TrimPrefix(content, "```")
	content = strings.TrimSuffix(content, "```")
	content = strings.TrimSpace(content)
	start := strings.Index(content, "{")
	end := strings.LastIndex(content, "}")
	if start < 0 || end <= start {
		return nil, fmt.Errorf("no JSON object found")
	}
	content = content[start : end+1]
	var seg Segment
	if err := json.Unmarshal([]byte(content), &seg); err != nil {
		return nil, fmt.Errorf("invalid segment JSON: %w", err)
	}
	if seg.Kind == "" {
		seg.Kind = kind
	}
	if strings.TrimSpace(seg.Text) == "" {
		return nil, fmt.Errorf("segment missing text")
	}
	if seg.Title == "" {
		seg.Title = strings.Title(seg.Kind)
	}
	return &seg, nil
}

// parseJSONObject extracts the JSON object from a response.
func parseJSONObject(content, what string) ([]byte, error) {
	content = strings.TrimSpace(content)
	content = strings.TrimPrefix(content, "```json")
	content = strings.TrimPrefix(content, "```")
	content = strings.TrimSuffix(content, "```")
	content = strings.TrimSpace(content)
	start := strings.Index(content, "{")
	end := strings.LastIndex(content, "}")
	if start < 0 || end <= start {
		return nil, fmt.Errorf("%s: no JSON object found", what)
	}
	return []byte(content[start : end+1]), nil
}
