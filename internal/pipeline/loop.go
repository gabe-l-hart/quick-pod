package pipeline

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/gabe-l-hart/podcasts/internal/config"
	"github.com/gabe-l-hart/podcasts/internal/decision"
	"github.com/gabe-l-hart/podcasts/internal/documents"
	"github.com/gabe-l-hart/podcasts/internal/llm"
	"github.com/gabe-l-hart/podcasts/internal/prompts"
	"github.com/gabe-l-hart/podcasts/internal/research"
)

// Result is the outcome of one pipeline run.
type Result struct {
	Script     *Script
	Critique   *Critique
	Decision   *decision.Result
	Brief      *research.Brief
	Summary    string
	Iterations []Iteration
}

// Iteration is one research+write+critique round.
type Iteration struct {
	N        int
	Script   *Script
	Critique *Critique
	Decision *decision.Result
}

// Runner drives the loop.
type Runner struct {
	Cfg        *config.Config
	Prompts    *prompts.Registry
	Docs       []documents.Document
	Primary    LLM            // research/summarize/write (primary LLM)
	Critic     LLM            // independent critic LLM
	Decision   decision.Model // nil for the llm decision path
	Research   *research.Agent
	TimeBudget time.Duration
	// Logf receives progress messages (may be nil).
	Logf func(format string, args ...any)
	// OnProgress is called after each meaningful step with the current Result.
	// It is used to checkpoint progress so a failed run leaves a trail.
	// Errors from the callback are ignored; it must not block the pipeline.
	OnProgress func(*Result)
}

func (r *Runner) log(format string, args ...any) {
	if r.Logf != nil {
		r.Logf(format, args...)
	}
}

func (r *Runner) safeProgress(res *Result) {
	if r.OnProgress == nil || res == nil {
		return
	}
	// Recover from panics in the callback so a checkpoint failure doesn't
	// kill the pipeline. The callback is expected to handle its own errors.
	defer func() { _ = recover() }()
	r.OnProgress(res)
}

// Run executes research → write → critique → decision until the verdict is a pass
// or the iteration cap is reached.
func (r *Runner) Run(ctx context.Context) (*Result, error) {
	brief, summary, err := r.DoResearch(ctx)
	if err != nil {
		// Even on research/summarize failure, checkpoint what we have so the
		// failure leaves a trail. If brief is available, include it.
		if brief != nil && r.OnProgress != nil {
			// Best-effort checkpoint with partial research.
			r.OnProgress(&Result{Brief: brief, Summary: summary})
		}
		return nil, err
	}
	// Checkpoint after successful research before entering the loop.
	if r.OnProgress != nil {
		r.OnProgress(&Result{Brief: brief, Summary: summary})
	}
	return r.DoScriptLoop(ctx, brief, summary)
}

// DoResearch runs the research agent and summarizes the brief.
func (r *Runner) DoResearch(ctx context.Context) (*research.Brief, string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	deadline := time.After(r.TimeBudget)
	cfg := r.Cfg

	// 1. Research (once)
	r.log("research: running agent (max %d steps)", cfg.Pipeline.MaxResearchSteps)
	select {
	case <-deadline:
		return nil, "", fmt.Errorf("time budget exhausted before research finished")
	case <-ctx.Done():
		return nil, "", ctx.Err()
	default:
	}
	brief, err := r.Research.Run(ctx, r.Primary)
	if err != nil {
		return nil, "", fmt.Errorf("research: %w", err)
	}
	r.log("research: done (%d sources, %d failures)", len(brief.Sources), len(brief.Failures))
	// Checkpoint partial research immediately so a summarize failure still
	// leaves research.md behind.
	if r.OnProgress != nil {
		r.safeProgress(&Result{Brief: brief, Summary: ""})
	}

	// 2. Summarize the brief for the writer
	summary, err := r.Summarize(ctx, brief.Text)
	if err != nil {
		// Return brief even on summarize failure so the caller can checkpoint.
		return brief, "", fmt.Errorf("summarize: %w", err)
	}
	return brief, summary, nil
}

// DoScriptLoop runs the write→critique→decision loop using an existing brief.
func (r *Runner) DoScriptLoop(ctx context.Context, brief *research.Brief, summary string) (*Result, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	cfg := r.Cfg

	// 3. Loop
	pc := pipelineConfig{
		TargetMinutes:  cfg.Pipeline.TargetMinutes,
		WordsPerMinute: cfg.Pipeline.WordsPerMinute,
		WordBudget:     cfg.WordBudget(),
	}
	var issues []string
	var iterations []Iteration
	var lastScript *Script
	var lastCritique *Critique
	var lastDecision *decision.Result
	minWords := minWordsFor(cfg)

	for iter := 1; iter <= cfg.Pipeline.MaxIterations; iter++ {
		issues = nil
		select {
		case <-ctx.Done():
			r.safeProgress(&Result{Brief: brief, Summary: summary, Iterations: iterations, Script: lastScript, Critique: lastCritique, Decision: lastDecision})
			return nil, ctx.Err()
		case <-time.After(r.TimeBudget):
			r.safeProgress(&Result{Brief: brief, Summary: summary, Iterations: iterations, Script: lastScript, Critique: lastCritique, Decision: lastDecision})
			return nil, fmt.Errorf("time budget exhausted at iteration %d", iter)
		default:
		}

		r.log("iteration %d/%d: writing script", iter, cfg.Pipeline.MaxIterations)
		script, err := WriteScript(ctx, r.Primary, r.planChecker(), r.Prompts, r.Research.Topic, summary, r.Docs, issues, pc)
		if err != nil {
			r.safeProgress(&Result{Brief: brief, Summary: summary, Iterations: iterations, Script: lastScript, Critique: lastCritique, Decision: lastDecision})
			return nil, fmt.Errorf("iteration %d: %w", iter, err)
		}
		r.log("iteration %d: script ready (%d words)", iter, script.TotalWords())

		// Final polish pass: deterministic noise removal always runs; LLM
		// continuity rewrite runs only when pipeline.polish.enabled. The polish
		// never meaningfully shortens — it is guarded by MinRatio and falls
		// back to the cleaned original on any failure.
		if polished, perr := PolishScript(ctx, r.Primary, r.Prompts, r.Research.Topic, script, polishConfig{
			Enabled:  cfg.Pipeline.Polish.Enabled,
			MinRatio: cfg.Pipeline.Polish.MinRatio,
		}); perr == nil && polished != nil {
			if polished.TotalWords() != script.TotalWords() {
				r.log("iteration %d: polished script (%d → %d words, ratio %.2f)", iter, script.TotalWords(), polished.TotalWords(), float64(polished.TotalWords())/float64(max(1, script.TotalWords())))
			} else if cfg.Pipeline.Polish.Enabled {
				r.log("iteration %d: polished script (%d words, cleaned)", iter, polished.TotalWords())
			}
			script = polished
		}

		r.log("iteration %d: critiquing", iter)
		critique, err := CritiqueScript(ctx, r.Critic, r.Prompts, r.Research.Topic, summary, script, pc, cfg.Pipeline.PassThreshold)
		if err != nil {
			// We have a script but no critique — still checkpoint the script as progress
			r.safeProgress(&Result{Brief: brief, Summary: summary, Iterations: iterations, Script: script, Critique: lastCritique, Decision: lastDecision})
			return nil, fmt.Errorf("iteration %d: %w", iter, err)
		}
		r.log("iteration %d: critique done (score=%.2f pass=%v)", iter, critique.Score, critique.Pass)

		verdict, err := r.decide(ctx, script, critique)
		if err != nil {
			r.safeProgress(&Result{Brief: brief, Summary: summary, Iterations: iterations, Script: script, Critique: critique, Decision: lastDecision})
			return nil, fmt.Errorf("iteration %d: %w", iter, err)
		}

		// Hard length gate: a PASS verdict is not enough if the script is
		// under the minimum length — that is a deterministic FAIL regardless
		// of the decision path, and the deficit is fed back to the writer.
		if minWords > 0 {
			if words := script.TotalWords(); words < minWords {
				reason := fmt.Sprintf("script is %d words (< minimum %d)", words, minWords)
				verdict = &decision.Result{
					Pass:   false,
					Source: verdict.Source,
					Score:  verdict.Score,
					Reason: verdict.Reason + "; " + reason,
					Scores: verdict.Scores,
				}
				failure := fmt.Sprintf("SCRIPT TOO SHORT: %s. The script must be at least ~%d words (%d minutes at %d wpm). Expand every section with concrete detail — anecdotes, examples, technical specifics — do not write a shorter script.", reason, minWords, cfg.Pipeline.TargetMinutes, cfg.Pipeline.WordsPerMinute)
				issues = append([]string{failure}, critique.Issues...)
			}
		}

		it := Iteration{N: iter, Script: script, Critique: critique, Decision: verdict}
		iterations = append(iterations, it)
		lastScript, lastCritique, lastDecision = script, critique, verdict
		// Checkpoint after every iteration so a crash or error mid-loop leaves
		// behind up to this point.
		r.safeProgress(&Result{
			Script:     lastScript,
			Critique:   lastCritique,
			Decision:   lastDecision,
			Brief:      brief,
			Summary:    summary,
			Iterations: append([]Iteration(nil), iterations...),
		})

		if verdict.Pass {
			r.log("iteration %d: verdict = PASS", iter)
			return &Result{
				Script:     lastScript,
				Critique:   lastCritique,
				Decision:   lastDecision,
				Brief:      brief,
				Summary:    summary,
				Iterations: iterations,
			}, nil
		}
		if len(issues) == 0 {
			issues = critique.Issues
		}
		r.log("iteration %d: verdict = FAIL (threshold=%.2f) — issues: %v", iter, cfg.Pipeline.PassThreshold, issues)
	}

	r.log("no pass after %d iterations (cap reached)", cfg.Pipeline.MaxIterations)
	return &Result{
		Script:     lastScript,
		Critique:   lastCritique,
		Decision:   lastDecision,
		Brief:      brief,
		Summary:    summary,
		Iterations: iterations,
	}, nil
}

// minWordsFor resolves the minimum script word count for PASS. A value <= 0
// in config derives it from the target word budget; a negative value disables
// the gate entirely (returns 0).
func minWordsFor(cfg *config.Config) int {
	w := cfg.Pipeline.MinWords
	if w < 0 {
		return 0
	}
	if w == 0 {
		return cfg.WordBudget()
	}
	return w
}

// planChecker builds the plan-duplication checker: the systemone decision
// model when that path is configured, otherwise the critic LLM. It may
// return nil (check skipped) when neither is available.
func (r *Runner) planChecker() PlanChecker {
	if r.Decision != nil && r.Cfg.Critic.Decision == "systemone" {
		if model, ok := r.Decision.(interface {
			CheckPlan(ctx context.Context, in decision.PlanInput) (bool, error)
		}); ok {
			return &systemonePlanChecker{model: model}
		}
	}
	if r.Critic == nil {
		return nil
	}
	return &llmPlanChecker{llm: r.Critic, registry: r.Prompts}
}

// Summarize condenses the research brief for the writer.
func (r *Runner) Summarize(ctx context.Context, brief string) (string, error) {
	system, err := r.Prompts.Render(prompts.SummarizeSystem, map[string]any{
		"TargetMinutes": r.Cfg.Pipeline.TargetMinutes,
	})
	if err != nil {
		return "", err
	}
	user, err := r.Prompts.Render(prompts.SummarizeUser, map[string]any{"Brief": brief})
	if err != nil {
		return "", err
	}
	resp, err := r.Primary.Chat(ctx, []llm.Message{
		{Role: "system", Content: system},
		{Role: "user", Content: user},
	}, llm.ChatOptions{})
	if err != nil {
		return "", fmt.Errorf("summarize: %w", err)
	}
	return resp.Content, nil
}

// decide takes the verdict from the configured path.
func (r *Runner) decide(ctx context.Context, script *Script, critique *Critique) (*decision.Result, error) {
	if r.Decision == nil || r.Cfg.Critic.Decision == "llm" {
		return &decision.Result{
			Pass:   critique.Pass,
			Source: "llm",
			Score:  critique.Score,
			Reason: "score >= threshold and model verdict",
		}, nil
	}
	// systemone path
	in := decision.Input{
		Topic:           r.Research.Topic,
		ScriptSummary:   scriptSummary(script),
		CritiqueSummary: critiqueSummary(critique),
		WordCount:       script.TotalWords(),
		TargetMinutes:   r.Cfg.Pipeline.TargetMinutes,
	}
	res, err := r.Decision.Decide(ctx, in)
	if err != nil {
		return nil, fmt.Errorf("systemone decision: %w", err)
	}
	return res, nil
}

// scriptSummary renders a compact script summary for the decision model.
func scriptSummary(script *Script) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Title: %s\n", script.Title)
	fmt.Fprintf(&b, "Summary: %s\n", script.Summary)
	fmt.Fprintf(&b, "Target: ~%d words\n\n", script.TotalWords())
	for _, seg := range script.Segments {
		t := strings.TrimSpace(seg.Text)
		if len(t) > 1500 {
			t = t[:1500] + "…"
		}
		fmt.Fprintf(&b, "[%s] %s\n%s\n\n", seg.Kind, seg.Title, t)
	}
	return b.String()
}

// critiqueSummary renders the critique as plain text.
func critiqueSummary(critique *Critique) string {
	var b strings.Builder
	fmt.Fprintf(&b, "score=%.2f pass=%v\n", critique.Score, critique.Pass)
	fmt.Fprintf(&b, "topic_fit=%.2f accuracy=%.2f coverage=%.2f length=%.2f engagement=%.2f\n",
		critique.TopicFit, critique.Accuracy, critique.Coverage, critique.Length, critique.Engagement)
	if len(critique.Issues) > 0 {
		fmt.Fprintf(&b, "issues: %s\n", strings.Join(critique.Issues, "; "))
	}
	return b.String()
}
