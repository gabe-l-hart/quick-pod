// Package artifacts writes the episode's files to the output directory.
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
}

// Write writes the episode artifacts into dir and returns the paths written.
// It is careful to never delete or truncate files outside dir, and to use
// atomic renames for meta.json so a crash or concurrent failure does not
// leave the library in a corrupted state that would appear as "cleared".
func Write(dir string, opts Options) ([]string, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	var written []string

	// script.md
	scriptPath := filepath.Join(dir, "script.md")
	if err := os.WriteFile(scriptPath, []byte(opts.Result.Script.RenderMarkdown()), 0o644); err != nil {
		return nil, err
	}
	written = append(written, scriptPath)

	// script.json — machine-readable for --update render
	if opts.Result.Script != nil {
		path := filepath.Join(dir, "script.json")
		if err := writeJSON(path, opts.Result.Script); err != nil {
			return nil, err
		}
		written = append(written, path)
	}

	// research.md
	if opts.Result.Brief != nil {
		path := filepath.Join(dir, "research.md")
		var b strings.Builder
		fmt.Fprintf(&b, "# Research brief: %s\n\n", opts.Topic)
		b.WriteString(opts.Result.Brief.Text)
		if len(opts.Result.Brief.Sources) > 0 {
			b.WriteString("\n\n---\n\n## Sources\n")
			for _, s := range opts.Result.Brief.Sources {
				fmt.Fprintf(&b, "- [%d] %s — %s\n", s.Index, s.Title, s.URL)
			}
		}
		if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
			return nil, err
		}
		written = append(written, path)
		// research.json — machine-readable for --update script
		rPath := filepath.Join(dir, "research.json")
		if err := writeJSON(rPath, opts.Result.Brief); err != nil {
			return nil, err
		}
		written = append(written, rPath)
	}

	// critique.json
	if opts.Result.Critique != nil {
		path := filepath.Join(dir, "critique.json")
		if err := writeJSON(path, opts.Result.Critique); err != nil {
			return nil, err
		}
		written = append(written, path)
	}

	// iterations
	if len(opts.Result.Iterations) > 0 {
		iterDir := filepath.Join(dir, "iterations")
		if err := os.MkdirAll(iterDir, 0o755); err != nil {
			return nil, err
		}
		keep := map[string]bool{}
		for _, it := range opts.Result.Iterations {
			keep[fmt.Sprintf("iteration-%d.md", it.N)] = true
			keep[fmt.Sprintf("iteration-%d.json", it.N)] = true
		}
		// remove stale iteration files from earlier failed/partial runs
		entries, _ := os.ReadDir(iterDir)
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), "iteration-") && !keep[e.Name()] {
				_ = os.Remove(filepath.Join(iterDir, e.Name()))
			}
		}
		for _, it := range opts.Result.Iterations {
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

	// meta.json
	snap, err := opts.Config.Snapshot()
	if err != nil {
		return nil, err
	}
	var sources []research.Source
	var failures []string
	if opts.Result.Brief != nil {
		sources = append([]research.Source{}, opts.Result.Brief.Sources...)
		sort.Slice(sources, func(i, j int) bool { return sources[i].Index < sources[j].Index })
		failures = opts.Result.Brief.Failures
	}
	genAt := opts.GeneratedAt
	if genAt.IsZero() {
		genAt = time.Now()
	}
	meta := map[string]any{
		"topic":           opts.Topic,
		"slug":            opts.Slug,
		"episode_id":      opts.EpisodeID,
		"prompt_hash":     opts.PromptHash,
		"generated_at":    genAt.UTC().Format(time.RFC3339),
		"iterations":      len(opts.Result.Iterations),
		"final_verdict":   opts.Result.Decision,
		"docs_count":      opts.DocsCount,
		"script_words":    opts.Result.Script.TotalWords(),
		"script_target_minutes": opts.Config.Pipeline.TargetMinutes,
		"script_wpm":      opts.Config.Pipeline.WordsPerMinute,
		"duration_seconds": opts.Result.Script.DurationSec(opts.Config.Pipeline.WordsPerMinute),
		"sources":         sources,
		"failures":        failures,
		"config":          snap,
		"audio":           audioMeta(opts),
	}
	metaPath := filepath.Join(dir, "meta.json")
	if err := writeJSONAtomic(metaPath, meta); err != nil {
		return nil, err
	}
	written = append(written, metaPath)

	return written, nil
}

func audioMeta(opts Options) map[string]any {
	if !opts.RenderedAudio {
		return map[string]any{"rendered": false}
	}
	m := map[string]any{
		"rendered":  true,
		"path":      opts.AudioPath,
		"format":    opts.AudioFormat,
		"chunks":    opts.AudioChunks,
		"seconds":   opts.AudioSeconds,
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
