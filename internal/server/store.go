package server

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// scanEpisodes walks outDir and returns EpisodeSummary for each directory
// containing a meta.json. It is the backing store for GET /api/episodes.
func scanEpisodes(outDir string) ([]EpisodeSummary, error) {
	entries, err := os.ReadDir(outDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var episodes []EpisodeSummary
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		dir := filepath.Join(outDir, e.Name())
		metaPath := filepath.Join(dir, "meta.json")
		raw, err := os.ReadFile(metaPath)
		if err != nil {
			continue
		}
		var meta map[string]any
		if err := json.Unmarshal(raw, &meta); err != nil {
			continue
		}
		summary := metaToSummary(meta, dir, e.Name())
		episodes = append(episodes, summary)
	}
	// Sort by generated_at descending (newest first).
	sort.Slice(episodes, func(i, j int) bool {
		ti, _ := time.Parse(time.RFC3339, episodes[i].GeneratedAt)
		tj, _ := time.Parse(time.RFC3339, episodes[j].GeneratedAt)
		return ti.After(tj)
	})
	return episodes, nil
}

// metaToSummary converts a parsed meta.json into an EpisodeSummary.
func metaToSummary(meta map[string]any, dir, dirName string) EpisodeSummary {
	str := func(k string) string {
		if v, ok := meta[k].(string); ok {
			return v
		}
		return ""
	}
	intVal := func(k string) int {
		switch v := meta[k].(type) {
		case float64:
			return int(v)
		case int:
			return v
		default:
			return 0
		}
	}
	floatVal := func(k string) float64 {
		switch v := meta[k].(type) {
		case float64:
			return v
		case int:
			return float64(v)
		default:
			return 0
		}
	}
	episodeID := str("episode_id")
	if episodeID == "" {
		episodeID = dirName
	}
	s := EpisodeSummary{
		EpisodeID:    episodeID,
		Slug:         str("slug"),
		PromptHash:   str("prompt_hash"),
		Topic:        str("topic"),
		Dir:          dir,
		WordCount:    intVal("script_words"),
		DurationSec:  floatVal("duration_seconds"),
		Iterations:   intVal("iterations"),
		GeneratedAt:  str("generated_at"),
		SourcesCount: 0,
	}
	if sources, ok := meta["sources"].([]any); ok {
		s.SourcesCount = len(sources)
	}
	// verdict
	if verdict, ok := meta["final_verdict"].(map[string]any); ok {
		if pass, ok := verdict["pass"].(bool); ok {
			s.VerdictPass = &pass
			if pass {
				s.Verdict = "PASS"
			} else {
				s.Verdict = "FAIL"
			}
		}
		if src, ok := verdict["source"].(string); ok && src != "" {
			if s.Verdict != "" {
				s.Verdict += " (" + src + ")"
			} else {
				s.Verdict = src
			}
		}
	}
	// audio
	if audio, ok := meta["audio"].(map[string]any); ok {
		if rendered, ok := audio["rendered"].(bool); ok {
			s.HasAudio = rendered
		}
		if fmt, ok := audio["format"].(string); ok {
			s.AudioFormat = fmt
		}
		if sec, ok := audio["seconds"].(float64); ok {
			s.AudioSeconds = sec
		}
	}
	// Fallback: check if audio file exists on disk
	if !s.HasAudio {
		for _, ext := range []string{"wav", "mp3", "opus", "flac", "aac", "pcm"} {
			if _, err := os.Stat(filepath.Join(dir, "audio."+ext)); err == nil {
				s.HasAudio = true
				s.AudioFormat = ext
				break
			}
		}
	}
	// Voice sample provenance: check for voice-sample file or meta reference
	for _, vf := range []string{"voice-sample.wav", "voice-sample.mp3", "voice.wav", "voice-reference.wav"} {
		if _, err := os.Stat(filepath.Join(dir, vf)); err == nil {
			s.HasVoiceSample = true
			s.VoiceFormat = strings.TrimPrefix(filepath.Ext(vf), ".")
			break
		}
	}
	if !s.HasVoiceSample {
		if audio, ok := meta["audio"].(map[string]any); ok {
			if ref, ok := audio["speaker_ref"].(string); ok && ref != "" {
				if _, err := os.Stat(ref); err == nil {
					s.HasVoiceSample = true
					s.VoiceFormat = strings.TrimPrefix(filepath.Ext(ref), ".")
				} else if _, err := os.Stat(filepath.Join(dir, filepath.Base(ref))); err == nil {
					s.HasVoiceSample = true
					s.VoiceFormat = strings.TrimPrefix(filepath.Ext(ref), ".")
				}
			}
		}
	}
	return s
}

// findEpisodeDir resolves an episode ID to its on-disk directory.
// It checks for an exact directory name match, then falls back to scanning
// meta.json for episode_id/prompt_hash/slug matches to handle legacy dirs.
func findEpisodeDir(outDir, id string) (string, error) {
	// Fast path: exact directory match.
	candidate := filepath.Join(outDir, id)
	if st, err := os.Stat(candidate); err == nil && st.IsDir() {
		return candidate, nil
	}
	// Scan all episode dirs for matching episode_id or slug.
	entries, err := os.ReadDir(outDir)
	if err != nil {
		return "", err
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		dir := filepath.Join(outDir, e.Name())
		metaPath := filepath.Join(dir, "meta.json")
		raw, err := os.ReadFile(metaPath)
		if err != nil {
			// If directory name matches legacy slug, still return it.
			if e.Name() == id {
				return dir, nil
			}
			continue
		}
		var meta map[string]any
		if err := json.Unmarshal(raw, &meta); err != nil {
			continue
		}
		if v, ok := meta["episode_id"].(string); ok && v == id {
			return dir, nil
		}
		if v, ok := meta["slug"].(string); ok && v == id {
			return dir, nil
		}
		if v, ok := meta["prompt_hash"].(string); ok && v == id {
			return dir, nil
		}
		// Also check prefix match for convenience.
		if strings.HasPrefix(id, e.Name()) || strings.HasPrefix(e.Name(), id) {
			return dir, nil
		}
	}
	return "", os.ErrNotExist
}

// loadEpisodeMeta loads and parses meta.json for an episode.
func loadEpisodeMeta(dir string) (map[string]any, error) {
	raw, err := os.ReadFile(filepath.Join(dir, "meta.json"))
	if err != nil {
		return nil, err
	}
	var meta map[string]any
	if err := json.Unmarshal(raw, &meta); err != nil {
		return nil, err
	}
	return meta, nil
}
