package cli

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/gabe-l-hart/podcasts/internal/config"
	"github.com/gabe-l-hart/podcasts/internal/pipeline"
)

func TestRunWithVoiceSamplePersistsFile(t *testing.T) {
	tmpVoice := filepath.Join(t.TempDir(), "voice.wav")
	voiceData := makeTestWAV(1.0, 24000)
	if err := os.WriteFile(tmpVoice, voiceData, 0o644); err != nil {
		t.Fatal(err)
	}
	outDir := t.TempDir()
	opts := Options{
		Topic:           "voice persist test " + t.Name(),
		OutDir:          outDir,
		Mock:            true,
		Force:           true,
		VoiceSamplePath: tmpVoice,
		VoiceSampleText: "hello my voice",
		Stdout:          io.Discard,
	}
	if err := Run(context.Background(), opts, io.Discard); err != nil {
		t.Fatalf("Run: %v", err)
	}
	entries, err := os.ReadDir(outDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("expected 1 episode dir, got %d", len(entries))
	}
	episodeDir := filepath.Join(outDir, entries[0].Name())
	voiceCopy := filepath.Join(episodeDir, "voice-sample.wav")
	if _, err := os.Stat(voiceCopy); err != nil {
		t.Fatalf("voice-sample.wav not found in episode dir: %v", err)
	}
	copied, err := os.ReadFile(voiceCopy)
	if err != nil {
		t.Fatal(err)
	}
	if len(copied) != len(voiceData) {
		t.Fatalf("voice copy size %d, want %d", len(copied), len(voiceData))
	}
	raw, err := os.ReadFile(filepath.Join(episodeDir, "meta.json"))
	if err != nil {
		t.Fatal(err)
	}
	var meta map[string]any
	_ = json.Unmarshal(raw, &meta)
	_ = meta
}

func TestRenderAudioWithVoiceOverrideUsesVoice(t *testing.T) {
	var mu sync.Mutex
	var bodies []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var payload map[string]any
		json.Unmarshal(body, &payload)
		mu.Lock()
		bodies = append(bodies, payload)
		mu.Unlock()
		input, _ := payload["input"].(string)
		words := len(strings.Fields(input))
		dur := float64(words)/150*60 + 0.1
		w.Header().Set("Content-Type", "audio/wav")
		w.Write(makeTestWAV(dur, 24000))
	}))
	defer srv.Close()

	voiceData := []byte("fake-voice-wav-data")
	tmpVoice := filepath.Join(t.TempDir(), "myvoice.wav")
	if err := os.WriteFile(tmpVoice, voiceData, 0o644); err != nil {
		t.Fatal(err)
	}

	cfg := config.Default()
	cfg.LLM.BaseURL = "http://x/v1"
	cfg.LLM.Model = "m"
	cfg.Critic.LLM.BaseURL = "http://x/v1"
	cfg.Critic.LLM.Model = "m"
	cfg.TTS.BaseURL = srv.URL
	cfg.TTS.Model = "test-tts"
	cfg.TTS.SpeakerRef = tmpVoice
	cfg.TTS.SpeakerRefText = "my voice transcript"
	cfg.TTS.BatchSize = 2
	cfg.TTS.MaxChars = 500
	cfg.Pipeline.TargetMinutes = 17
	cfg.Pipeline.WordsPerMinute = 150

	script := &pipeline.Script{
		Title: "Test",
		Segments: []pipeline.Segment{
			{Kind: "intro", Title: "Intro", Text: strings.Repeat("Hello world. ", 20)},
			{Kind: "body", Title: "Body", Text: strings.Repeat("Another sentence here. ", 20)},
		},
	}
	dir := t.TempDir()
	ctx := context.Background()
	_, _, nparts, _, err := renderAudio(ctx, cfg, script, dir, func(string, ...any) {}, false)
	if err != nil {
		t.Fatalf("renderAudio: %v", err)
	}
	if nparts == 0 {
		t.Fatal("no parts rendered")
	}
	mu.Lock()
	nBodies := len(bodies)
	mu.Unlock()
	if nBodies != nparts {
		t.Fatalf("server saw %d requests, want %d", nBodies, nparts)
	}
	expectedB64 := base64.StdEncoding.EncodeToString(voiceData)
	mu.Lock()
	defer mu.Unlock()
	for i, payload := range bodies {
		ref, ok := payload["speaker_ref_b64"].(string)
		if !ok || ref == "" {
			t.Fatalf("request %d missing speaker_ref_b64", i)
		}
		if ref != expectedB64 {
			t.Fatalf("request %d speaker_ref_b64 mismatch", i)
		}
		if payload["speaker_ref_text"] != "my voice transcript" {
			t.Fatalf("request %d speaker_ref_text = %v, want %q", i, payload["speaker_ref_text"], "my voice transcript")
		}
	}
}

func TestRenderAudioVoiceOverrideViaOptions(t *testing.T) {
	var mu sync.Mutex
	var bodies []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var payload map[string]any
		json.Unmarshal(body, &payload)
		mu.Lock()
		bodies = append(bodies, payload)
		mu.Unlock()
		input, _ := payload["input"].(string)
		words := len(strings.Fields(input))
		dur := float64(words)/150*60 + 0.1
		w.Header().Set("Content-Type", "audio/wav")
		w.Write(makeTestWAV(dur, 24000))
	}))
	defer srv.Close()

	voiceData := []byte("override-voice-data")
	tmpVoice := filepath.Join(t.TempDir(), "override.wav")
	if err := os.WriteFile(tmpVoice, voiceData, 0o644); err != nil {
		t.Fatal(err)
	}

	cfg := config.Default()
	cfg.LLM.BaseURL = "http://mock.local/v1"
	cfg.LLM.Model = "mock-model"
	cfg.Critic.LLM.BaseURL = "http://mock.local/v1"
	cfg.Critic.LLM.Model = "mock-model"
	cfg.TTS.BaseURL = srv.URL
	cfg.TTS.Model = "test-tts"
	cfg.TTS.SpeakerRef = ""
	cfg.TTS.BatchSize = 2
	cfg.Pipeline.TargetMinutes = 17
	cfg.Pipeline.WordsPerMinute = 150
	cfg.Sources.Arxiv = true

	cfgCopy := *cfg
	cfgCopy.TTS.SpeakerRef = tmpVoice
	cfgCopy.TTS.SpeakerRefText = "override transcript"

	script := &pipeline.Script{
		Title: "Test",
		Segments: []pipeline.Segment{
			{Kind: "intro", Title: "Intro", Text: "Hello world. This is a test."},
		},
	}
	dir := t.TempDir()
	_, _, _, _, err := renderAudio(context.Background(), &cfgCopy, script, dir, func(string, ...any) {}, false)
	if err != nil {
		t.Fatalf("renderAudio with override: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(bodies) == 0 {
		t.Fatal("no TTS requests")
	}
	expectedB64 := base64.StdEncoding.EncodeToString(voiceData)
	if bodies[0]["speaker_ref_b64"] != expectedB64 {
		t.Fatalf("override not applied: got %v", bodies[0]["speaker_ref_b64"])
	}
}
