package episode

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/gabe-l-hart/podcasts/internal/decision"
	"github.com/gabe-l-hart/podcasts/internal/pipeline"
	"github.com/gabe-l-hart/podcasts/internal/research"
)

// LoadBrief loads a previously saved research brief from episodeDir.
// It prefers research.json (machine-readable) and falls back to research.md.
func LoadBrief(episodeDir string) (*research.Brief, error) {
	// Try research.json first.
	jsonPath := filepath.Join(episodeDir, "research.json")
	if raw, err := os.ReadFile(jsonPath); err == nil {
		var b research.Brief
		if err := json.Unmarshal(raw, &b); err == nil {
			return &b, nil
		}
	}
	// Fallback: try to reconstruct from meta.json + research.md
	metaPath := filepath.Join(episodeDir, "meta.json")
	metaRaw, err := os.ReadFile(metaPath)
	if err != nil {
		return nil, fmt.Errorf("no previous research found at %s: %w", episodeDir, err)
	}
	var meta map[string]any
	if err := json.Unmarshal(metaRaw, &meta); err != nil {
		return nil, err
	}
	researchMDPath := filepath.Join(episodeDir, "research.md")
	md, err := os.ReadFile(researchMDPath)
	if err != nil {
		return nil, fmt.Errorf("no research.md in %s: %w", episodeDir, err)
	}
	// Extract topic from meta.
	topic, _ := meta["topic"].(string)
	// Try to get sources/failures from meta.
	var sources []research.Source
	var failures []string
	if v, ok := meta["sources"]; ok {
		if raw, err := json.Marshal(v); err == nil {
			_ = json.Unmarshal(raw, &sources)
		}
	}
	if v, ok := meta["failures"]; ok {
		if raw, err := json.Marshal(v); err == nil {
			_ = json.Unmarshal(raw, &failures)
		}
	}
	text := string(md)
	return &research.Brief{
		Topic:    topic,
		Text:     text,
		Sources:  sources,
		Failures: failures,
	}, nil
}

// LoadScript loads a previously saved script from episodeDir.
// It prefers script.json.
func LoadScript(episodeDir string) (*pipeline.Script, error) {
	jsonPath := filepath.Join(episodeDir, "script.json")
	raw, err := os.ReadFile(jsonPath)
	if err != nil {
		return nil, fmt.Errorf("no previous script found at %s (missing script.json): %w", episodeDir, err)
	}
	var s pipeline.Script
	if err := json.Unmarshal(raw, &s); err != nil {
		return nil, fmt.Errorf("invalid script.json at %s: %w", episodeDir, err)
	}
	if len(s.Segments) == 0 {
		return nil, fmt.Errorf("script.json at %s has no segments", episodeDir)
	}
	return &s, nil
}

// LoadIterations loads prior iterations from episodeDir/iterations.
func LoadIterations(episodeDir string) ([]pipeline.Iteration, error) {
	iterDir := filepath.Join(episodeDir, "iterations")
	entries, err := os.ReadDir(iterDir)
	if err != nil {
		return nil, err
	}
	var iters []pipeline.Iteration
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(iterDir, e.Name()))
		if err != nil {
			continue
		}
		var wrapper struct {
			Iteration int               `json:"iteration"`
			Script    *pipeline.Script  `json:"script"`
			Critique  *pipeline.Critique `json:"critique"`
			Decision  *decision.Result  `json:"decision"`
		}
		if err := json.Unmarshal(raw, &wrapper); err != nil {
			continue
		}
		it := pipeline.Iteration{
			N:        wrapper.Iteration,
			Script:   wrapper.Script,
			Critique: wrapper.Critique,
			Decision: wrapper.Decision,
		}
		iters = append(iters, it)
	}
	sort.Slice(iters, func(i, j int) bool { return iters[i].N < iters[j].N })
	return iters, nil
}

// LoadResult loads a prior pipeline Result from episodeDir by reading research, script, and iterations.
// It attempts to reconstruct the full Result; if some parts are missing, it returns what it can.
func LoadResult(episodeDir string) (*pipeline.Result, error) {
	brief, err := LoadBrief(episodeDir)
	if err != nil {
		brief = nil
	}
	script, err := LoadScript(episodeDir)
	if err != nil {
		return nil, err
	}
	iters, _ := LoadIterations(episodeDir)
	// Try to load meta for critique/decision and summary
	metaPath := filepath.Join(episodeDir, "meta.json")
	var meta map[string]any
	if raw, err := os.ReadFile(metaPath); err == nil {
		_ = json.Unmarshal(raw, &meta)
	}
	var summary string
	if brief != nil {
		summary = brief.Text
		if len(summary) > 200 {
			summary = summary[:200]
		}
	}
	// Derive final verdict from last iteration if available
	var lastCritique *pipeline.Critique
	var lastDecision *decision.Result
	if len(iters) > 0 {
		lastCritique = iters[len(iters)-1].Critique
		lastDecision = iters[len(iters)-1].Decision
	}
	return &pipeline.Result{
		Script:     script,
		Brief:      brief,
		Summary:    summary,
		Iterations: iters,
		Critique:   lastCritique,
		Decision:   lastDecision,
	}, nil
}

// SaveTemp is not needed; artifacts.Write handles persistence.
