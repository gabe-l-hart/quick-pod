// Package cli wires the pipeline together: config → documents → research →
// write → critique → decision → render → artifacts.
package cli

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/gabe-l-hart/podcasts/internal/artifacts"
	"github.com/gabe-l-hart/podcasts/internal/audio"
	"github.com/gabe-l-hart/podcasts/internal/config"
	"github.com/gabe-l-hart/podcasts/internal/decision"
	"github.com/gabe-l-hart/podcasts/internal/documents"
	"github.com/gabe-l-hart/podcasts/internal/episode"
	"github.com/gabe-l-hart/podcasts/internal/home"
	"github.com/gabe-l-hart/podcasts/internal/llm"
	"github.com/gabe-l-hart/podcasts/internal/mock"
	"github.com/gabe-l-hart/podcasts/internal/pipeline"
	"github.com/gabe-l-hart/podcasts/internal/prompts"
	"github.com/gabe-l-hart/podcasts/internal/research"
	"github.com/gabe-l-hart/podcasts/internal/search"
	"github.com/gabe-l-hart/podcasts/internal/tts"
)

// Options carries the CLI's flags.
type Options struct {
	ConfigPath  string
	Topic       string
	Docs        []string
	OutDir      string
	DryRun      bool
	Mock        bool
	ForceRender bool
	Force       bool   // --force: overwrite existing episode
	UpdatePhase string // --update <phase>: research | script | render
	Verbose     bool
	Version     bool
	Polish      bool // --polish: force enable final polish pass (overrides pipeline.polish.enabled)
	Stdout      io.Writer
	// DurationMinutes overrides pipeline.target_minutes for this run (per-job).
	// 0 means use the config default. Must be within [1, pipeline.max_target_minutes].
	DurationMinutes int
	// VoiceSamplePath is an optional override for tts.speaker_ref – a path to a short
	// reference clip (WAV/MP3, <=30s) used to clone one consistent voice. When set it
	// takes precedence over cfg.TTS.SpeakerRef. The file is copied into the episode
	// directory as voice-sample.wav for provenance.
	VoiceSamplePath string
	// VoiceSampleText is the transcript of VoiceSamplePath, passed as speaker_ref_text
	// for ICL mode (optional).
	VoiceSampleText string
}

// Run executes the full flow.
func Run(ctx context.Context, opts Options, stdout io.Writer) error {
	if opts.Version {
		fmt.Fprintln(stdout, "podcast dev (no version baked in)")
		return nil
	}
	if opts.Topic == "" {
		return fmt.Errorf("missing --topic (required)")
	}
	if err := episode.ValidateUpdatePhase(opts.UpdatePhase); err != nil {
		return err
	}
	if opts.Force && opts.UpdatePhase != "" {
		return fmt.Errorf("cannot use --force and --update together; choose one")
	}

	// ---- config ----
	cfg, err := loadConfig(opts)
	if err != nil {
		return err
	}
	return RunWithConfig(ctx, cfg, opts, stdout)
}

// RunWithConfig executes the full flow with an already-loaded config.
// It is the entry point used by the server when a per-request voice override
// is needed (the server builds a config copy with the uploaded voice sample
// and passes it here). The CLI's Run loads the config and then delegates here.
func RunWithConfig(ctx context.Context, cfg *config.Config, opts Options, stdout io.Writer) error {
	logf := func(format string, args ...any) { fmt.Fprintf(stdout, format+"\n", args...) }

	// Make a per-run copy so we don't mutate the caller's config (important when the server
	// reuses s.cfg across concurrent jobs).
	cfgCopy := *cfg
	cfg = &cfgCopy
	if opts.DurationMinutes != 0 {
		if err := cfg.ValidateDuration(opts.DurationMinutes); err != nil {
			return err
		}
		origTarget := cfg.Pipeline.TargetMinutes
		cfg.Pipeline.TargetMinutes = opts.DurationMinutes
		logf("duration: %d min (overridden from %d min default; %d wpm → ~%d words)", cfg.Pipeline.TargetMinutes, origTarget, cfg.Pipeline.WordsPerMinute, cfg.WordBudget())
	}
	if opts.Polish {
		cfg.Pipeline.Polish.Enabled = true
		if cfg.Pipeline.Polish.MinRatio == 0 {
			cfg.Pipeline.Polish.MinRatio = 0.95
		}
		logf("polish: enabled via --polish flag (min_ratio=%.2f)", cfg.Pipeline.Polish.MinRatio)
	}
	// Apply per-run voice override if provided (API upload or --voice flag).
	// This takes precedence over cfg.TTS.SpeakerRef from the config file.
	if opts.VoiceSamplePath != "" {
		if _, err := os.Stat(opts.VoiceSamplePath); err != nil {
			return fmt.Errorf("voice sample: %w", err)
		}
		cfg.TTS.SpeakerRef = opts.VoiceSamplePath
		cfg.TTS.SpeakerRefText = opts.VoiceSampleText
		logf("voice: using per-request sample %s (%s)", opts.VoiceSamplePath, formatBytes(fileSize(opts.VoiceSamplePath)))
		if opts.VoiceSampleText != "" {
			logf("voice: transcript %q", opts.VoiceSampleText)
		}
	}

	// Resolve output/episode identity early for conflict detection.
	outDir := opts.OutDir
	if outDir == "" {
		outDir = cfg.Paths.OutputDir
		if outDir == "" {
			outDir = home.OutputDir()
		}
	}
	outDir = home.ExpandPath(outDir)
	episodeID := episode.EpisodeID(opts.Topic)
	promptHash := episode.PromptHash(opts.Topic)
	slug := config.Slug(opts.Topic) // retained for meta.json backwards compat
	episodeDir := filepath.Join(outDir, episodeID)
	logf("home: %s", home.Dir())
	logf("output: %s", outDir)

	// ---- conflict detection ----
	existingDir, existingInfo, err := episode.FindExisting(outDir, opts.Topic)
	if err != nil {
		return fmt.Errorf("conflict check: %w", err)
	}
	if existingDir != "" {
		// There is an existing episode with matching hash.
		switch {
		case opts.Force:
			logf("conflict: episode with prompt hash %s already exists at %s — overwriting (--force)", promptHash, existingDir)
			// If existingDir is a legacy slug dir and our new episodeDir is different,
			// we should reuse existingDir for overwrite to avoid orphaning? But spec says
			// new storage is hash-based, so we should migrate. For --force we will
			// write to the new episodeDir and optionally remove legacy.
			// For now, keep episodeDir as hash-based; log the migration.
			if existingDir != episodeDir {
				logf("migrating episode storage from %s to %s", existingDir, episodeDir)
			}
		case opts.UpdatePhase != "":
			logf("updating phase %q of existing episode at %s (hash %s)", opts.UpdatePhase, existingDir, promptHash)
			// For update phases, we should operate on the existingDir if it differs
			// from the new episodeDir, to preserve continuity. However, to keep
			// storage consistent going forward, we will read from existingDir but
			// write to episodeDir (hash-based). If they are same, trivial.
			// For render/script updates that load prior artifacts, use existingDir.
			_ = existingInfo
		default:
			// No force/update: warn and error
			if existingInfo == nil {
				existingInfo = &episode.Info{Dir: existingDir, Topic: opts.Topic, PromptHash: promptHash, EpisodeID: episodeID}
			}
			return &episode.ConflictError{
				ExistingDir:  existingDir,
				ExistingInfo: existingInfo,
				PromptHash:   promptHash,
				EpisodeID:    episodeID,
			}
		}
	} else {
		// No existing episode: --update should error because there's nothing to update.
		if opts.UpdatePhase != "" {
			return fmt.Errorf("no existing episode for prompt hash %s at %s — cannot --update %q (no episode to update)", promptHash, episodeDir, opts.UpdatePhase)
		}
	}

	// ---- prompts ----
	promptsReg, err := prompts.New(cfg.Prompts.Overrides, cfg.Prompts.Files)
	if err != nil {
		return fmt.Errorf("prompts: %w", err)
	}

	// ---- clients ----
	var primary pipeline.LLM
	var critic pipeline.LLM
	var decisionModel decision.Model
	if opts.Mock {
		mockPrimary := mock.New(1)
		mockCritic := mock.New(1)
		primary, critic = mockPrimary, mockCritic
	} else {
		p, c, dm, err := clients(cfg, opts, promptsReg)
		if err != nil {
			return err
		}
		primary, critic, decisionModel = p, c, dm
	}

	// ---- documents ----
	var docs []documents.Document
	var docFailures []string
	for _, d := range opts.Docs {
		doc, err := documents.Convert(d, &http.Client{Timeout: 60 * time.Second})
		if err != nil {
			docFailures = append(docFailures, fmt.Sprintf("%s: %v", d, err))
			logf("docs: failed to convert %s: %v", d, err)
			continue
		}
		logf("docs: converted %s (%d chars, truncated=%v)", doc.Source, len(doc.Text), doc.Truncated)
		docs = append(docs, *doc)
	}
	if len(docFailures) > 0 {
		logf("docs: %d of %d inputs failed (continuing)", len(docFailures), len(opts.Docs))
	}

	logf("primary: %s (model %s)", shortURL(cfg.LLM.BaseURL), cfg.LLM.Model)
	logf("critic:  %s (model %s)", shortURL(cfg.Critic.LLM.BaseURL), cfg.Critic.LLM.Model)
	logf("decision: %s", decisionDesc(cfg, opts))
	logf("episode: %s (hash %s)", episodeID, promptHash[:12])

	// ---- research ----
	arxiv := search.NewArxiv(&http.Client{Timeout: 60 * time.Second})
	if !cfg.Sources.Arxiv || opts.Mock {
		arxiv = nil // mock / no arxiv: the agent registers no arxiv tool
	}
	generalProvider, err := search.NewProvider(cfg.Search.Provider, cfg.Search.APIKey, &http.Client{Timeout: 60 * time.Second})
	if err != nil {
		return fmt.Errorf("search: %w", err)
	}
	if opts.Mock {
		generalProvider = nil
	}
	agent := research.NewAgent(opts.Topic, docs, cfg.Sources.TrustedURLs, arxiv, generalProvider, promptsReg, cfg.Pipeline.MaxResearchSteps, &http.Client{Timeout: 60 * time.Second})

	// ---- runner ----
	timeBudget, err := cfg.TimeBudgetDur()
	if err != nil {
		return fmt.Errorf("pipeline.time_budget: %w", err)
	}
	// Ensure episode directory exists early so checkpoints can be written
	// even if the pipeline fails mid-way. This leaves a trail for
	// diagnosis instead of an empty out directory.
	if err := os.MkdirAll(episodeDir, 0o755); err != nil {
		return fmt.Errorf("create episode dir: %w", err)
	}

	// checkpoint helper: writes whatever progress is available to episodeDir.
	// It is safe to call concurrently with the pipeline loop (the loop is
	// sequential, but we guard with a mutex for future-proofing).
	var checkpointMu sync.Mutex
	var lastCheckpointResult *pipeline.Result
	checkpoint := func(res *pipeline.Result, status, errMsg string) {
		checkpointMu.Lock()
		defer checkpointMu.Unlock()
		if res != nil {
			lastCheckpointResult = res
		} else if lastCheckpointResult != nil {
			res = lastCheckpointResult
		}
		optsCP := artifacts.Options{
			Topic:      opts.Topic,
			Slug:       slug,
			EpisodeID:  episodeID,
			PromptHash: promptHash,
			Result:     res,
			Config:     cfg,
			DocsCount:  len(docs),
			Status:     status,
			Error:      errMsg,
		}
		if _, cpErr := artifacts.Checkpoint(episodeDir, optsCP); cpErr != nil {
			logf("checkpoint: failed to save %s progress: %v", status, cpErr)
		} else if status != "" {
			logf("checkpoint: saved %s progress to %s", status, episodeDir)
		}
	}

	runner := &pipeline.Runner{
		Cfg:        cfg,
		Prompts:    promptsReg,
		Docs:       docs,
		Primary:    primary,
		Critic:     critic,
		Decision:   decisionModel,
		Research:   agent,
		TimeBudget: timeBudget,
		Logf:       func(format string, args ...any) { logf(format, args...) },
		OnProgress: func(res *pipeline.Result) {
			checkpoint(res, "in_progress", "")
		},
	}

	var result *pipeline.Result

	// Handle --update phases
	switch opts.UpdatePhase {
	case "":
		// Normal full run
		result, err = runner.Run(ctx)
		if err != nil {
			// Save failed checkpoint so the error leaves a trail.
			checkpoint(result, "failed", err.Error())
			return err
		}
	case "research":
		logf("phase update: re-running research, script and render (from scratch)")
		result, err = runner.Run(ctx)
		if err != nil {
			checkpoint(result, "failed", err.Error())
			return err
		}
	case "script":
		// Reuse prior research; re-run script loop.
		// Load from existing episode (could be legacy dir)
		loadDir := existingDir
		if loadDir == "" {
			loadDir = episodeDir
		}
		prevBrief, loadErr := episode.LoadBrief(loadDir)
		if loadErr != nil {
			return fmt.Errorf("update script: %w (hint: run without --update or with --update research to rebuild research first)", loadErr)
		}
		logf("loaded prior research from %s (%d chars, %d sources)", loadDir, len(prevBrief.Text), len(prevBrief.Sources))
		// Need summary for writer. Use stored text.
		summary, sumErr := runner.Summarize(ctx, prevBrief.Text)
		if sumErr != nil {
			checkpoint(&pipeline.Result{Brief: prevBrief}, "failed", fmt.Sprintf("update script summarize: %v", sumErr))
			return fmt.Errorf("update script: summarize: %w", sumErr)
		}
		// Update runner's research topic to match loaded brief's topic if needed
		result, err = runner.DoScriptLoop(ctx, prevBrief, summary)
		if err != nil {
			checkpoint(result, "failed", err.Error())
			// Also checkpoint the attempted state if result is nil but we have prior research
			if result == nil {
				checkpoint(&pipeline.Result{Brief: prevBrief, Summary: summary}, "failed", err.Error())
			}
			return err
		}
	case "render":
		// Re-render audio only; reuse prior script and preserve history.
		loadDir := existingDir
		if loadDir == "" {
			loadDir = episodeDir
		}
		prevResult, loadErr := episode.LoadResult(loadDir)
		if loadErr != nil {
			return fmt.Errorf("update render: %w (hint: ensure episode has a script.json; try --update script first)", loadErr)
		}
		if prevResult.Script == nil {
			return fmt.Errorf("update render: no script in %s", loadDir)
		}
		logf("loaded prior script from %s (%d words, %d prior iterations)", loadDir, prevResult.Script.TotalWords(), len(prevResult.Iterations))
		result = prevResult
		// For render-only we still need to go through artifact writing + render
		// We'll skip pipeline and proceed to render with result.Script
		// Ensure verdict handling knows we have a script
		// We will handle verdict as PASS for render-only if script exists
		// But we should preserve previous decision if possible
		// Attempt to load critique/decision from prior meta.json iterations?
	default:
		return fmt.Errorf("unknown update phase %q", opts.UpdatePhase)
	}

	// ---- render audio ----
	// For normal and research/script updates, do full render logic.
	// For render-only update, we must render even if verdict unknown.
	verdict := result.Decision != nil && result.Decision.Pass
	// For script-update, verdict comes from new loop; for render-only, treat as true
	// to allow rendering (user explicitly asked to render)
	isRenderOnly := opts.UpdatePhase == "render"
	if isRenderOnly && result.Script != nil {
		verdict = true
	}

	rendered := false
	var audioPath, audioFormat string
	var audioChunks int
	var audioSeconds float64
	var audioErr error

	shouldRender := false
	switch {
	case opts.DryRun:
		logf("dry-run: skipping audio render")
	case opts.Mock:
		logf("mock mode: skipping audio render")
	case isRenderOnly:
		shouldRender = true
		logf("render-only update: rendering audio...")
	case verdict || opts.ForceRender:
		shouldRender = true
		logf("rendering audio...")
	default:
		if result.Decision != nil {
			logf("verdict is FAIL after %d iterations — not rendering audio (use --force-render to override)", len(result.Iterations))
		}
	}

	if shouldRender && !opts.Mock && !opts.DryRun {
		audioPath, audioFormat, audioChunks, audioSeconds, audioErr = renderAudio(ctx, cfg, result.Script, episodeDir, logf, opts.Verbose)
		if audioErr != nil {
			logf("audio: FAILED: %v", audioErr)
		} else {
			rendered = true
			logf("audio: wrote %s (%s)", audioPath, audioFormat)
		}
	}

	// Persist voice sample for provenance when an override was used (even for dry-run/mock, so the
	// episode dir records which voice was requested). We copy the temp upload into the episode
	// dir as voice-sample.wav and use that path for meta.json; the temp file is cleaned up by the
	// server after this run returns.
	voiceRefForMeta := cfg.TTS.SpeakerRef
	if opts.VoiceSamplePath != "" && fileExists(opts.VoiceSamplePath) {
		if persisted, err := copyVoiceSampleToEpisode(episodeDir, opts.VoiceSamplePath, logf); err != nil {
			logf("voice: failed to persist sample: %v", err)
		} else {
			voiceRefForMeta = persisted
		}
	}

	// ---- artifacts ----
	finalStatus := "completed"
	finalError := ""
	if audioErr != nil {
		finalStatus = "failed"
		finalError = audioErr.Error()
	}
	written, err := artifacts.Write(episodeDir, artifacts.Options{
		Topic:           opts.Topic,
		Slug:            slug,
		EpisodeID:       episodeID,
		PromptHash:      promptHash,
		Result:          result,
		Config:          cfg,
		DocsCount:       len(docs),
		AudioPath:       audioPath,
		AudioFormat:     audioFormat,
		AudioChunks:     audioChunks,
		AudioSeconds:    audioSeconds,
		AudioSpeakerRef: voiceRefForMeta,
		RenderedAudio:   rendered,
		Status:          finalStatus,
		Error:           finalError,
	})
	if err != nil {
		return fmt.Errorf("artifacts: %w", err)
	}
	logf("artifacts: wrote %d files to %s", len(written), episodeDir)

	// ---- summary ----
	logf("")
	logf("Episode: %s", episodeID)
	logf("  prompt hash: %s", promptHash[:12])
	logf("  verdict:   %s", verdictString(result))
	logf("  iterations: %d", len(result.Iterations))
	if result.Script != nil {
		logf("  duration:   ~%.1f min (%d words)", result.Script.DurationSec(cfg.Pipeline.WordsPerMinute)/60, result.Script.TotalWords())
	}
	logf("  output:     %s", episodeDir)
	if rendered {
		logf("  audio:      %s", audioPath)
	}
	if opts.Verbose && len(result.Iterations) > 0 {
		for _, it := range result.Iterations {
			if it.Critique != nil {
				logf("  iter %d: score=%.2f pass=%v", it.N, it.Critique.Score, it.Critique.Pass)
			}
		}
	}

	if audioErr != nil {
		return fmt.Errorf("audio render failed: %w", audioErr)
	}
	// For render-only updates, don't enforce PASS
	if !isRenderOnly && !verdict && !opts.ForceRender {
		return fmt.Errorf("episode did not reach PASS after %d iterations (see %s)", len(result.Iterations), episodeDir)
	}
	return nil
}

func fileSize(path string) int64 {
	st, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return st.Size()
}

func formatBytes(n int64) string {
	if n < 1024 {
		return fmt.Sprintf("%d B", n)
	}
	if n < 1024*1024 {
		return fmt.Sprintf("%.1f KB", float64(n)/1024)
	}
	return fmt.Sprintf("%.1f MB", float64(n)/(1024*1024))
}

func copyVoiceSampleToEpisode(episodeDir, srcPath string, logf func(string, ...any)) (string, error) {
	if err := os.MkdirAll(episodeDir, 0o755); err != nil {
		return "", err
	}
	ext := filepath.Ext(srcPath)
	if ext == "" {
		ext = ".wav"
	}
	dst := filepath.Join(episodeDir, "voice-sample"+ext)
	// Also keep a .wav alias for backwards compat if original was not wav
	srcData, err := os.ReadFile(srcPath)
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(dst, srcData, 0o644); err != nil {
		return "", err
	}
	logf("voice: persisted sample to %s", dst)
	return dst, nil
}

func loadConfig(opts Options) (*config.Config, error) {
	if opts.Mock {
		cfg := config.Default()
		cfg.LLM.BaseURL = "http://mock.local/v1"
		cfg.LLM.Model = "mock-model"
		cfg.LLM.APIKey = ""
		cfg.Critic.LLM.BaseURL = "http://mock.local/v1"
		cfg.Critic.LLM.Model = "mock-model"
		cfg.Critic.LLM.APIKey = ""
		cfg.TTS.BaseURL = "http://mock.local/v1"
		cfg.TTS.Model = "mock-tts"
		cfg.TTS.APIKey = ""
		cfg.Sources.Arxiv = false
		cfg.Search.Provider = "none"
		cfg.Pipeline.MaxIterations = 3
		cfg.Pipeline.MinWords = -1 // mock scripts are ~55 words; length gate is meaningless here
		// Ensure mock still respects home for output defaults if needed
		if cfg.Paths.OutputDir == "" {
			cfg.Paths.OutputDir = home.OutputDir()
		}
		return cfg, nil
	}
	path := opts.ConfigPath
	if path == "" {
		path = defaultConfigPath()
	}
	if path != "" {
		path = home.ExpandPath(path)
	}
	if !fileExists(path) {
		return nil, fmt.Errorf("config file not found: %s (pass --config, or create one — see examples/podcasts.yaml; default home is %s)", path, home.Dir())
	}
	cfg, err := config.Load(path)
	if err != nil {
		return nil, err
	}
	return cfg, nil
}

func defaultConfigPath() string {
	for _, p := range home.ConfigSearchPaths() {
		if p != "" && fileExists(p) {
			return p
		}
	}
	// No existing config found; return the preferred home location
	// so the error message points users to the right place.
	return home.ConfigPath()
}

func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

// clients builds the primary/critic LLM clients and the decision model.
func clients(cfg *config.Config, opts Options, promptsReg *prompts.Registry) (*llm.Client, *llm.Client, decision.Model, error) {
	primary := llm.New(cfg.LLM.BaseURL, cfg.LLM.APIKey, cfg.LLM.Model, cfg.LLM.Temperature, cfg.LLM.MaxTokens, cfg.Critic.SchemaStyle, opts.Verbose)
	critic := llm.New(cfg.Critic.LLM.BaseURL, cfg.Critic.LLM.APIKey, cfg.Critic.LLM.Model, cfg.Critic.LLM.Temperature, cfg.Critic.LLM.MaxTokens, cfg.Critic.SchemaStyle, opts.Verbose)

	// optional strict GBNF for the critic (llama.cpp only)
	if cfg.Critic.Grammar != "" {
		grammarBytes, err := os.ReadFile(cfg.Critic.Grammar)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("read critic grammar: %w", err)
		}
		critic.DefaultGrammar = string(grammarBytes)
	}

	var decisionModel decision.Model
	if cfg.Critic.Decision == "systemone" {
		decisionModel = decision.NewSystemone(cfg.Critic.Systemone.BaseURL, cfg.Critic.Systemone.Model, cfg.Critic.Systemone.Path, cfg.Critic.Systemone.APIKey, cfg.Critic.Systemone.Threshold, promptsReg, nil, opts.Verbose)
	}
	return primary, critic, decisionModel, nil
}

// ---- rendering ----

func renderAudio(ctx context.Context, cfg *config.Config, script *pipeline.Script, episodeDir string, logf func(string, ...any), verbose bool) (string, string, int, float64, error) {
	if script == nil {
		return "", "", 0, 0, fmt.Errorf("no script")
	}
	if len(script.Segments) == 0 {
		return "", "", 0, 0, fmt.Errorf("script has no segments")
	}

	// Honor per-request TTS timeout from config (default 10m). This is the
	// HTTP client timeout for each chunk; it is distinct from the overall job
	// context deadline. A generous default avoids spurious failures on slow
	// local hardware or long episodes.
	ttsTimeout := cfg.TTS.Timeout
	if ttsTimeout == "" {
		ttsTimeout = "10m"
	}
	client := tts.NewWithTimeout(cfg.TTS.BaseURL, cfg.TTS.APIKey, cfg.TTS.Model, cfg.TTS.Voice, cfg.TTS.Format, cfg.TTS.Speed, ttsTimeout, verbose)

	if cfg.TTS.SpeakerRef != "" {
		refBytes, err := os.ReadFile(cfg.TTS.SpeakerRef)
		if err != nil {
			return "", "", 0, 0, fmt.Errorf("speaker reference: %w", err)
		}
		client.SpeakerRef = refBytes
		client.SpeakerRefText = cfg.TTS.SpeakerRefText
		logf("tts: using speaker reference %s (%d bytes)", cfg.TTS.SpeakerRef, len(refBytes))
	} else {
		logf("tts: no speaker reference configured (tts.speaker_ref) — will clone voice from first chunk for subsequent chunks")
	}

	if err := os.MkdirAll(episodeDir, 0o755); err != nil {
		return "", "", 0, 0, err
	}

	format := cfg.TTS.Format
	if format == "" {
		format = "wav"
	}
	wpm := cfg.Pipeline.WordsPerMinute
	if wpm <= 0 {
		wpm = 150
	}
	maxChars := cfg.TTS.MaxChars
	if maxChars <= 0 {
		maxChars = tts.DefaultMaxChars
	}
	batchSize := cfg.TTS.BatchSize
	if batchSize <= 0 {
		batchSize = tts.DefaultBatchSize
	}

	var queue []string
	for _, seg := range script.Segments {
		queue = append(queue, tts.Chunks(seg.Text, maxChars)...)
	}

	if len(queue) == 0 {
		return "", "", 0, 0, fmt.Errorf("no TTS chunks")
	}

	// Self-clone handling (a): when no speaker_ref is configured the first
	// chunk is rendered without a reference and its audio is used as the
	// reference for all subsequent chunks. That first request must happen in
	// isolation — it cannot be batched with others, otherwise the batched
	// requests would race to set or miss the reference voice, producing a
	// voice swap. We render it synchronously, capture its audio, then batch
	// the remainder with a fixed concurrency limit (b) given by batchSize.
	useSelfClone := cfg.TTS.SpeakerRef == ""
	var parts [][]byte

	if useSelfClone {
		// Isolated first chunk.
		first := queue[0]
		if ctx.Err() != nil {
			return "", "", 0, 0, ctx.Err()
		}
		logf("tts: chunk 1/%d (%d chars) [isolated for self-clone]", len(queue), len(first))
		// Ensure no stale reference is sent for the seed render.
		client.SpeakerRef = nil
		client.SpeakerRefText = ""
		audioBytes, err := synthVerified(ctx, client, first, wpm, format, 0, logf)
		if err != nil {
			return "", "", 0, 0, fmt.Errorf("chunk 1: %w", err)
		}
		parts = append(parts, audioBytes)
		selfCloneRef := make([]byte, len(audioBytes))
		copy(selfCloneRef, audioBytes)
		selfCloneText := first
		if len(queue) > 1 {
			logf("tts: captured first chunk as speaker reference (%d bytes) for self-cloning", len(selfCloneRef))
		}
		if len(queue) == 1 {
			// Single chunk — nothing to batch.
			goto merge
		}
		// Seed the clone for all parallel workers. We set it on the base
		// client and each worker will Clone() it, so no concurrent mutation
		// occurs after this point (hadRef == true for all remaining calls).
		client.SpeakerRef = selfCloneRef
		client.SpeakerRefText = selfCloneText
		// Parallelize the remaining chunks.
		remaining := queue[1:]
		remParts, err := synthesizeParallel(ctx, client, remaining, wpm, format, batchSize, len(queue), 1, logf)
		if err != nil {
			return "", "", 0, 0, err
		}
		parts = append(parts, remParts...)
	} else {
		// No self-clone needed — all chunks can be batched from the start.
		if len(queue) == 1 {
			// Single chunk still benefits from the unified path but we can
			// avoid parallel overhead.
			if ctx.Err() != nil {
				return "", "", 0, 0, ctx.Err()
			}
			logf("tts: chunk 1/1 (%d chars)", len(queue[0]))
			audioBytes, err := synthVerified(ctx, client, queue[0], wpm, format, 0, logf)
			if err != nil {
				return "", "", 0, 0, fmt.Errorf("chunk 1: %w", err)
			}
			parts = append(parts, audioBytes)
		} else {
			var err error
			parts, err = synthesizeParallel(ctx, client, queue, wpm, format, batchSize, len(queue), 0, logf)
			if err != nil {
				return "", "", 0, 0, err
			}
		}
	}

merge:
	outPath := filepath.Join(episodeDir, "audio."+format)
	if format != "wav" {
		return "", "", 0, 0, fmt.Errorf("format %q requires ffmpeg-based assembly (not yet implemented; use wav)", format)
	}
	merged, err := audio.Concatenate(parts)
	if err != nil {
		return "", "", 0, 0, fmt.Errorf("merge wav: %w", err)
	}
	if err := os.WriteFile(outPath, merged, 0o644); err != nil {
		return "", "", 0, 0, err
	}
	seconds, err := audio.Duration(merged)
	if err != nil {
		return "", "", 0, 0, fmt.Errorf("read merged audio: %w", err)
	}
	logf("tts: rendered %.1f seconds of audio (%d parts)", seconds, len(parts))
	return outPath, format, len(parts), seconds, nil
}

// synthesizeParallel renders chunks with bounded concurrency (batchSize).
// It preserves order: results[i] corresponds to chunks[i]. Each worker
// clones the base client so that SpeakerRef reads are not racy — the base
// client's SpeakerRef is immutable after the self-clone isolation phase.
// logf is called under a mutex so concurrent workers do not interleave log
// lines. Cancellation via ctx (or first error) stops remaining workers.
func synthesizeParallel(ctx context.Context, baseClient *tts.Client, chunks []string, wpm int, format string, batchSize int, total int, offset int, logf func(string, ...any)) ([][]byte, error) {
	if len(chunks) == 0 {
		return nil, nil
	}
	if batchSize <= 0 {
		batchSize = tts.DefaultBatchSize
	}
	if batchSize > len(chunks) {
		batchSize = len(chunks)
	}

	results := make([][]byte, len(chunks))

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	sem := make(chan struct{}, batchSize)
	var wg sync.WaitGroup
	var mu sync.Mutex
	var firstErr error
	var logMu sync.Mutex

	safeLogf := func(f string, a ...any) {
		if logf == nil {
			return
		}
		logMu.Lock()
		logf(f, a...)
		logMu.Unlock()
	}
	// Inner log for synthVerified truncation messages — also synchronized.
	safeInnerLogf := func(f string, a ...any) {
		safeLogf(f, a...)
	}

	for i, chunk := range chunks {
		if ctx.Err() != nil {
			break
		}
		wg.Add(1)
		sem <- struct{}{}
		go func(idx int, text string) {
			defer wg.Done()
			defer func() { <-sem }()

			if ctx.Err() != nil {
				return
			}
			globalIdx := offset + idx + 1
			safeLogf("tts: chunk %d/%d (%d chars)", globalIdx, total, len(text))

			// Clone the client per goroutine to avoid concurrent map/slice header
			// races on SpeakerRef. The clone's SpeakerRef is a copy of the
			// already-set reference (or nil), and hadRef will be true for all
			// parallel calls so no mutation occurs.
			client := baseClient.Clone()
			data, err := synthVerified(ctx, client, text, wpm, format, 0, safeInnerLogf)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				if firstErr == nil {
					firstErr = fmt.Errorf("chunk %d: %w", globalIdx, err)
					cancel()
				}
				return
			}
			if firstErr == nil {
				results[idx] = data
			}
		}(i, chunk)
	}
	wg.Wait()

	if firstErr != nil {
		return nil, firstErr
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return results, nil
}

// synthVerified renders text via the TTS endpoint and checks that the returned
// audio spans the expected speech duration. Some providers (notably the local
// Qwen3-TTS model served by llama.cpp) silently cap the rendered audio at
// ~40 seconds regardless of input size, so a long chunk comes back with most
// of the speech silently missing. When the rendered duration is clearly below
// what the text should produce, the chunk is split and re-rendered at half
// size, recursively.
func synthVerified(ctx context.Context, client *tts.Client, text string, wpm int, format string, depth int, logf func(string, ...any)) ([]byte, error) {
	audioBytes, err := synthWithRetry(ctx, client, text, logf)
	if err != nil {
		return nil, err
	}
	if format != "wav" {
		return audioBytes, nil // can't parse duration of non-wav audio; return as-is
	}
	dur, err := audio.Duration(audioBytes)
	if err != nil {
		return nil, fmt.Errorf("decode audio: %w", err)
	}
	expected := expectedSeconds(text, wpm)
	if expected < 3.0 || dur >= expected*0.6 {
		return audioBytes, nil
	}
	if depth >= 6 {
		return nil, fmt.Errorf("audio truncated even after %d splits (%.1fs rendered for ~%.1fs expected) — lower tts.max_chars", depth, dur, expected)
	}
	pieces := tts.Chunks(text, maxInt(len(text)/2, 100))
	if len(pieces) <= 1 {
		return nil, fmt.Errorf("audio truncated: %.1fs rendered for ~%.1fs expected (consider lowering tts.max_chars)", dur, expected)
	}
	logf("tts: chunk truncated (%.1fs vs ~%.1fs expected) — splitting and re-rendering", dur, expected)
	sub := make([][]byte, 0, len(pieces))
	for _, piece := range pieces {
		part, err := synthVerified(ctx, client, piece, wpm, format, depth+1, logf)
		if err != nil {
			return nil, err
		}
		sub = append(sub, part)
	}
	return audio.Concatenate(sub)
}

// expectedSeconds estimates the spoken duration of a chunk of text at wpm.
func expectedSeconds(text string, wpm int) float64 {
	if wpm <= 0 {
		wpm = 150
	}
	return float64(len(strings.Fields(text))) / float64(wpm) * 60
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func synthWithRetry(ctx context.Context, client *tts.Client, text string, logf func(string, ...any)) ([]byte, error) {
	// Retry semantics are critical for long episodes (70+ chunks). A single
	// transient timeout or 500 from the TTS server must not fail the entire
	// 30-minute job. We retry up to synthMaxAttempts with exponential
	// backoff, but abort immediately for non-retriable client errors (400,
	// empty text) and when the parent context is already done.
	const synthMaxAttempts = 5
	var lastErr error
	for attempt := 0; attempt < synthMaxAttempts; attempt++ {
		if attempt > 0 {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
				backoff := 250 * time.Millisecond * time.Duration(1<<uint(attempt-1))
			if backoff > 8*time.Second {
				backoff = 8 * time.Second
			}
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(backoff):
			}
		}
		// Per-attempt deadline: cap each synthesize at 3 minutes if the parent
		// has no deadline or a very distant one, so a stuck request does not
		// permanently block the parallel pool. If the parent deadline is sooner,
		// we honour it.
		attemptCtx := ctx
		var attemptCancel context.CancelFunc
		if deadline, ok := ctx.Deadline(); ok {
			remaining := time.Until(deadline)
			if remaining > 3*time.Minute {
				attemptCtx, attemptCancel = context.WithTimeout(ctx, 3*time.Minute)
			}
		} else {
			attemptCtx, attemptCancel = context.WithTimeout(ctx, 5*time.Minute)
		}
		audioBytes, err := client.Synthesize(attemptCtx, text)
		if attemptCancel != nil {
			attemptCancel()
		}
		if err == nil {
			return audioBytes, nil
		}
		lastErr = err
		if !isRetriableTTSError(err) {
			return nil, err
		}
		if logf != nil && attempt+1 < synthMaxAttempts {
			backoff := 250 * time.Millisecond * time.Duration(1<<uint(attempt))
			if backoff > 8*time.Second {
				backoff = 8 * time.Second
			}
			logf("tts: retry %d/%d for chunk (%d chars) after error: %v (backoff %v)", attempt+1, synthMaxAttempts-1, len(text), err, backoff)
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
	}
	return nil, lastErr
}

// isRetriableTTSError returns true for transient TTS failures that are worth
// retrying. We retry context deadline exceeded (server overload), network
// errors, and 5xx/429. We do not retry 400-level client errors or empty text.
func isRetriableTTSError(err error) bool {
	if err == nil {
		return false
	}
	s := err.Error()
	// Non-retriable: bad request, empty inputs.
	if strings.Contains(s, "HTTP 400") || strings.Contains(s, "HTTP 401") || strings.Contains(s, "HTTP 403") || strings.Contains(s, "HTTP 404") {
		return false
	}
	if strings.Contains(s, "empty text") || strings.Contains(s, "base_url is empty") {
		return false
	}
	// Retriable: deadline, timeout, 5xx, 429, network failures, context.
	if strings.Contains(s, "context deadline exceeded") || strings.Contains(s, "context canceled") {
		return true
	}
	if strings.Contains(s, "HTTP 429") || strings.Contains(s, "HTTP 5") {
		return true
	}
	// Default to retriable for timeouts and unknown transient errors.
	if strings.Contains(s, "timeout") || strings.Contains(s, "connection") || strings.Contains(s, " EOF") {
		return true
	}
	// For safety, retry anything that looks like a server error.
	return true
}

func shortURL(u string) string {
	if u == "" {
		return "(empty)"
	}
	if len(u) > 60 {
		return u[:60] + "…"
	}
	return u
}

func decisionDesc(cfg *config.Config, opts Options) string {
	if opts.Mock {
		return "mock (llm decision)"
	}
	if cfg.Critic.Decision == "systemone" {
		return "systemone (" + cfg.Critic.Systemone.Path + ")"
	}
	return "llm (constrained decoding)"
}

func verdictString(result *pipeline.Result) string {
	if result == nil || result.Decision == nil {
		return "UNKNOWN"
	}
	pass := "FAIL"
	if result.Decision.Pass {
		pass = "PASS"
	}
	return fmt.Sprintf("%s (%s, %s)", pass, result.Decision.Source, result.Decision.Reason)
}
