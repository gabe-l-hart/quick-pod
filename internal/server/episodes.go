package server

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/gabe-l-hart/podcasts/internal/episode"
)

func (s *Server) handleCreateEpisode(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, 405, "method not allowed")
		return
	}
	// Parse request – supports both application/json and multipart/form-data (for voice upload from the WebUI).
	req, voiceData, voiceText, err := s.parseCreateRequest(r)
	if err != nil {
		writeError(w, 400, err.Error())
		return
	}
	req.Topic = strings.TrimSpace(req.Topic)
	if req.Topic == "" {
		writeError(w, 400, "topic is required")
		return
	}
	// Normalize duration aliases: target_minutes / duration / duration_minutes
	if req.DurationMinutes == 0 {
		if req.TargetMinutes != 0 {
			req.DurationMinutes = req.TargetMinutes
		} else if req.Duration != 0 {
			req.DurationMinutes = req.Duration
		}
	}
	// Keep aliases in sync for job inspection
	req.TargetMinutes = req.DurationMinutes
	req.Duration = req.DurationMinutes
	if req.DurationMinutes != 0 {
		if err := s.cfg.ValidateDuration(req.DurationMinutes); err != nil {
			writeErrorf(w, 400, "%v", err)
			return
		}
	}
	// Normalize voice aliases
	if req.VoiceSampleB64 == "" && req.SpeakerRefB64 != "" {
		req.VoiceSampleB64 = req.SpeakerRefB64
	}
	if req.VoiceSampleText == "" && req.SpeakerRefText != "" {
		req.VoiceSampleText = req.SpeakerRefText
	}
	// If voice was sent as base64 inside JSON and not via multipart file, decode it now.
	if len(voiceData) == 0 && req.VoiceSampleB64 != "" {
		decoded, err := base64.StdEncoding.DecodeString(req.VoiceSampleB64)
		if err != nil {
			if decoded2, err2 := base64.URLEncoding.DecodeString(req.VoiceSampleB64); err2 == nil {
				voiceData = decoded2
			} else {
				writeErrorf(w, 400, "invalid voice_sample_b64: %v", err)
				return
			}
		} else {
			voiceData = decoded
		}
		if voiceText == "" {
			voiceText = req.VoiceSampleText
		}
	}
	// Prefer explicit voiceText from multipart/form parsing
	if voiceText != "" {
		req.VoiceSampleText = voiceText
	}
	if len(voiceData) > 0 {
		if err := validateVoiceData(voiceData); err != nil {
			writeErrorf(w, 400, "voice sample invalid: %v", err)
			return
		}
	}
	// Clear base64 from request before queuing (avoid bloating job store with large blobs)
	req.VoiceSampleB64 = ""
	req.SpeakerRefB64 = ""
	if req.UpdatePhase != "" {
		if err := episode.ValidateUpdatePhase(req.UpdatePhase); err != nil {
			writeError(w, 400, err.Error())
			return
		}
	}
	if req.Force && req.UpdatePhase != "" {
		writeError(w, 400, "cannot use force and update_phase together; choose one")
		return
	}

	episodeID := episode.EpisodeID(req.Topic)
	promptHash := episode.PromptHash(req.Topic)
	episodeDir := filepath.Join(s.outDir, episodeID)

	// Conflict check (mirrors CLI).
	existingDir, _, err := episode.FindExisting(s.outDir, req.Topic)
	if err != nil {
		writeErrorf(w, 500, "conflict check: %v", err)
		return
	}
	if existingDir != "" {
		switch {
		case req.Force:
			// allowed, will overwrite
		case req.UpdatePhase != "":
			// allowed, will update
		default:
			// Conflict – return 409 with guidance.
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(409)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"error":       fmt.Sprintf("episode with prompt hash %s already exists at %s. Use force to overwrite or update_phase to update a phase", promptHash, existingDir),
				"code":        "conflict",
				"episode_id":  episodeID,
				"prompt_hash": promptHash,
				"existing_dir": existingDir,
				"hint":        "set force:true to overwrite or update_phase to one of research, script, render",
			})
			return
		}
	} else if req.UpdatePhase != "" {
		writeErrorf(w, 404, "no existing episode for prompt hash %s at %s — cannot update %q (no episode to update)", promptHash, episodeDir, req.UpdatePhase)
		return
	}

	job := s.jobs.NewJob(req, episodeID, promptHash, episodeDir)
	// Persist voice sample if provided – name file after job ID so concurrent uploads do not clash.
	if len(voiceData) > 0 {
		ext := ".wav"
		if len(voiceData) >= 3 && string(voiceData[0:3]) == "ID3" {
			ext = ".mp3"
		}
		voicePath, err := s.saveVoiceSample(job.ID, voiceData, ext)
		if err != nil {
			writeErrorf(w, 400, "voice sample: %v", err)
			return
		}
		s.jobs.SetVoiceSample(job.ID, voicePath, req.VoiceSampleText)
		// The stored job and our local pointer are the same object, but update local
		// fields explicitly for the immediate runEpisodeJob call (SetVoiceSample updated
		// the stored copy via lock, but our local `job` pointer also reflects it because
		// it points to the same struct; we set explicitly for clarity).
		job.VoiceSamplePath = voicePath
		job.VoiceSampleText = req.VoiceSampleText
		job.HasVoiceSample = true
	}
	s.runEpisodeJob(job)

	resp := CreateEpisodeResponse{
		JobID:      job.ID,
		EpisodeID:  episodeID,
		PromptHash: promptHash,
		Status:     string(JobPending),
		Message:    "episode creation queued",
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(202)
	_ = json.NewEncoder(w).Encode(resp)
}

func (s *Server) handleListEpisodes(w http.ResponseWriter, r *http.Request) {
	episodes, err := scanEpisodes(s.outDir)
	if err != nil {
		writeErrorf(w, 500, "scan episodes: %v", err)
		return
	}
	if episodes == nil {
		episodes = []EpisodeSummary{}
	}
	// Query filters: ?has_audio=true|false, ?search=query, ?limit=&offset=
	if v := r.URL.Query().Get("has_audio"); v != "" {
		want := v == "true" || v == "1"
		filtered := episodes[:0]
		for _, e := range episodes {
			if e.HasAudio == want {
				filtered = append(filtered, e)
			}
		}
		episodes = filtered
	}
	if q := r.URL.Query().Get("search"); q != "" {
		q = strings.ToLower(q)
		filtered := episodes[:0]
		for _, e := range episodes {
			if strings.Contains(strings.ToLower(e.Topic), q) || strings.Contains(strings.ToLower(e.EpisodeID), q) || strings.Contains(strings.ToLower(e.Slug), q) {
				filtered = append(filtered, e)
			}
		}
		episodes = filtered
	}
	// Pagination
	total := len(episodes)
	limit := total
	offset := 0
	if v := r.URL.Query().Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 {
			limit = n
		}
	}
	if v := r.URL.Query().Get("offset"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 {
			offset = n
		}
	}
	if offset > total {
		offset = total
	}
	end := offset + limit
	if end > total {
		end = total
	}
	episodes = episodes[offset:end]

	writeJSON(w, 200, ListEpisodesResponse{
		Episodes: episodes,
		Count:    total,
	})
}

func (s *Server) handleGetEpisode(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if id == "" {
		writeError(w, 400, "episode id is required")
		return
	}
	dir, err := findEpisodeDir(s.outDir, id)
	if err != nil {
		writeErrorf(w, 404, "episode %q not found: %v", id, err)
		return
	}
	meta, err := loadEpisodeMeta(dir)
	if err != nil {
		writeErrorf(w, 500, "load meta: %v", err)
		return
	}
	summary := metaToSummary(meta, dir, filepath.Base(dir))

	detail := EpisodeDetail{
		EpisodeSummary: summary,
		Meta:           meta,
	}

	// Load script.json if present.
	if raw, err := os.ReadFile(filepath.Join(dir, "script.json")); err == nil {
		var script any
		if err := json.Unmarshal(raw, &script); err == nil {
			detail.Script = script
		}
	}
	// Load script.md
	if raw, err := os.ReadFile(filepath.Join(dir, "script.md")); err == nil {
		detail.ScriptMD = string(raw)
	}
	// Load research.json
	if raw, err := os.ReadFile(filepath.Join(dir, "research.json")); err == nil {
		var research any
		if err := json.Unmarshal(raw, &research); err == nil {
			detail.Research = research
		}
	}
	if raw, err := os.ReadFile(filepath.Join(dir, "research.md")); err == nil {
		detail.BriefText = string(raw)
	}
	// Load critique.json
	if raw, err := os.ReadFile(filepath.Join(dir, "critique.json")); err == nil {
		var critique any
		if err := json.Unmarshal(raw, &critique); err == nil {
			detail.Critique = critique
		}
	}

	writeJSON(w, 200, detail)
}

func (s *Server) handleGetEpisodeMeta(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	dir, err := findEpisodeDir(s.outDir, id)
	if err != nil {
		writeErrorf(w, 404, "episode %q not found", id)
		return
	}
	raw, err := os.ReadFile(filepath.Join(dir, "meta.json"))
	if err != nil {
		writeErrorf(w, 404, "meta.json not found for %q", id)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(200)
	_, _ = w.Write(raw)
}

func (s *Server) handleGetEpisodeScript(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	dir, err := findEpisodeDir(s.outDir, id)
	if err != nil {
		writeErrorf(w, 404, "episode %q not found", id)
		return
	}
	// Prefer JSON.
	if raw, err := os.ReadFile(filepath.Join(dir, "script.json")); err == nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(200)
		_, _ = w.Write(raw)
		return
	}
	// Fall back to markdown.
	if raw, err := os.ReadFile(filepath.Join(dir, "script.md")); err == nil {
		w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
		w.WriteHeader(200)
		_, _ = w.Write(raw)
		return
	}
	writeErrorf(w, 404, "script not found for %q", id)
}

func (s *Server) handleGetEpisodeResearch(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	dir, err := findEpisodeDir(s.outDir, id)
	if err != nil {
		writeErrorf(w, 404, "episode %q not found", id)
		return
	}
	if raw, err := os.ReadFile(filepath.Join(dir, "research.json")); err == nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(200)
		_, _ = w.Write(raw)
		return
	}
	if raw, err := os.ReadFile(filepath.Join(dir, "research.md")); err == nil {
		w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
		w.WriteHeader(200)
		_, _ = w.Write(raw)
		return
	}
	writeErrorf(w, 404, "research not found for %q", id)
}

func (s *Server) handleGetEpisodeCritique(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	dir, err := findEpisodeDir(s.outDir, id)
	if err != nil {
		writeErrorf(w, 404, "episode %q not found", id)
		return
	}
	raw, err := os.ReadFile(filepath.Join(dir, "critique.json"))
	if err != nil {
		writeErrorf(w, 404, "critique not found for %q", id)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(200)
	_, _ = w.Write(raw)
}

func (s *Server) handleListIterations(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	dir, err := findEpisodeDir(s.outDir, id)
	if err != nil {
		writeErrorf(w, 404, "episode %q not found", id)
		return
	}
	iterDir := filepath.Join(dir, "iterations")
	entries, err := os.ReadDir(iterDir)
	if err != nil {
		if os.IsNotExist(err) {
			writeJSON(w, 200, map[string]any{"iterations": []any{}, "count": 0})
			return
		}
		writeErrorf(w, 500, "read iterations: %v", err)
		return
	}
	var iterations []map[string]any
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(iterDir, e.Name()))
		if err != nil {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err != nil {
			continue
		}
		iterations = append(iterations, m)
	}
	sort.Slice(iterations, func(i, j int) bool {
		ai, _ := iterations[i]["iteration"].(float64)
		aj, _ := iterations[j]["iteration"].(float64)
		return ai < aj
	})
	writeJSON(w, 200, map[string]any{
		"iterations": iterations,
		"count":      len(iterations),
	})
}

func (s *Server) handleGetIteration(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	nStr := r.PathValue("n")
	dir, err := findEpisodeDir(s.outDir, id)
	if err != nil {
		writeErrorf(w, 404, "episode %q not found", id)
		return
	}
	// n may be numeric; try both json and md.
	jsonPath := filepath.Join(dir, "iterations", fmt.Sprintf("iteration-%s.json", nStr))
	if raw, err := os.ReadFile(jsonPath); err == nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(200)
		_, _ = w.Write(raw)
		return
	}
	mdPath := filepath.Join(dir, "iterations", fmt.Sprintf("iteration-%s.md", nStr))
	if raw, err := os.ReadFile(mdPath); err == nil {
		w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
		w.WriteHeader(200)
		_, _ = w.Write(raw)
		return
	}
	writeErrorf(w, 404, "iteration %q not found for episode %q", nStr, id)
}

func (s *Server) handleDeleteEpisode(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	dir, err := findEpisodeDir(s.outDir, id)
	if err != nil {
		writeErrorf(w, 404, "episode %q not found", id)
		return
	}
	// Safety: never delete the output root itself or anything outside it.
	// This guards against a bug in findEpisodeDir returning "/" or outDir
	// on malformed ids, which would otherwise wipe the entire library.
	if !isInside(s.outDir, dir) || filepath.Clean(dir) == filepath.Clean(s.outDir) {
		writeErrorf(w, 500, "refusing to delete %q: resolved path is outside library or is the library root", dir)
		return
	}
	if err := os.RemoveAll(dir); err != nil {
		writeErrorf(w, 500, "delete: %v", err)
		return
	}
	writeJSON(w, 200, map[string]any{"message": "deleted", "id": id, "dir": dir})
}

func (s *Server) handleListJobs(w http.ResponseWriter, r *http.Request) {
	jobs := s.jobs.List()
	// Optional filter ?status=running
	if status := r.URL.Query().Get("status"); status != "" {
		filtered := jobs[:0]
		for _, j := range jobs {
			if string(j.Status) == status {
				filtered = append(filtered, j)
			}
		}
		jobs = filtered
	}
	writeJSON(w, 200, PaginatedJobsResponse{Jobs: jobs, Count: len(jobs)})
}

func (s *Server) handleGetJob(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	job, ok := s.jobs.Get(id)
	if !ok {
		writeErrorf(w, 404, "job %q not found", id)
		return
	}
	writeJSON(w, 200, job)
}

func (s *Server) handleGetJobLogs(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	job, ok := s.jobs.Get(id)
	if !ok {
		writeErrorf(w, 404, "job %q not found", id)
		return
	}
	// Return as text or JSON depending on Accept.
	if strings.Contains(r.Header.Get("Accept"), "text/plain") {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(200)
		for _, line := range job.Logs {
			fmt.Fprintln(w, line)
		}
		return
	}
	writeJSON(w, 200, map[string]any{
		"job_id": job.ID,
		"logs":   job.Logs,
		"status": job.Status,
	})
}

// parseCreateRequest decodes POST /api/episodes from either JSON or multipart/form-data.
// For multipart it extracts the voice sample file (if any) and normalizes docs/flags.
func (s *Server) parseCreateRequest(r *http.Request) (CreateEpisodeRequest, []byte, string, error) {
	ct := r.Header.Get("Content-Type")
	if strings.HasPrefix(ct, "multipart/form-data") {
		// Limit total request size to 12 MB (voice 10 MB + metadata)
		r.Body = http.MaxBytesReader(nil, r.Body, 20<<20)
		if err := r.ParseMultipartForm(20 << 20); err != nil {
			return CreateEpisodeRequest{}, nil, "", fmt.Errorf("parse multipart: %v", err)
		}
		// Topic (required)
		req := CreateEpisodeRequest{
			Topic:           r.FormValue("topic"),
			UpdatePhase:     r.FormValue("update_phase"),
			VoiceSampleText: r.FormValue("voice_sample_text"),
		}
		if req.VoiceSampleText == "" {
			req.VoiceSampleText = r.FormValue("speaker_ref_text")
		}
		// Docs: support repeated "docs" fields and JSON array in "docs" or "docs_json"
		req.Docs = parseDocsFromForm(r)
		// Flags
		req.DryRun = parseBoolForm(r.FormValue("dry_run"))
		req.Mock = parseBoolForm(r.FormValue("mock"))
		req.Force = parseBoolForm(r.FormValue("force"))
		req.ForceRender = parseBoolForm(r.FormValue("force_render"))
		// Duration: support duration_minutes / target_minutes / duration aliases
		if v := r.FormValue("duration_minutes"); v != "" {
			if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
				req.DurationMinutes = n
			}
		}
		if req.DurationMinutes == 0 {
			if v := r.FormValue("target_minutes"); v != "" {
				if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
					req.DurationMinutes = n
				}
			}
		}
		if req.DurationMinutes == 0 {
			if v := r.FormValue("duration"); v != "" {
				if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
					req.DurationMinutes = n
				}
			}
		}
		req.TargetMinutes = req.DurationMinutes
		req.Duration = req.DurationMinutes
		// Also support voice_sample_b64 as form field for clients that cannot send file
		if b64 := r.FormValue("voice_sample_b64"); b64 != "" {
			req.VoiceSampleB64 = b64
		} else if b64 := r.FormValue("speaker_ref_b64"); b64 != "" {
			req.SpeakerRefB64 = b64
		}
		// Voice file: prefer "voice_sample", fallback "voice_sample_file", "speaker_ref", "file"
		var voiceData []byte
		for _, key := range []string{"voice_sample", "voice_sample_file", "speaker_ref", "file"} {
			if file, _, err := r.FormFile(key); err == nil {
				data, err := io.ReadAll(io.LimitReader(file, maxVoiceBytes+1))
				file.Close()
				if err != nil {
					return CreateEpisodeRequest{}, nil, "", fmt.Errorf("read voice sample: %v", err)
				}
				if len(data) > maxVoiceBytes {
					return CreateEpisodeRequest{}, nil, "", fmt.Errorf("voice sample too large")
				}
				voiceData = data
				break
			}
		}
		return req, voiceData, req.VoiceSampleText, nil
	}
	// JSON path – 20 MB to allow base64 overhead (10 MB raw → ~13.3 MB base64)
	r.Body = http.MaxBytesReader(nil, r.Body, 20<<20)
	limited := io.LimitReader(r.Body, 20<<20)
	var req CreateEpisodeRequest
	if err := json.NewDecoder(limited).Decode(&req); err != nil {
		return CreateEpisodeRequest{}, nil, "", fmt.Errorf("invalid JSON: %v", err)
	}
	// For JSON, voice data will be decoded later from base64 field; return empty for now
	return req, nil, req.VoiceSampleText, nil
}

func parseDocsFromForm(r *http.Request) []string {
	// Prefer explicit repeated fields: r.Form["docs"]
	if vals, ok := r.Form["docs"]; ok && len(vals) > 0 {
		// If single value looks like JSON array, decode it
		if len(vals) == 1 && strings.HasPrefix(strings.TrimSpace(vals[0]), "[") {
			var arr []string
			if err := json.Unmarshal([]byte(vals[0]), &arr); err == nil {
				return arr
			}
		}
		// Filter empty
		var out []string
		for _, v := range vals {
			if strings.TrimSpace(v) != "" {
				out = append(out, v)
			}
		}
		return out
	}
	// Also check "docs_json" or "docs[]"
	for _, key := range []string{"docs_json", "docs[]"} {
		if v := r.FormValue(key); v != "" {
			if strings.HasPrefix(strings.TrimSpace(v), "[") {
				var arr []string
				if err := json.Unmarshal([]byte(v), &arr); err == nil {
					return arr
				}
			}
			if v != "" {
				return []string{v}
			}
		}
	}
	return nil
}

func parseBoolForm(v string) bool {
	v = strings.TrimSpace(strings.ToLower(v))
	return v == "true" || v == "1" || v == "on" || v == "yes" || v == "checked"
}
