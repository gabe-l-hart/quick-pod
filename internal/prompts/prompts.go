// Package prompts centralizes every LLM prompt used by the pipeline.
//
// Defaults are baked into the binary so the tool works out of the box. Users
// can override any prompt in three ways (priority: inline > file > default):
//   - config "prompts.overrides": map[string]string with inline text
//   - config "prompts.files": map[string]string with file paths
//
// Templates use Go text/template syntax and are rendered with a data map.
package prompts

import (
	"bytes"
	"fmt"
	"os"
	"strings"
	"text/template"
)

// Names of the prompts the pipeline uses. Keep this list stable — config files
// and docs refer to these names.
const (
	ResearchSystem          = "research.system"
	ResearchUser            = "research.user"
	SummarizeSystem         = "summarize.system"
	SummarizeUser           = "summarize.user"
	ScriptPlanSystem        = "script.plan.system"
	ScriptPlanUser          = "script.plan.user"
	ScriptPlanCheckSystem   = "script.plan_check.system"
	ScriptPlanCheckUser     = "script.plan_check.user"
	ScriptSegmentSystem     = "script.segment.system"
	ScriptSegmentUser       = "script.segment.user"
	ScriptPolishSystem      = "script.polish.system"
	ScriptPolishUser        = "script.polish.user"
	CriticSystem            = "critic.system"
	CriticUser              = "critic.user"
	DecisionTopicFit        = "decision.topic_fit"
	DecisionAccuracy        = "decision.accuracy"
	DecisionCoverage        = "decision.coverage"
	DecisionLength          = "decision.length"
	DecisionEngagement      = "decision.engagement"
	DecisionPlanDuplication = "decision.plan_duplication"
)

var defaults = map[string]string{
	ResearchSystem: `You are a research assistant for a podcast producer.

Your job: gather accurate, well-cited context on the given topic using the tools
at your disposal.

Rules:
- Use the tools; do not answer from memory without grounding.
- Prefer primary sources (arXiv, trusted sources) over secondary commentary.
- Use read_document for the user's documents when they are in scope.
- If a tool fails, note the failure and continue with what you have.
- Never fabricate citations; only cite sources that appear in tool results.

When you are done, write the final Markdown brief in exactly this format:

## Key findings
- one finding per line, each ending with its citation as [n]

## Worthy of a podcast moment
- 2-4 concrete moments the podcast should capture

## Sources
- [n] URL — title`,

	ResearchUser: `Topic: {{.Topic}}

Documents provided by the user (use them first; call read_document to inspect one):
{{.DocsSummary}}

Trusted sources you may fetch with fetch_url:
{{.TrustedSources}}

Search tools (web_search / arxiv_search) return results with citation numbers [n].
When fetching a URL with fetch_url the returned content is the only thing that is grounded; snippets from search results are orientation only.

Research the topic thoroughly, then write the final Markdown brief following the
system-prompt format. Cite [n] inline.`,

	SummarizeSystem: `You are a summarizer for a podcast producer.

Condense a research brief into a tight summary that preserves every key fact,
source attribution and quote that would matter for a podcast episode{{if .TargetMinutes}} (target ~{{.TargetMinutes}} minutes){{end}}.
No fluff, no headers. Keep inline citations ([n]).`,

	SummarizeUser: `Research brief:
{{.Brief}}

Summarize it for a podcast scriptwriter. Keep inline citations ([n]).`,

	ScriptPlanSystem: `You are a podcast producer. You plan the structure of a
spoken-word episode before it is written.

Rules for the plan:
- title: an engaging episode title (a few words, no quotes)
- summary: one sentence describing the episode
- one segment per planned section, each with:
    kind: intro | body | synthesis | outro
    title: a short segment title
    words: the target spoken word count for the segment
- The body segments carry the bulk of the word budget (~70%).
- Each segment must target AT MOST 450 spoken words — the writer cannot
  reliably exceed that in one call. Use at least 4-5 body segments to reach
  the total.
- The word targets must sum to roughly 10-15% ABOVE the episode target (e.g.
  ~2900 words for a 2550-word target) — the writer typically delivers ~85%
  of each segment target.`,

	ScriptPlanUser: `Topic: {{.Topic}}

Brief (the only source of facts — read it carefully):
{{.Summary}}

Target: about {{.TargetMinutes}} minutes, roughly {{.WordBudget}} words at {{.WordsPerMinute}} wpm.
{{if .Issues}}
Issues from a previous plan attempt (fix these):
{{.Issues}}

{{end}}Produce the plan now.`,

	ScriptPlanCheckSystem: `You are a critical editor for a podcast episode plan.

You are given the planned structure of a spoken-word podcast episode: its segments
(kind, title, target word count). Judge the plan BEFORE it is written.

Rules:
- Look for duplication between segments: two segments whose planned scope covers
  the same ground.
- The body segments must develop distinct points; the intro, synthesis and outro
  must not repeat each other or the bodies.
- A plan is clean when every segment has a distinct job.

Your output MUST be a JSON object matching the required schema, with:
  duplicated (boolean), issues (array of concrete strings — each names the segments
  that overlap and what they overlap on).
Set duplicated to false and issues to [] when no duplication is found.`,

	ScriptPlanCheckUser: `Topic: {{.Topic}}

Planned segments:
{{.Segments}}

Look for duplication between these segments. Reply with the JSON object only.`,

	ScriptSegmentSystem: `You are a podcast writer.

Write ONE segment of a spoken-word podcast episode{{if .TargetMinutes}} (target ~{{.TargetMinutes}} minutes total){{end}} about the given
topic. You are NOT writing the whole episode.

Rules:
- Ground every fact in the research brief and the provided documents. Never
  invent facts, quotes, statistics or names.
- Sound natural spoken: short sentences. No markdown headers, no stage directions,
  no emoji, no bullet points.
- Write approximately the word count given in the prompt. Do not pad, do not
  shortcut, do not stop early - carry the segment with concrete detail.
- Stay in the segment's register (intro welcomes, body expands, synthesis pulls
  together, outro closes). Do not narrate the structure to the audience.

Your output is plain spoken text, as paragraphs. Do not add any heading, title
line, markdown, or commentary.`,

	ScriptSegmentUser: `Topic: {{.Topic}}

Research brief (the only source of facts — read it carefully):
{{.Summary}}

{{if .DocsSummary}}Provided documents (only if they matter to the topic):
{{.DocsSummary}}

{{end}}Segment to write: {{.Kind}}{{if gt .Total 1}} — segment {{.Index}} of {{.Total}}{{end}}
Target: ~{{.TargetWords}} words of spoken text.
{{if .Prior}}Previous sections already covered — use them for continuity: do not repeat
their content, never contradict them, and flow from where the last section left off.
{{.Prior}}

{{end}}{{if .Issues}}Issues from a previous attempt (fix these):
{{.Issues}}

{{end}}Write the {{.Kind}} segment now. Do not wrap your output in code fences — write the spoken text as plain paragraphs.`,

	CriticSystem: `You are a critical editor for a podcast.

Score the draft script against the topic and the research brief, from 0.0 to 1.0
in each dimension:
- topic_fit: how well the script addresses the user's topic
- accuracy: grounded in the brief and documents; penalize invented or unsupported facts
- coverage: does it cover the key findings, not just one aspect
- length: {{if .TargetMinutes}}{{.TargetMinutes}} minutes{{else}}the target duration{{end}} at the given words-per-minute — penalize badly over or under
- engagement: would a listener follow and stay with it

Overall score is the weighted average of the five (fit 0.25, accuracy 0.3, coverage 0.2, length 0.15, engagement 0.1).
Only pass when the overall score is >= {{.PassThreshold}} AND accuracy is high.

Your output MUST be a JSON object matching the required schema, with:
  score, topic_fit, accuracy, coverage, length, engagement, issues (array of
  concrete, actionable strings), pass (boolean)`,

	CriticUser: `Topic: {{.Topic}}

Duration target: {{.TargetMinutes}} minutes, {{.WPM}} wpm (~{{.WordBudget}} words).

Brief highlights:
{{.Brief}}

Draft script:
{{.Script}}

Score the script per the system prompt.`,

	DecisionTopicFit: `Does the draft podcast script clearly address the user's topic? Fully meets means the script clearly and thoroughly addresses the topic, and every part ties back to it; fails means the script misses or drifts from the topic.`,

	DecisionAccuracy: `Is the draft podcast script accurate and grounded? Fully meets means every fact is supported by the research brief and the provided documents — no invented or unsupported claims; fails means invented or mostly unsupported facts.`,

	DecisionCoverage: `Does the draft podcast script cover the key findings of the research brief? Fully meets means the key findings are covered, not just one aspect; fails means most key findings are missing.`,

	DecisionLength: `Is the draft podcast script in the target duration range{{if .TargetMinutes}} (~{{.TargetMinutes}} minutes){{end}} at the given words-per-minute? Fully meets means it lands in the target range; fails means it is badly over or under.`,

	DecisionEngagement: `Would a listener follow and stay with the draft podcast script? Fully meets means a listener would follow and stay engaged throughout; fails means a listener would disengage or lose the thread.`,

	DecisionPlanDuplication: `Is the planned episode free of duplication between segments? Fully meets means every segment has a distinct job — no two segments cover the same ground; fails means one or more segments cover the same ground as another segment.`,

	ScriptPolishSystem: `You are a podcast editor polishing a draft episode.

You have the full draft as ordered segments (intro → bodies → synthesis → outro).
Your job is ONLY to rewrite for segment continuity and remove noise. You must not
shorten the episode in any significant way.

Hard rules:
- PRESERVE LENGTH: the polished script MUST be at least {{.MinRatioPercent}}% of the original word count (original ~{{.OriginalWords}} words → need at least {{.MinWords}} words). Do not summarize, do not cut anecdotes, examples, technical detail, or closing thoughts. It is better to leave a slightly awkward transition than to delete content.
- PRESERVE FACTS: do not invent new facts, statistics, quotes, numbers, names, or sources. Only rephrase what is already there.
- REMOVE NOISE: strip echoed instruction fragments (e.g. "as plain paragraphs", "Do not wrap your output in code fences", "Here is the ... segment"), code fences, markdown headings/bullet points, bracketed stage directions, and repeated welcome/intro openers that appear at the start of every body segment.
- FIX CONTINUITY: smooth abrupt jumps between segments, deduplicate sentences that restate the previous segment's closing, ensure pronouns and narrative progression flow, unify narrator voice. Keep each segment in its register (intro welcomes, body develops, synthesis ties together, outro closes) — do not narrate the structure to the audience.
- STYLE: short spoken sentences, warm open delivery. No markdown, no bullet points, no emoji, no headings. Plain paragraphs per segment.
- If you cannot preserve length for a segment, return its original text verbatim for that segment.`,

	ScriptPolishUser: `Topic: {{.Topic}}

Original script (~{{.OriginalWords}} words, must stay >= {{.MinWords}} words to preserve length). Segments in order:
{{.ScriptWithMarkers}}

Rewrite each segment's text for continuity and noise removal, preserving all substantive content and length. Return JSON matching the required schema (title + segments with kind/title/text).`,
}

// Registry renders the centralized prompts.
type Registry struct {
	tmpl   map[string]*template.Template
	source map[string]string // name -> "default" | "inline" | "file"
}

// New builds a Registry from the baked-in defaults, then applies file overrides
// and (highest priority) inline overrides. Returned error is non-fatal per-prompt:
// invalid prompt text makes the registry unable to render that prompt.
func New(overrides map[string]string, files map[string]string) (*Registry, error) {
	r := &Registry{
		tmpl:   make(map[string]*template.Template, len(defaults)),
		source: make(map[string]string, len(defaults)),
	}
	for name, text := range defaults {
		t, err := template.New(name).Parse(text)
		if err != nil {
			return nil, fmt.Errorf("parse default prompt %q: %w", name, err)
		}
		r.tmpl[name] = t
		r.source[name] = "default"
	}
	// file overrides
	for name, file := range files {
		if _, known := defaults[name]; !known {
			return nil, fmt.Errorf("unknown prompt name %q in files", name)
		}
		raw, err := os.ReadFile(file)
		if err != nil {
			return nil, fmt.Errorf("read prompt file %q: %w", file, err)
		}
		t, err := template.New(name).Parse(string(raw))
		if err != nil {
			return nil, fmt.Errorf("parse prompt %q from %q: %w", name, file, err)
		}
		r.tmpl[name] = t
		r.source[name] = "file"
	}
	// inline overrides win over files
	for name, text := range overrides {
		if _, known := defaults[name]; !known {
			return nil, fmt.Errorf("unknown prompt name %q in overrides", name)
		}
		t, err := template.New(name).Parse(text)
		if err != nil {
			return nil, fmt.Errorf("parse inline prompt %q: %w", name, err)
		}
		r.tmpl[name] = t
		r.source[name] = "inline"
	}
	return r, nil
}

// Names is the list of known prompt names (stable order).
func (r *Registry) Names() []string {
	names := make([]string, 0, len(r.tmpl))
	for _, n := range []string{ResearchSystem, ResearchUser, SummarizeSystem, SummarizeUser, ScriptPlanSystem, ScriptPlanUser, ScriptPlanCheckSystem, ScriptPlanCheckUser, ScriptSegmentSystem, ScriptSegmentUser, ScriptPolishSystem, ScriptPolishUser, CriticSystem, CriticUser, DecisionTopicFit, DecisionAccuracy, DecisionCoverage, DecisionLength, DecisionEngagement, DecisionPlanDuplication} {
		names = append(names, n)
	}
	return names
}

// Source reports where the prompt comes from: "default" | "file" | "inline".
func (r *Registry) Source(name string) string {
	return r.source[name]
}

// Render executes the named template with data. An unknown name is an error.
func (r *Registry) Render(name string, data any) (string, error) {
	t, ok := r.tmpl[name]
	if !ok {
		return "", fmt.Errorf("unknown prompt %q", name)
	}
	var buf bytes.Buffer
	if err := t.Execute(&buf, data); err != nil {
		return "", fmt.Errorf("render prompt %q: %w", name, err)
	}
	out := buf.String()
	return strings.TrimSpace(out) + "\n", nil
}

// Load reads all overrides from config and returns a registry.
func Load(inline map[string]string, files map[string]string) (*Registry, error) {
	return New(inline, files)
}
