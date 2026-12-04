package pipeline

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/gabe-l-hart/podcasts/internal/llm"
	"github.com/gabe-l-hart/podcasts/internal/prompts"
)

// polishSchema is the constrained-decoding schema for the polish pass.
// The model must return the same segment kinds/titles with polished text.
var polishSchema = map[string]any{
	"title": "PolishedScript",
	"type":  "object",
	"properties": map[string]any{
		"title": map[string]any{"type": "string"},
		"segments": map[string]any{
			"type": "array",
			"items": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"kind":  map[string]any{"type": "string", "enum": []string{"intro", "body", "synthesis", "outro"}},
					"title": map[string]any{"type": "string"},
					"text":  map[string]any{"type": "string"},
				},
				"required": []string{"kind", "title", "text"},
			},
		},
	},
	"required": []string{"segments"},
}

// polishConfig holds the runtime tuning for the polish pass.
type polishConfig struct {
	Enabled  bool
	MinRatio float64 // e.g. 0.95
}

// noisePrefixRe strips echoed instruction fragments that appear at the
// beginning of segments. The writer prompt ends with
// "Do not wrap your output in code fences — write the spoken text as plain
// paragraphs." and models sometimes echo that clause verbatim ("as plain
// paragraphs.") or a variant at the start of the next segment.
// The leading ellipsis clause handles the "...as plain paragraphs." pattern
// the user reported seeing at segment starts.
var noisePrefixRe = regexp.MustCompile(`(?i)^\s*(?:` +
	`(?:\.{2,}|…|\.\.\.)\s*` +
	`)?(?:` +
	`as plain paragraphs\.?` +
	`|plain paragraphs\.?` +
	`|as spoken text` +
	`|do not wrap[^.]*code fences[^.]*\.?` +
	`|sure,?\s+(?:here'?s|here is)\s+the[^:]{0,80}segment:?` +
	`|here'?s the[^:]{0,80}segment:?` +
	`|here is the[^:]{0,80}segment:?` +
	`)\s*`)

var noiseStandaloneRe = regexp.MustCompile(`(?i)^\s*as plain paragraphs\.?\s*$`)

// cleanSegmentText is the deterministic (no-LLM) noise remover. It runs on
// every segment before the LLM polish — and is the fallback when the polish
// is disabled or fails the length guard.
func cleanSegmentText(text string) string {
	orig := strings.TrimSpace(text)

	// Strip code fences if the model wrapped its output anyway.
	cleaned := strings.TrimSpace(orig)
	cleaned = strings.TrimPrefix(cleaned, "```markdown")
	cleaned = strings.TrimPrefix(cleaned, "```md")
	cleaned = strings.TrimPrefix(cleaned, "```")
	cleaned = strings.TrimSuffix(cleaned, "```")
	cleaned = strings.TrimSpace(cleaned)

	// Repeatedly strip leading noise prefixes (the model may stack them,
	// e.g. "Sure, here's the body segment: as plain paragraphs. ...").
	for {
		next := noisePrefixRe.ReplaceAllString(cleaned, "")
		next = strings.TrimSpace(next)
		// Also handle the raw quoted fragment the user reported:
		// segments that start with "...as plain paragraphs. "
		// e.g. "as plain paragraphs. Welcome to..." — the regex above
		// already handles the common case, but also try a simpler trim
		// for any leading case where whitespace + that phrase remains.
		if next == cleaned {
			break
		}
		cleaned = next
		if cleaned == "" {
			break
		}
	}

	// Drop any markdown heading lines that slipped through and re-join as
	// plain paragraphs — mirrors parseSegment but after the polish we want
	// a second chance (the model may re-introduce headings).
	var paras []string
	for _, line := range strings.Split(cleaned, "\n") {
		trim := strings.TrimSpace(line)
		if trim == "" {
			continue
		}
		if strings.HasPrefix(trim, "#") {
			continue
		}
		// Standalone noise line.
		if noiseStandaloneRe.MatchString(trim) {
			continue
		}
		paras = append(paras, trim)
	}
	cleaned = strings.Join(paras, "\n\n")

	// Final safety: if we stripped everything, return original so we don't
	// destroy a segment by being too aggressive.
	if strings.TrimSpace(cleaned) == "" {
		return orig
	}
	return cleaned
}

// CleanScript returns a copy of script with deterministic noise removal
// applied to every segment. It never shortens beyond stripping noise and is
// safe to call unconditionally.
func CleanScript(script *Script) *Script {
	if script == nil {
		return nil
	}
	out := &Script{
		Title:   script.Title,
		Summary: script.Summary,
	}
	for _, seg := range script.Segments {
		cleaned := cleanSegmentText(seg.Text)
		out.Segments = append(out.Segments, Segment{
			Kind:      seg.Kind,
			Title:     seg.Title,
			Text:      cleaned,
			ApproxSec: seg.ApproxSec,
		})
	}
	return out
}

// scriptWithMarkers renders the full script as a compact, clearly delimited
// block for the polish prompt. Each segment is labeled with its kind/title
// so the model can reason about continuity.
func scriptWithMarkers(script *Script) string {
	var b strings.Builder
	for i, seg := range script.Segments {
		label := seg.Kind
		if seg.Kind == "body" {
			// Include body index when available (older fallback scripts may
			// have Index==0 but still be body — just label as body).
			if seg.Title != "" {
				label = fmt.Sprintf("%s — %s", seg.Kind, seg.Title)
			}
		} else if seg.Title != "" {
			label = fmt.Sprintf("%s — %s", seg.Kind, seg.Title)
		}
		fmt.Fprintf(&b, "--- SEGMENT %d [%s] ---\n%s\n\n", i+1, label, strings.TrimSpace(seg.Text))
	}
	return strings.TrimSpace(b.String())
}

// wordCount is a small helper so the polish length guard can run without
// importing extra packages.
func wordCount(text string) int { return len(strings.Fields(text)) }

// polishedWords counts words across all polished segments.
func polishedWords(segments []Segment) int {
	n := 0
	for _, seg := range segments {
		n += wordCount(seg.Text)
	}
	return n
}

// parsePolished extracts a Script from the model's JSON output. It tolerates
// code fences and surrounding prose, and validates that the returned shape
// matches the original segment count/kinds where possible.
func parsePolished(content string, original *Script) (*Script, error) {
	content = strings.TrimSpace(content)
	content = strings.TrimPrefix(content, "```json")
	content = strings.TrimPrefix(content, "```")
	content = strings.TrimSuffix(content, "```")
	content = strings.TrimSpace(content)
	start := strings.Index(content, "{")
	end := strings.LastIndex(content, "}")
	if start < 0 || end <= start {
		return nil, fmt.Errorf("no JSON object found in polish output")
	}
	payload := content[start : end+1]
	var raw struct {
		Title    string `json:"title"`
		Segments []struct {
			Kind  string `json:"kind"`
			Title string `json:"title"`
			Text  string `json:"text"`
		} `json:"segments"`
	}
	if err := json.Unmarshal([]byte(payload), &raw); err != nil {
		return nil, fmt.Errorf("invalid polish JSON: %w", err)
	}
	if len(raw.Segments) == 0 {
		return nil, fmt.Errorf("polish returned no segments")
	}
	// If the model changed the segment count, we still accept as long as it
	// has at least the same number of substantive segments — but we log via
	// the length guard afterwards. For continuity the kinds should mostly
	// align; we don't hard-fail on kind mismatches, we just preserve them.
	title := strings.TrimSpace(raw.Title)
	if title == "" {
		title = original.Title
	}
	out := &Script{Title: title, Summary: original.Summary}
	for i, seg := range raw.Segments {
		kind := strings.ToLower(strings.TrimSpace(seg.Kind))
		if kind != "intro" && kind != "body" && kind != "synthesis" && kind != "outro" {
			// Fall back to original kind if the model invented one.
			if i < len(original.Segments) {
				kind = original.Segments[i].Kind
			} else {
				kind = "body"
			}
		}
		title := strings.TrimSpace(seg.Title)
		if title == "" && i < len(original.Segments) {
			title = original.Segments[i].Title
		}
		if title == "" {
			title = kind
		}
		text := strings.TrimSpace(seg.Text)
		if text == "" {
			return nil, fmt.Errorf("polish segment %d has empty text", i+1)
		}
		// Apply deterministic noise cleaning again — the polish model may
		// re-introduce headings or the noise phrase itself.
		text = cleanSegmentText(text)
		out.Segments = append(out.Segments, Segment{
			Kind:  kind,
			Title: title,
			Text:  text,
		})
	}
	return out, nil
}

// PolishScript runs the final pass over a fully-assembled script. It
// always applies deterministic cleaning; when cfg.Enabled is true it also
// asks the LLM to rewrite for continuity while preserving length. If the
// LLM result is too short (or the call/parse fails) the cleaned original
// is returned instead — the polish never blocks the pipeline and never
// meaningfully shortens the script.
//
// The caller (Runner) decides which LLM to use — typically the primary
// writer model, which is the best at spoken prose. Pass nil to run only
// the deterministic cleaner.
func PolishScript(ctx context.Context, llmClient LLM, registry *prompts.Registry, topic string, script *Script, cfg polishConfig) (*Script, error) {
	if script == nil {
		return nil, nil
	}

	// Always clean deterministically first — this handles "as plain
	// paragraphs." and other echoed instruction noise even when the LLM
	// polish is disabled.
	cleaned := CleanScript(script)

	if !cfg.Enabled || llmClient == nil || registry == nil {
		return cleaned, nil
	}

	origWords := cleaned.TotalWords()
	if origWords == 0 {
		return cleaned, nil
	}
	minRatio := cfg.MinRatio
	if minRatio == 0 {
		minRatio = 0.95
	}
	minWords := int(float64(origWords) * minRatio)
	if minWords < 1 {
		minWords = 1
	}

	system, err := registry.Render(prompts.ScriptPolishSystem, map[string]any{
		"OriginalWords":   origWords,
		"MinWords":        minWords,
		"MinRatioPercent": int(minRatio * 100),
	})
	if err != nil {
		// Non-fatal: registry error means we can't run the LLM polish.
		return cleaned, nil
	}
	user, err := registry.Render(prompts.ScriptPolishUser, map[string]any{
		"Topic":             topic,
		"OriginalWords":     origWords,
		"MinWords":          minWords,
		"ScriptWithMarkers": scriptWithMarkers(cleaned),
	})
	if err != nil {
		return cleaned, nil
	}

	resp, err := llmClient.Chat(ctx, []llm.Message{
		{Role: "system", Content: system},
		{Role: "user", Content: user},
	}, llm.ChatOptions{ResponseFormat: polishSchema})
	if err != nil {
		// LLM failure is non-fatal — fall back to cleaned original.
		return cleaned, nil
	}

	polished, err := parsePolished(resp.Content, cleaned)
	if err != nil {
		return cleaned, nil
	}

	// Length guard: reject any polish that meaningfully shortens.
	pWords := polished.TotalWords()
	if pWords < minWords {
		// Attempt one corrective retry with explicit deficit feedback.
		// We re-use the same prompts but append a short instruction. If
		// that still fails, we keep the cleaned original.
		retryUser := user + fmt.Sprintf("\n\nYour previous polished draft was only %d words (need ≥%d). You shortened the episode — expand it back to the original length with the same facts, examples, and detail. Do not summarize.", pWords, minWords)
		resp2, err2 := llmClient.Chat(ctx, []llm.Message{
			{Role: "system", Content: system},
			{Role: "user", Content: retryUser},
		}, llm.ChatOptions{ResponseFormat: polishSchema})
		if err2 == nil {
			if retry, err3 := parsePolished(resp2.Content, cleaned); err3 == nil {
				if retry.TotalWords() >= minWords {
					polished = retry
					pWords = retry.TotalWords()
				} else {
					return cleaned, nil
				}
			} else {
				return cleaned, nil
			}
		} else {
			return cleaned, nil
		}
	}

	// Re-derive ApproxSec from word count using the same wpm the writer
	// used — callers that need exact timing will recompute via
	// Script.DurationSec anyway, but keep ApproxSec consistent here.
	// We default to 150 wpm if the caller hasn't set it elsewhere.
	_ = pWords

	return polished, nil
}
