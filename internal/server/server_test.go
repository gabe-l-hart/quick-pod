package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gabe-l-hart/podcasts/internal/config"
	"github.com/gabe-l-hart/podcasts/internal/home"
)

// testConfig returns a minimal valid config for server tests.
func testConfig(t *testing.T) *config.Config {
	t.Helper()
	cfg := config.Default()
	cfg.LLM.BaseURL = "http://127.0.0.1:8080/v1"
	cfg.LLM.Model = "test-model"
	cfg.Critic.LLM.BaseURL = "http://127.0.0.1:8080/v1"
	cfg.Critic.LLM.Model = "test-critic"
	cfg.TTS.BaseURL = "http://127.0.0.1:8083/v1"
	cfg.TTS.Model = "test-tts"
	cfg.Sources.Arxiv = true
	cfg.Server.AllowCORS = false
	return cfg
}

func newTestServer(t *testing.T) (*Server, string) {
	t.Helper()
	cfg := testConfig(t)
	outDir := t.TempDir()
	cfg.Paths.OutputDir = outDir
	srv, err := New(Options{Config: cfg, OutDir: outDir})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return srv, outDir
}

func TestHealth(t *testing.T) {
	srv, _ := newTestServer(t)
	req := httptest.NewRequest("GET", "/health", nil)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("health code = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("health json: %v", err)
	}
	if resp["status"] != "ok" {
		t.Fatalf("health status = %v, want ok", resp["status"])
	}
}

func TestCreateEpisodeRequiresTopic(t *testing.T) {
	srv, _ := newTestServer(t)
	body := `{"docs":["file.pdf"]}`
	req := httptest.NewRequest("POST", "/api/episodes", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != 400 {
		t.Fatalf("code = %d, want 400: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "topic is required") {
		t.Fatalf("body = %s, want topic required", rec.Body.String())
	}
}

func TestCreateEpisodeInvalidUpdatePhase(t *testing.T) {
	srv, _ := newTestServer(t)
	body := `{"topic":"hello","update_phase":"bad"}`
	req := httptest.NewRequest("POST", "/api/episodes", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != 400 {
		t.Fatalf("code = %d, want 400: %s", rec.Code, rec.Body.String())
	}
}

func TestCreateAndListEpisodesMock(t *testing.T) {
	srv, _ := newTestServer(t)

	// Create episode with mock (fast)
	body := `{"topic":"test podcast topic for rest api","mock":true}`
	req := httptest.NewRequest("POST", "/api/episodes", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != 202 {
		t.Fatalf("create code = %d, want 202: %s", rec.Code, rec.Body.String())
	}
	var createResp CreateEpisodeResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &createResp); err != nil {
		t.Fatalf("create resp: %v", err)
	}
	if createResp.JobID == "" {
		t.Fatal("job_id empty")
	}
	if createResp.EpisodeID == "" {
		t.Fatal("episode_id empty")
	}
	if createResp.PromptHash == "" {
		t.Fatal("prompt_hash empty")
	}

	// Poll job until done (mock should be fast)
	var job Job
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		req = httptest.NewRequest("GET", "/api/jobs/"+createResp.JobID, nil)
		rec = httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("get job code = %d: %s", rec.Code, rec.Body.String())
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &job); err != nil {
			t.Fatalf("job json: %v", err)
		}
		if job.Status == JobCompleted || job.Status == JobFailed {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if job.Status != JobCompleted {
		t.Fatalf("job status = %s, want completed, error=%s logs=%v", job.Status, job.Error, job.Logs)
	}

	// List episodes should now have 1
	req = httptest.NewRequest("GET", "/api/episodes", nil)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("list code = %d: %s", rec.Code, rec.Body.String())
	}
	var listResp ListEpisodesResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("list json: %v", err)
	}
	if listResp.Count != 1 {
		t.Fatalf("count = %d, want 1: %+v", listResp.Count, listResp)
	}
	if len(listResp.Episodes) != 1 {
		t.Fatalf("episodes len = %d, want 1", len(listResp.Episodes))
	}
	ep := listResp.Episodes[0]
	if ep.EpisodeID != createResp.EpisodeID {
		t.Fatalf("episode_id = %q, want %q", ep.EpisodeID, createResp.EpisodeID)
	}
	if ep.Topic != "test podcast topic for rest api" {
		t.Fatalf("topic = %q", ep.Topic)
	}

	// Get detail
	req = httptest.NewRequest("GET", "/api/episodes/"+ep.EpisodeID, nil)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("detail code = %d: %s", rec.Code, rec.Body.String())
	}
	var detail EpisodeDetail
	if err := json.Unmarshal(rec.Body.Bytes(), &detail); err != nil {
		t.Fatalf("detail json: %v", err)
	}
	if detail.Topic != ep.Topic {
		t.Fatalf("detail topic = %q, want %q", detail.Topic, ep.Topic)
	}
	if detail.Script == nil {
		t.Fatal("detail script nil")
	}
}

func TestConflictOnDuplicate(t *testing.T) {
	srv, _ := newTestServer(t)
	body := `{"topic":"conflict test rest","mock":true}`
	req := httptest.NewRequest("POST", "/api/episodes", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != 202 {
		t.Fatalf("first create code = %d: %s", rec.Code, rec.Body.String())
	}
	var first CreateEpisodeResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &first)
	// Wait for completion
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		req = httptest.NewRequest("GET", "/api/jobs/"+first.JobID, nil)
		rec = httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		var job Job
		_ = json.Unmarshal(rec.Body.Bytes(), &job)
		if job.Status == JobCompleted {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}

	// Second attempt without force should 409
	req = httptest.NewRequest("POST", "/api/episodes", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != 409 {
		t.Fatalf("second create code = %d, want 409: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "already exists") {
		t.Fatalf("conflict body = %s", rec.Body.String())
	}

	// With force should succeed
	bodyForce := `{"topic":"conflict test rest","mock":true,"force":true}`
	req = httptest.NewRequest("POST", "/api/episodes", strings.NewReader(bodyForce))
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != 202 {
		t.Fatalf("force create code = %d, want 202: %s", rec.Code, rec.Body.String())
	}
	var cr2 CreateEpisodeResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &cr2)
	for i := 0; i < 100; i++ {
		req = httptest.NewRequest("GET", "/api/jobs/"+cr2.JobID, nil)
		rec = httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		var job Job
		_ = json.Unmarshal(rec.Body.Bytes(), &job)
		if job.Status == JobCompleted || job.Status == JobFailed {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestListEpisodesFilters(t *testing.T) {
	srv, outDir := newTestServer(t)
	// Create two episodes
	for _, topic := range []string{"alpha podcast", "beta podcast"} {
		body := fmt.Sprintf(`{"topic":%q,"mock":true}`, topic)
		req := httptest.NewRequest("POST", "/api/episodes", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != 202 {
			t.Fatalf("create %q: %d %s", topic, rec.Code, rec.Body.String())
		}
		var cr CreateEpisodeResponse
		_ = json.Unmarshal(rec.Body.Bytes(), &cr)
		// wait
		for i := 0; i < 100; i++ {
			req = httptest.NewRequest("GET", "/api/jobs/"+cr.JobID, nil)
			rec = httptest.NewRecorder()
			srv.ServeHTTP(rec, req)
			var job Job
			_ = json.Unmarshal(rec.Body.Bytes(), &job)
			if job.Status == JobCompleted {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	_ = outDir
	// Search filter
	req := httptest.NewRequest("GET", "/api/episodes?search=alpha", nil)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	var list ListEpisodesResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &list)
	if list.Count != 1 {
		t.Fatalf("total count = %d, want 2", list.Count)
	}
	// With search, episodes array should be filtered but count is total before pagination?
	// Our impl: count is total before pagination but after filters? Actually after filters we paginate.
	// So filtered list should have 1 entry.
	if len(list.Episodes) != 1 {
		t.Fatalf("filtered episodes len = %d, want 1", len(list.Episodes))
	}
	if !strings.Contains(strings.ToLower(list.Episodes[0].Topic), "alpha") {
		t.Fatalf("filtered topic = %q", list.Episodes[0].Topic)
	}
	// Pagination
	req = httptest.NewRequest("GET", "/api/episodes?limit=1&offset=1", nil)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	var paged ListEpisodesResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &paged)
	if len(paged.Episodes) != 1 {
		t.Fatalf("paged len = %d, want 1", len(paged.Episodes))
	}
}

func TestGetEpisodeNotFound(t *testing.T) {
	srv, _ := newTestServer(t)
	req := httptest.NewRequest("GET", "/api/episodes/nonexistent-id-xyz", nil)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != 404 {
		t.Fatalf("code = %d, want 404", rec.Code)
	}
}

func TestGetEpisodeMetaScriptResearch(t *testing.T) {
	srv, _ := newTestServer(t)
	body := `{"topic":"meta test podcast","mock":true}`
	req := httptest.NewRequest("POST", "/api/episodes", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	var cr CreateEpisodeResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &cr)
	// wait
	for i := 0; i < 100; i++ {
		req = httptest.NewRequest("GET", "/api/jobs/"+cr.JobID, nil)
		rec = httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		var job Job
		_ = json.Unmarshal(rec.Body.Bytes(), &job)
		if job.Status == JobCompleted {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	for _, path := range []string{
		"/api/episodes/" + cr.EpisodeID + "/meta",
		"/api/episodes/" + cr.EpisodeID + "/script",
		"/api/episodes/" + cr.EpisodeID + "/research",
		"/api/episodes/" + cr.EpisodeID + "/critique",
	} {
		req = httptest.NewRequest("GET", path, nil)
		rec = httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Errorf("GET %s code = %d, want 200: %s", path, rec.Code, rec.Body.String())
		}
	}
}

func TestAudioNotFound(t *testing.T) {
	srv, _ := newTestServer(t)
	// Create dry_run episode (no audio)
	body := `{"topic":"dry run no audio test","mock":true,"dry_run":true}`
	req := httptest.NewRequest("POST", "/api/episodes", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	var cr CreateEpisodeResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &cr)
	for i := 0; i < 100; i++ {
		req = httptest.NewRequest("GET", "/api/jobs/"+cr.JobID, nil)
		rec = httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		var job Job
		_ = json.Unmarshal(rec.Body.Bytes(), &job)
		if job.Status == JobCompleted {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	// Audio should 404
	req = httptest.NewRequest("GET", "/api/episodes/"+cr.EpisodeID+"/audio", nil)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != 404 {
		t.Fatalf("audio code = %d, want 404: %s", rec.Code, rec.Body.String())
	}
}

func TestAudioStreamingRange(t *testing.T) {
	srv, outDir := newTestServer(t)
	// Create a fake episode with audio file
	episodeID := "test-audio-episode-abc12345"
	dir := filepath.Join(outDir, episodeID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	// need minimal meta.json
	meta := map[string]any{
		"topic":       "test audio",
		"slug":        "test-audio",
		"episode_id":  episodeID,
		"prompt_hash": "abc123",
		"generated_at": time.Now().UTC().Format(time.RFC3339),
		"audio": map[string]any{"rendered": true, "format": "wav", "seconds": 1.0},
		"final_verdict": map[string]any{"pass": true, "source": "mock"},
	}
	raw, _ := json.Marshal(meta)
	_ = os.WriteFile(filepath.Join(dir, "meta.json"), raw, 0o644)
	// Create a minimal WAV file (1 second of silence)
	wavBytes := makeFakeWAV(16000, 1)
	_ = os.WriteFile(filepath.Join(dir, "audio.wav"), wavBytes, 0o644)

	// GET full audio
	req := httptest.NewRequest("GET", "/api/episodes/"+episodeID+"/audio", nil)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("audio full code = %d: %s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "audio") {
		t.Fatalf("content-type = %q, want audio", ct)
	}
	body := rec.Body.Bytes()
	if len(body) != len(wavBytes) {
		t.Fatalf("body len = %d, want %d", len(body), len(wavBytes))
	}
	if rec.Header().Get("Accept-Ranges") != "bytes" {
		t.Fatalf("Accept-Ranges = %q, want bytes", rec.Header().Get("Accept-Ranges"))
	}

	// Range request: first 44 bytes (header)
	req = httptest.NewRequest("GET", "/api/episodes/"+episodeID+"/audio", nil)
	req.Header.Set("Range", "bytes=0-43")
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != 206 {
		t.Fatalf("range code = %d, want 206: %s", rec.Code, rec.Body.String())
	}
	if cr := rec.Header().Get("Content-Range"); !strings.Contains(cr, "bytes") {
		t.Fatalf("Content-Range = %q, want bytes range", cr)
	}
	if len(rec.Body.Bytes()) != 44 {
		t.Fatalf("range body len = %d, want 44", len(rec.Body.Bytes()))
	}

	// Stream endpoint
	req = httptest.NewRequest("GET", "/api/episodes/"+episodeID+"/stream", nil)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("stream code = %d: %s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "audio") {
		t.Fatalf("stream content-type = %q", ct)
	}
	if !bytes.Equal(rec.Body.Bytes(), wavBytes) {
		t.Fatalf("stream body != original")
	}
}

func TestWebSocketInfoFallback(t *testing.T) {
	srv, outDir := newTestServer(t)
	episodeID := "test-ws-episode-abc12345"
	dir := filepath.Join(outDir, episodeID)
	_ = os.MkdirAll(dir, 0o755)
	meta := map[string]any{
		"topic": "ws test", "slug": "ws-test", "episode_id": episodeID,
		"prompt_hash": "abc", "generated_at": time.Now().UTC().Format(time.RFC3339),
		"audio": map[string]any{"rendered": true, "format": "wav"},
	}
	raw, _ := json.Marshal(meta)
	_ = os.WriteFile(filepath.Join(dir, "meta.json"), raw, 0o644)
	wavBytes := makeFakeWAV(8000, 1)
	_ = os.WriteFile(filepath.Join(dir, "audio.wav"), wavBytes, 0o644)

	// Non-websocket GET should return JSON info
	req := httptest.NewRequest("GET", "/api/episodes/"+episodeID+"/ws?info=1", nil)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("ws info code = %d: %s", rec.Code, rec.Body.String())
	}
	var info map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &info); err != nil {
		t.Fatalf("ws info json: %v", err)
	}
	if info["audio"] == nil {
		t.Fatal("ws info missing audio field")
	}
}

func TestJobsList(t *testing.T) {
	srv, _ := newTestServer(t)
	// Initially empty
	req := httptest.NewRequest("GET", "/api/jobs", nil)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("jobs list code = %d", rec.Code)
	}
	var resp PaginatedJobsResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	if resp.Count != 0 {
		t.Fatalf("jobs count = %d, want 0", resp.Count)
	}

	// Create one
	body := `{"topic":"jobs list test","mock":true}`
	req = httptest.NewRequest("POST", "/api/episodes", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	var cr CreateEpisodeResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &cr)

	req = httptest.NewRequest("GET", "/api/jobs", nil)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	if resp.Count != 1 {
		t.Fatalf("jobs count = %d, want 1", resp.Count)
	}
}

func TestCORSHeaders(t *testing.T) {
	cfg := testConfig(t)
	cfg.Server.AllowCORS = true
	outDir := t.TempDir()
	cfg.Paths.OutputDir = outDir
	srv, _ := New(Options{Config: cfg, OutDir: outDir})

	req := httptest.NewRequest("GET", "/api/episodes", nil)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Header().Get("Access-Control-Allow-Origin") != "*" {
		t.Fatalf("CORS header missing: %v", rec.Header())
	}
	// OPTIONS preflight
	req = httptest.NewRequest("OPTIONS", "/api/episodes", nil)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != 204 {
		t.Fatalf("OPTIONS code = %d, want 204", rec.Code)
	}
}

func TestEpisodeIDMirroringCLIBody(t *testing.T) {
	// Verify that POST body fields mirror CLI flags exactly.
	// This test documents the contract: topic, docs, dry_run, mock,
	// force, force_render, update_phase correspond 1:1 to CLI.
	srv, _ := newTestServer(t)
	cases := []struct {
		req      CreateEpisodeRequest
		wantCode int
	}{
		{CreateEpisodeRequest{Topic: "cli mirror 1", Docs: []string{"https://example.com/doc.pdf"}, Mock: true}, 202},
		{CreateEpisodeRequest{Topic: "cli mirror 2", DryRun: true, Mock: true}, 202},
		{CreateEpisodeRequest{Topic: "cli mirror 3", Mock: true, Force: true}, 202},
		{CreateEpisodeRequest{Topic: "cli mirror 4", Mock: true, ForceRender: true}, 202},
		{CreateEpisodeRequest{Topic: "cli mirror 5", Mock: true, UpdatePhase: "research"}, 404},
	}
	for i, tc := range cases {
		body, _ := json.Marshal(tc.req)
		req := httptest.NewRequest("POST", "/api/episodes", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != tc.wantCode {
			t.Fatalf("case %d code=%d want %d body=%s", i, rec.Code, tc.wantCode, rec.Body.String())
		}
		if tc.wantCode != 202 {
			continue
		}
		var cr CreateEpisodeResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &cr); err != nil {
			t.Fatalf("case %d json: %v", i, err)
		}
		// Wait for job
		for j := 0; j < 100; j++ {
			req2 := httptest.NewRequest("GET", "/api/jobs/"+cr.JobID, nil)
			rec2 := httptest.NewRecorder()
			srv.ServeHTTP(rec2, req2)
			var job Job
			_ = json.Unmarshal(rec2.Body.Bytes(), &job)
			if job.Status == JobCompleted || job.Status == JobFailed {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
}

func TestDeleteEpisode(t *testing.T) {
	srv, outDir := newTestServer(t)
	body := `{"topic":"delete test","mock":true}`
	req := httptest.NewRequest("POST", "/api/episodes", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	var cr CreateEpisodeResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &cr)
	for i := 0; i < 100; i++ {
		req = httptest.NewRequest("GET", "/api/jobs/"+cr.JobID, nil)
		rec = httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		var job Job
		_ = json.Unmarshal(rec.Body.Bytes(), &job)
		if job.Status == JobCompleted {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	// Delete
	req = httptest.NewRequest("DELETE", "/api/episodes/"+cr.EpisodeID, nil)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("delete code = %d: %s", rec.Code, rec.Body.String())
	}
	if _, err := os.Stat(filepath.Join(outDir, cr.EpisodeID)); err == nil {
		t.Fatal("dir still exists after delete")
	}
	// List should be empty
	req = httptest.NewRequest("GET", "/api/episodes", nil)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	var list ListEpisodesResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &list)
	if list.Count != 0 {
		t.Fatalf("count after delete = %d, want 0", list.Count)
	}
}

// makeFakeWAV produces a minimal PCM WAV for tests.
func makeFakeWAV(sampleRate, seconds int) []byte {
	numSamples := sampleRate * seconds
	data := make([]byte, numSamples*2) // 16-bit mono
	// Use actual WAV encoding via audio package helper would be better,
	// but we construct manually for test independence.
	// We'll use the audio package's WriteWAV via a helper if needed;
	// here we manually craft a valid WAV header.
	totalDataLen := len(data)
	// Use bytes buffer
	buf := &bytes.Buffer{}
	// RIFF
	buf.WriteString("RIFF")
	writeLE32(buf, uint32(36+totalDataLen))
	buf.WriteString("WAVE")
	buf.WriteString("fmt ")
	writeLE32(buf, 16)
	writeLE16(buf, 1) // PCM
	writeLE16(buf, 1) // channels
	writeLE32(buf, uint32(sampleRate))
	writeLE32(buf, uint32(sampleRate*2)) // byte rate
	writeLE16(buf, 2)                     // block align
	writeLE16(buf, 16)                    // bits per sample
	buf.WriteString("data")
	writeLE32(buf, uint32(totalDataLen))
	buf.Write(data)
	return buf.Bytes()
}

func writeLE16(w io.Writer, v uint16) {
	var b [2]byte
	b[0] = byte(v)
	b[1] = byte(v >> 8)
	_, _ = w.Write(b[:])
}
func writeLE32(w io.Writer, v uint32) {
	var b [4]byte
	b[0] = byte(v)
	b[1] = byte(v >> 8)
	b[2] = byte(v >> 16)
	b[3] = byte(v >> 24)
	_, _ = w.Write(b[:])
}

func TestAPIRoot(t *testing.T) {
	srv, _ := newTestServer(t)
	req := httptest.NewRequest("GET", "/api", nil)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("api root code = %d", rec.Code)
	}
	var m map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &m)
	if m["name"] == nil {
		t.Fatal("api root missing name")
	}
}

func TestHomeFallback(t *testing.T) {
	// Ensure home.OutDir works
	dir := home.OutputDir()
	if dir == "" {
		t.Fatal("home.OutputDir empty")
	}
}

func TestWebUIEnabled(t *testing.T) {
	cfg := testConfig(t)
	outDir := t.TempDir()
	cfg.Paths.OutputDir = outDir
	cfg.Server.EnableWeb = true
	srv, err := New(Options{Config: cfg, OutDir: outDir})
	if err != nil {
		t.Fatal(err)
	}
	// Root should serve embedded UI
	req := httptest.NewRequest("GET", "/", nil)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("web root code=%d want 200", rec.Code)
	}
	ct := rec.Header().Get("Content-Type")
	if !strings.Contains(ct, "text/html") {
		t.Fatalf("content-type=%q want html", ct)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "quick-pod") {
		t.Fatalf("body missing quick-pod title")
	}
	if !strings.Contains(body, "catalog") {
		t.Fatalf("body missing catalog container")
	}
	// Check assets
	for _, path := range []string{"/style.css", "/app.js"} {
		req = httptest.NewRequest("GET", path, nil)
		rec = httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("%s code=%d want 200", path, rec.Code)
		}
		if rec.Body.Len() == 0 {
			t.Fatalf("%s empty body", path)
		}
	}
	// API still works
	req = httptest.NewRequest("GET", "/api", nil)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("api with web code=%d", rec.Code)
	}
}

func TestWebUIDisabled(t *testing.T) {
	srv, _ := newTestServer(t)
	req := httptest.NewRequest("GET", "/", nil)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("root code=%d", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "quick-pod API server") {
		t.Fatalf("disabled root should show API info, got %.200s", body)
	}
}

func TestWebUIFlagOverridesConfig(t *testing.T) {
	cfg := testConfig(t)
	outDir := t.TempDir()
	cfg.Paths.OutputDir = outDir
	cfg.Server.EnableWeb = false
	srv, err := New(Options{Config: cfg, OutDir: outDir, EnableWeb: true})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("GET", "/", nil)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if !strings.Contains(rec.Body.String(), "catalog") {
		t.Fatal("flag should enable web UI even when config disabled")
	}
}

func TestWebUIIntegrationWithEpisodes(t *testing.T) {
	cfg := testConfig(t)
	outDir := t.TempDir()
	cfg.Paths.OutputDir = outDir
	cfg.Server.EnableWeb = true
	srv, _ := New(Options{Config: cfg, OutDir: outDir})
	// Create episode via API
	body := `{"topic":"web ui integration test","mock":true}`
	req := httptest.NewRequest("POST", "/api/episodes", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != 202 {
		t.Fatalf("create code=%d", rec.Code)
	}
	var cr CreateEpisodeResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &cr)
	// wait
	for i:=0;i<100;i++ {
		req = httptest.NewRequest("GET", "/api/jobs/"+cr.JobID, nil)
		rec = httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		var job Job
		_ = json.Unmarshal(rec.Body.Bytes(), &job)
		if job.Status==JobCompleted {break}
		time.Sleep(20*time.Millisecond)
	}
	// UI should still be served alongside catalog data
	req = httptest.NewRequest("GET", "/", nil)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "quick-pod") {
		t.Fatalf("UI after episode creation failed")
	}
	req = httptest.NewRequest("GET", "/api/episodes", nil)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	var list ListEpisodesResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &list)
	if list.Count != 1 {
		t.Fatalf("count=%d want 1", list.Count)
	}
}
