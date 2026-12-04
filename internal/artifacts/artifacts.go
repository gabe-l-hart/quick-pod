package artifacts

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/gabe-l-hart/podcasts/internal/config"
	"github.com/gabe-l-hart/podcasts/internal/pipeline"
	"github.com/gabe-l-hart/podcasts/internal/research"
)

// Options carries everything Write needs.
type Options struct {
	Topic           string
	Slug            string
	EpisodeID       string
	PromptHash      string
	Result          *pipeline.Result
	Config          *config.Config
	DocsCount       int
	AudioPath       string
	AudioFormat     string
	AudioChunks     int
	AudioSeconds    float64
	AudioSpeakerRef string
	RenderedAudio   bool
	GeneratedAt     time.Time
	// Status and Error are optional checkpoint fields.
	// Status is "in_progress", "completed", or "failed". If empty, Write defaults to "completed"
	// when there is a passing verdict and "failed" otherwise; Checkpoint defaults to "in_progress".
	Status string
	Error  string
}

// Write writes the episode artifacts into dir and returns the paths written.
// It is careful to never delete or truncate files outside dir, and to use
// atomic renames for meta.json so a crash or concurrent failure does not
// leave the library in a corrupted state that would appear as "cleared".
func Write(dir string, opts Options) ([]string, error) {
	return writeInternal(dir, opts, true)
}

// Checkpoint writes whatever progress is available in opts.Result to dir.
// Unlike Write, it tolerates nil or partial Results and always writes a
// meta.json with the current status/error. It is idempotent and safe to call
// after each pipeline phase so that a failed run leaves a trail.
func Checkpoint(dir string, opts Options) ([]string, error) {
	return writeInternal(dir, opts, false)
}

func writeInternal(dir string, opts Options, isFinal bool) ([]string, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	var written []string

	result := opts.Result

	// script.md + script.json — only if we have a script
	if result != nil && result.Script != nil {
		scriptPath := filepath.Join(dir, "script.md")
		if err := os.WriteFile(scriptPath, []byte(result.Script.RenderMarkdown()), 0o644); err != nil {
			return nil, err
		}
		written = append(written, scriptPath)

		path := filepath.Join(dir, "script.json")
		if err := writeJSON(path, result.Script); err != nil {
			return nil, err
		}
		written = append(written, path)
	}

	// research.md + research.json
	if result != nil && result.Brief != nil {
		path := filepath.Join(dir, "research.md")
		var b strings.Builder
		fmt.Fprintf(&b, "# Research brief: %s\n\n", opts.Topic)
		b.WriteString(result.Brief.Text)
		if len(result.Brief.Sources) > 0 {
			b.WriteString("\n\n---\n\n## Sources\n")
			for _, s := range result.Brief.Sources {
				fmt.Fprintf(&b, "- [%d] %s — %s\n", s.Index, s.Title, s.URL)
			}
		}
		if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
			return nil, err
		}
		written = append(written, path)
		rPath := filepath.Join(dir, "research.json")
		if err := writeJSON(rPath, result.Brief); err != nil {
			return nil, err
		}
		written = append(written, rPath)
	}

	// critique.json — latest critique if available
	if result != nil && result.Critique != nil {
		path := filepath.Join(dir, "critique.json")
		if err := writeJSON(path, result.Critique); err != nil {
			return nil, err
		}
		written = append(written, path)
	}

	// iterations — write whatever iterations we have so far
	if result != nil && len(result.Iterations) > 0 {
		iterDir := filepath.Join(dir, "iterations")
		if err := os.MkdirAll(iterDir, 0o755); err != nil {
			return nil, err
		}
		keep := map[string]bool{}
		for _, it := range result.Iterations {
			keep[fmt.Sprintf("iteration-%d.md", it.N)] = true
			keep[fmt.Sprintf("iteration-%d.json", it.N)] = true
		}
		// remove stale iteration files from earlier failed/partial runs
		// For checkpoint we keep the same behavior: only delete files not in keep.
		entries, _ := os.ReadDir(iterDir)
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), "iteration-") && !keep[e.Name()] {
				_ = os.Remove(filepath.Join(iterDir, e.Name()))
			}
		}
		for _, it := range result.Iterations {
			if it.Script == nil {
				continue
			}
			path := filepath.Join(iterDir, fmt.Sprintf("iteration-%d.md", it.N))
			var b strings.Builder
			fmt.Fprintf(&b, "# Iteration %d\n\n## Script\n\n%s\n\n## Critique\n\n", it.N, it.Script.RenderMarkdown())
			if it.Critique != nil {
				fmt.Fprintf(&b, "- score: %.2f (pass=%v)\n", it.Critique.Score, it.Critique.Pass)
				if len(it.Critique.Issues) > 0 {
					fmt.Fprintf(&b, "- issues: %s\n", strings.Join(it.Critique.Issues, "; "))
				}
			}
			if it.Decision != nil {
				fmt.Fprintf(&b, "- decision: %s pass=%v (%s)\n", it.Decision.Source, it.Decision.Pass, it.Decision.Reason)
			}
			if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
				return nil, err
			}
			written = append(written, path)
			jsonPath := filepath.Join(iterDir, fmt.Sprintf("iteration-%d.json", it.N))
			if err := writeJSON(jsonPath, map[string]any{
				"iteration": it.N,
				"script":    it.Script,
				"critique":  it.Critique,
				"decision":  it.Decision,
			}); err != nil {
				return nil, err
			}
			written = append(written, jsonPath)
		}
	}

	// meta.json — always write, even for partial results
	metaWritten, err := writeMeta(dir, opts, isFinal)
	if err != nil {
		return nil, err
	}
	written = append(written, metaWritten)

	return written, nil
}

func writeMeta(dir string, opts Options, isFinal bool) (string, error) {
	var snap map[string]any
	if opts.Config != nil {
		var err error
		snap, err = opts.Config.Snapshot()
		if err != nil {
			return "", err
		}
	}

	var sources []research.Source
	var failures []string
	if opts.Result != nil && opts.Result.Brief != nil {
		sources = append([]research.Source{}, opts.Result.Brief.Sources...)
		sort.Slice(sources, func(i, j int) bool { return sources[i].Index < sources[j].Index })
		failures = opts.Result.Brief.Failures
	}

	genAt := opts.GeneratedAt
	if genAt.IsZero() {
		genAt = time.Now()
	}

	// Determine script-derived fields safely
	scriptWords := 0
	durationSec := 0.0
	iterations := 0
	var finalVerdict any
	if opts.Result != nil {
		iterations = len(opts.Result.Iterations)
		finalVerdict = opts.Result.Decision
		// Prefer Decision from iterations last if top-level nil
		if finalVerdict == nil && len(opts.Result.Iterations) > 0 {
			finalVerdict = opts.Result.Iterations[len(opts.Result.Iterations)-1].Decision
		}
		if opts.Result.Script != nil && opts.Config != nil {
			scriptWords = opts.Result.Script.TotalWords()
			durationSec = opts.Result.Script.DurationSec(opts.Config.Pipeline.WordsPerMinute)
		} else if opts.Result.Script != nil {
			scriptWords = opts.Result.Script.TotalWords()
			durationSec = opts.Result.Script.DurationSec(150)
		} else if len(opts.Result.Iterations) > 0 {
			// Use last iteration's script if top-level script nil (partial loop)
			last := opts.Result.Iterations[len(opts.Result.Iterations)-1]
			if last.Script != nil {
				scriptWords = last.Script.TotalWords()
				if opts.Config != nil {
					durationSec = last.Script.DurationSec(opts.Config.Pipeline.WordsPerMinute)
				} else {
					durationSec = last.Script.DurationSec(150)
				}
			}
		}
		// Also handle case where Result is empty but we have no script
	}

	targetMinutes := 0
	wpm := 0
	if opts.Config != nil {
		targetMinutes = opts.Config.Pipeline.TargetMinutes
		wpm = opts.Config.Pipeline.WordsPerMinute
	}

	status := opts.Status
	if status == "" {
		if isFinal {
			// Default final status based on verdict
			if finalVerdict != nil {
				// Try to inspect Pass field
				if v, ok := finalVerdict.(interface{ GetPass() bool }); ok {
					_ = v
				}
				// Use type assertion for *decision.Result if available
				// We avoid importing decision to avoid cycle; just check via reflection
				// Simplest: if we have a decision, consider its pass via JSON marshaling
				raw, _ := json.Marshal(finalVerdict)
				var m map[string]any
				_ = json.Unmarshal(raw, &m)
				if pass, ok := m["pass"].(bool); ok && pass {
					status = "completed"
				} else {
					status = "completed"
					// Even failed verdict is still a completed run (iterations exhausted)
					// The error status is for pipeline errors, not FAIL verdicts.
					// We'll treat final Write as completed unless Error is set.
				}
			} else {
				status = "completed"
			}
			if opts.Error != "" {
				status = "failed"
			}
		} else {
			status = "in_progress"
			if opts.Error != "" {
				status = "failed"
			}
		}
	}

	meta := map[string]any{
		"topic":                 opts.Topic,
		"slug":                  opts.Slug,
		"episode_id":            opts.EpisodeID,
		"prompt_hash":           opts.PromptHash,
		"generated_at":          genAt.UTC().Format(time.RFC3339),
		"iterations":            iterations,
		"final_verdict":         finalVerdict,
		"docs_count":            opts.DocsCount,
		"script_words":          scriptWords,
		"script_target_minutes": targetMinutes,
		"script_wpm":            wpm,
		"duration_seconds":      durationSec,
		"sources":               sources,
		"failures":              failures,
		"config":                snap,
		"audio":                 audioMeta(opts),
		"status":                status,
	}
	if opts.Error != "" {
		meta["error"] = opts.Error
	}
	metaPath := filepath.Join(dir, "meta.json")
	if err := writeJSONAtomic(metaPath, meta); err != nil {
		return "", err
	}
	return metaPath, nil
}

func audioMeta(opts Options) map[string]any {
	if !opts.RenderedAudio {
		return map[string]any{"rendered": false}
	}
	m := map[string]any{
		"rendered": true,
		"path":     opts.AudioPath,
		"format":   opts.AudioFormat,
		"chunks":   opts.AudioChunks,
		"seconds":  opts.AudioSeconds,
	}
	if opts.AudioSpeakerRef != "" {
		m["speaker_ref"] = opts.AudioSpeakerRef
	}
	return m
}

func writeJSON(path string, v any) error {
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, raw, 0o644)
}

// writeJSONAtomic writes JSON to path atomically via a temp file + rename.
// This ensures that a failure mid-write (e.g. audio timeout crash after
// script but before meta) does not leave a zero-byte or corrupt meta.json
// that would cause scanEpisodes to skip the episode and appear as "cleared".
func writeJSONAtomic(path string, v any) error {
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".tmp-"+filepath.Base(path)+"-*.json")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Chmod(tmpName, 0o644); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}
