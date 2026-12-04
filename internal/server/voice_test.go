package server

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// makeTestWAVForVoice creates a minimal WAV for tests (reuse from server_test.go helper but redefine here)
func makeTestWAVForVoice(sampleRate, seconds int) []byte {
	// Use same helper as server_test.go's makeFakeWAV but inline
	numSamples := sampleRate * seconds
	data := make([]byte, numSamples*2)
	buf := &bytes.Buffer{}
	buf.WriteString("RIFF")
	writeLE32(buf, uint32(36+len(data)))
	buf.WriteString("WAVE")
	buf.WriteString("fmt ")
	writeLE32(buf, 16)
	writeLE16(buf, 1)
	writeLE16(buf, 1)
	writeLE32(buf, uint32(sampleRate))
	writeLE32(buf, uint32(sampleRate*2))
	writeLE16(buf, 2)
	writeLE16(buf, 16)
	buf.WriteString("data")
	writeLE32(buf, uint32(len(data)))
	buf.Write(data)
	return buf.Bytes()
}

func TestCreateEpisodeWithVoiceFile(t *testing.T) {
	srv, outDir := newTestServer(t)

	// Create a small WAV voice sample (0.5s)
	voiceWAV := makeTestWAVForVoice(24000, 1)

	// Build multipart request
	var b bytes.Buffer
	w := multipart.NewWriter(&b)
	_ = w.WriteField("topic", "voice test with file upload")
	_ = w.WriteField("mock", "true")
	fw, err := w.CreateFormFile("voice_sample", "voice.wav")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fw.Write(voiceWAV); err != nil {
		t.Fatal(err)
	}
	_ = w.WriteField("voice_sample_text", "hello this is my voice")
	w.Close()

	req := httptest.NewRequest("POST", "/api/episodes", &b)
	req.Header.Set("Content-Type", w.FormDataContentType())
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != 202 {
		t.Fatalf("create with voice file code = %d, want 202: %s", rec.Code, rec.Body.String())
	}
	var cr CreateEpisodeResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &cr); err != nil {
		t.Fatalf("create resp: %v", err)
	}
	if cr.JobID == "" {
		t.Fatal("job_id empty")
	}
	// Poll job
	var job Job
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		req = httptest.NewRequest("GET", "/api/jobs/"+cr.JobID, nil)
		rec = httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		_ = json.Unmarshal(rec.Body.Bytes(), &job)
		if job.Status == JobCompleted || job.Status == JobFailed {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if job.Status != JobCompleted {
		t.Fatalf("job status = %s, want completed, error=%s logs=%v", job.Status, job.Error, job.Logs)
	}
	if !job.HasVoiceSample {
		t.Fatalf("job HasVoiceSample = false, want true")
	}
	// Check episode has voice sample
	req = httptest.NewRequest("GET", "/api/episodes/"+cr.EpisodeID, nil)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("detail code = %d: %s", rec.Code, rec.Body.String())
	}
	var detail EpisodeDetail
	_ = json.Unmarshal(rec.Body.Bytes(), &detail)
	if !detail.HasVoiceSample {
		t.Fatalf("episode detail has_voice_sample = false, want true")
	}
	// Check voice file exists in episode dir
	episodeDir := filepath.Join(outDir, cr.EpisodeID)
	voicePath := filepath.Join(episodeDir, "voice-sample.wav")
	if _, err := os.Stat(voicePath); err != nil {
		// Also check mp3 variant
		voicePath2 := filepath.Join(episodeDir, "voice-sample.mp3")
		if _, err2 := os.Stat(voicePath2); err2 != nil {
			t.Fatalf("voice-sample file not found in episode dir: %v, %v", err, err2)
		}
	}
	// Check voice endpoint serves file
	req = httptest.NewRequest("GET", "/api/episodes/"+cr.EpisodeID+"/voice", nil)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("voice endpoint code = %d: %s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "audio") {
		t.Fatalf("voice content-type = %q, want audio", ct)
	}
	if len(rec.Body.Bytes()) == 0 {
		t.Fatal("voice body empty")
	}
}

func TestCreateEpisodeWithVoiceB64JSON(t *testing.T) {
	srv, _ := newTestServer(t)
	voiceWAV := makeTestWAVForVoice(24000, 1)
	b64 := base64.StdEncoding.EncodeToString(voiceWAV)

	body := map[string]any{
		"topic":             "voice test with b64 json",
		"mock":              true,
		"voice_sample_b64":  b64,
		"voice_sample_text": "hello b64 voice",
	}
	raw, _ := json.Marshal(body)
	req := httptest.NewRequest("POST", "/api/episodes", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != 202 {
		t.Fatalf("create with b64 code = %d: %s", rec.Code, rec.Body.String())
	}
	var cr CreateEpisodeResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &cr)
	// Poll
	var job Job
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		req = httptest.NewRequest("GET", "/api/jobs/"+cr.JobID, nil)
		rec = httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		_ = json.Unmarshal(rec.Body.Bytes(), &job)
		if job.Status == JobCompleted || job.Status == JobFailed {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if job.Status != JobCompleted {
		t.Fatalf("job status = %s, error=%s", job.Status, job.Error)
	}
	if !job.HasVoiceSample {
		t.Fatalf("HasVoiceSample false, want true")
	}
}

func TestCreateEpisodeWithSpeakerRefAlias(t *testing.T) {
	srv, _ := newTestServer(t)
	voiceWAV := makeTestWAVForVoice(24000, 1)
	b64 := base64.StdEncoding.EncodeToString(voiceWAV)
	body := map[string]any{
		"topic":           "alias test",
		"mock":            true,
		"speaker_ref_b64": b64,
		"speaker_ref_text": "alias transcript",
	}
	raw, _ := json.Marshal(body)
	req := httptest.NewRequest("POST", "/api/episodes", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != 202 {
		t.Fatalf("alias code = %d: %s", rec.Code, rec.Body.String())
	}
	var cr CreateEpisodeResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &cr)
	deadline := time.Now().Add(5 * time.Second)
	var job Job
	for time.Now().Before(deadline) {
		req = httptest.NewRequest("GET", "/api/jobs/"+cr.JobID, nil)
		rec = httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		_ = json.Unmarshal(rec.Body.Bytes(), &job)
		if job.Status == JobCompleted || job.Status == JobFailed {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if job.Status != JobCompleted {
		t.Fatalf("alias job status = %s, error=%s", job.Status, job.Error)
	}
	if !job.HasVoiceSample {
		t.Fatalf("alias HasVoiceSample false")
	}
}

func TestCreateEpisodeVoiceTooLarge(t *testing.T) {
	srv, _ := newTestServer(t)
	// Create >10MB fake data
	bigData := make([]byte, 11<<20)
	// Make it look like WAV header to pass initial check? But size check should trigger first.
	// Use generic bytes
	body := map[string]any{
		"topic":            "big voice test",
		"mock":             true,
		"voice_sample_b64": base64.StdEncoding.EncodeToString(bigData),
	}
	raw, _ := json.Marshal(body)
	req := httptest.NewRequest("POST", "/api/episodes", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != 400 {
		t.Fatalf("big voice code = %d, want 400: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "too large") && !strings.Contains(rec.Body.String(), "too") {
		t.Fatalf("error should mention too large, got %s", rec.Body.String())
	}
}

func TestCreateEpisodeVoiceInvalidWAVRejected(t *testing.T) {
	srv, _ := newTestServer(t)
	// Create invalid WAV: RIFF header but broken
	invalidWAV := []byte("RIFF\x00\x00\x00\x00WAVEfmt \x10\x00\x00\x00\x01\x00\x01\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00data\x00\x00\x00\x00")
	body := map[string]any{
		"topic":            "invalid wav test",
		"mock":             true,
		"voice_sample_b64": base64.StdEncoding.EncodeToString(invalidWAV),
	}
	raw, _ := json.Marshal(body)
	req := httptest.NewRequest("POST", "/api/episodes", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != 400 {
		t.Fatalf("invalid wav code = %d, want 400: %s", rec.Code, rec.Body.String())
	}
}

func TestVoicePreviewEndpoint(t *testing.T) {
	// Create a mock TTS server that returns a fake WAV
	ttsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Verify that speaker_ref_b64 is present
		body, _ := io.ReadAll(r.Body)
		var payload map[string]any
		_ = json.Unmarshal(body, &payload)
		if _, ok := payload["speaker_ref_b64"]; !ok {
			http.Error(w, "missing speaker_ref_b64", 400)
			return
		}
		w.Header().Set("Content-Type", "audio/wav")
		w.Write(makeTestWAVForVoice(24000, 1))
	}))
	defer ttsSrv.Close()

	cfg := testConfig(t)
	cfg.TTS.BaseURL = ttsSrv.URL + "/v1"
	cfg.TTS.Model = "test-tts"

	outDir := t.TempDir()
	cfg.Paths.OutputDir = outDir
	srv, err := New(Options{Config: cfg, OutDir: outDir})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	voiceWAV := makeTestWAVForVoice(24000, 1)
	var b bytes.Buffer
	w := multipart.NewWriter(&b)
	fw, _ := w.CreateFormFile("voice_sample", "voice.wav")
	fw.Write(voiceWAV)
	_ = w.WriteField("text", "hello preview world")
	_ = w.WriteField("voice_sample_text", "hello my voice")
	w.Close()

	req := httptest.NewRequest("POST", "/api/voice/preview", &b)
	req.Header.Set("Content-Type", w.FormDataContentType())
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("preview code = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "audio") {
		t.Fatalf("preview ct = %q, want audio", ct)
	}
	if len(rec.Body.Bytes()) == 0 {
		t.Fatal("preview body empty")
	}
	// Verify it's a WAV (starts with RIFF)
	if !bytes.HasPrefix(rec.Body.Bytes(), []byte("RIFF")) {
		t.Fatalf("preview body not WAV")
	}
}

func TestVoicePreviewRequiresVoice(t *testing.T) {
	srv, _ := newTestServer(t)
	var b bytes.Buffer
	w := multipart.NewWriter(&b)
	_ = w.WriteField("text", "hello")
	w.Close()
	req := httptest.NewRequest("POST", "/api/voice/preview", &b)
	req.Header.Set("Content-Type", w.FormDataContentType())
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != 400 {
		t.Fatalf("preview without voice code = %d, want 400: %s", rec.Code, rec.Body.String())
	}
}

func TestGetEpisodeVoiceNotFound(t *testing.T) {
	srv, _ := newTestServer(t)
	// Create episode without voice
	body := `{"topic":"no voice episode","mock":true}`
	req := httptest.NewRequest("POST", "/api/episodes", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	var cr CreateEpisodeResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &cr)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		req = httptest.NewRequest("GET", "/api/jobs/"+cr.JobID, nil)
		rec = httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		var job Job
		_ = json.Unmarshal(rec.Body.Bytes(), &job)
		if job.Status == JobCompleted {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	req = httptest.NewRequest("GET", "/api/episodes/"+cr.EpisodeID+"/voice", nil)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != 404 {
		t.Fatalf("voice not found code = %d, want 404", rec.Code)
	}
}

func TestMultipartDocsParsing(t *testing.T) {
	srv, _ := newTestServer(t)
	voiceWAV := makeTestWAVForVoice(24000, 1)
	var b bytes.Buffer
	w := multipart.NewWriter(&b)
	_ = w.WriteField("topic", "multipart docs test")
	_ = w.WriteField("mock", "true")
	_ = w.WriteField("docs", "https://example.com/doc1.pdf")
	_ = w.WriteField("docs", "1706.03762")
	fw, _ := w.CreateFormFile("voice_sample", "voice.wav")
	fw.Write(voiceWAV)
	w.Close()
	req := httptest.NewRequest("POST", "/api/episodes", &b)
	req.Header.Set("Content-Type", w.FormDataContentType())
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != 202 {
		t.Fatalf("multipart docs code = %d: %s", rec.Code, rec.Body.String())
	}
	var cr CreateEpisodeResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &cr)
	// Check job has correct docs via Request
	var job Job
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		req = httptest.NewRequest("GET", "/api/jobs/"+cr.JobID, nil)
		rec = httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		_ = json.Unmarshal(rec.Body.Bytes(), &job)
		if job.Status == JobCompleted || job.Status == JobFailed {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if len(job.Request.Docs) != 2 {
		t.Fatalf("docs len = %d, want 2, got %v", len(job.Request.Docs), job.Request.Docs)
	}
}
