package cli

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gabe-l-hart/podcasts/internal/audio"
	"github.com/gabe-l-hart/podcasts/internal/config"
	"github.com/gabe-l-hart/podcasts/internal/pipeline"
	"github.com/gabe-l-hart/podcasts/internal/tts"
)

type requestRecord struct {
	Index     int
	Input     string
	HasRef    bool
	StartTime time.Time
	EndTime   time.Time
}

type concurrencyTracker struct {
	mu        sync.Mutex
	records   []requestRecord
	active    int32
	maxActive int32
	requestID int32
	delay     time.Duration
}

func newConcurrencyTrackerServer(t *testing.T, delay time.Duration) (*httptest.Server, *concurrencyTracker) {
	t.Helper()
	tr := &concurrencyTracker{delay: delay}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var payload map[string]any
		_ = json.Unmarshal(body, &payload)
		input, _ := payload["input"].(string)
		_, hasRef := payload["speaker_ref_b64"]

		cur := atomic.AddInt32(&tr.active, 1)
		for {
			max := atomic.LoadInt32(&tr.maxActive)
			if cur > max {
				if atomic.CompareAndSwapInt32(&tr.maxActive, max, cur) {
					break
				}
				continue
			}
			break
		}
		start := time.Now()
		id := int(atomic.AddInt32(&tr.requestID, 1))

		if delay > 0 {
			time.Sleep(delay)
		}

		// Return realistic duration based on word count so synthVerified does
		// not think the audio is truncated. Add idx-based epsilon for order test.
		words := len(strings.Fields(input))
		durSec := float64(words) / 150 * 60
		if durSec < 0.5 {
			durSec = 0.5
		}
		if strings.HasPrefix(input, "idx:") {
			rest := strings.TrimPrefix(input, "idx:")
			if fields := strings.Fields(rest); len(fields) > 0 {
				var n int
				for _, c := range fields[0] {
					if c >= '0' && c <= '9' {
						n = n*10 + int(c-'0')
					}
				}
				durSec += float64(n) * 0.1
			}
		}

		w.Header().Set("Content-Type", "audio/wav")
		w.Write(makeTestWAV(durSec, 24000))

		end := time.Now()
		atomic.AddInt32(&tr.active, -1)
		tr.mu.Lock()
		tr.records = append(tr.records, requestRecord{
			Index:     id,
			Input:     input,
			HasRef:    hasRef,
			StartTime: start,
			EndTime:   end,
		})
		tr.mu.Unlock()
	}))
	return srv, tr
}

func TestSynthesizeParallelPreservesOrder(t *testing.T) {
	srv, tr := newConcurrencyTrackerServer(t, 20*time.Millisecond)
	defer srv.Close()
	client := tts.New(srv.URL, "", "test-model", "default", "wav", 1.0, false)
	client.SpeakerRef = []byte("preset-ref")
	client.SpeakerRefText = "preset text"

	chunks := []string{
		"idx:0 hello world this is chunk zero",
		"idx:1 hello world this is chunk one with a bit more text",
		"idx:2 hello world chunk two",
		"idx:3 hello world chunk three is here",
		"idx:4 hello world final chunk four",
		"idx:5 hello world final chunk five",
	}

	results, err := synthesizeParallel(context.Background(), client, chunks, 150, "wav", 3, len(chunks), 0, func(string, ...any) {})
	if err != nil {
		t.Fatalf("synthesizeParallel: %v", err)
	}
	if len(results) != len(chunks) {
		t.Fatalf("results len %d, want %d", len(results), len(chunks))
	}
	for i, data := range results {
		dur, err := audio.Duration(data)
		if err != nil {
			t.Fatalf("audio.Duration chunk %d: %v", i, err)
		}
		// expected is words/150*60 + i*0.1
		words := len(strings.Fields(chunks[i]))
		expectedDur := float64(words)/150*60 + float64(i)*0.1
		if expectedDur < 0.5 {
			expectedDur = 0.5 + float64(i)*0.1
		}
		if dur < expectedDur-0.05 || dur > expectedDur+0.05 {
			t.Fatalf("chunk %d duration %.2f, expected %.2f (order not preserved)", i, dur, expectedDur)
		}
	}
	for _, rec := range tr.records {
		if !rec.HasRef {
			t.Fatalf("request %q missing speaker_ref_b64 (should have preset ref)", rec.Input)
		}
	}
}

func TestSynthesizeParallelRespectsBatchSize(t *testing.T) {
	srv, tr := newConcurrencyTrackerServer(t, 60*time.Millisecond)
	defer srv.Close()
	client := tts.New(srv.URL, "", "test-model", "default", "wav", 1.0, false)
	client.SpeakerRef = []byte("preset")

	chunks := make([]string, 6)
	for i := range chunks {
		chunks[i] = strings.Repeat("word ", 5) + "chunk " + string(rune('0'+i))
	}

	batchSize := 2
	start := time.Now()
	results, err := synthesizeParallel(context.Background(), client, chunks, 150, "wav", batchSize, len(chunks), 0, func(string, ...any) {})
	if err != nil {
		t.Fatalf("synthesizeParallel: %v", err)
	}
	elapsed := time.Since(start)
	if len(results) != len(chunks) {
		t.Fatalf("len %d", len(results))
	}
	if max := atomic.LoadInt32(&tr.maxActive); max > int32(batchSize) {
		t.Fatalf("max concurrency %d exceeds batchSize %d", max, batchSize)
	}
	if elapsed > 500*time.Millisecond {
		t.Fatalf("took too long (%v) – parallelism not working", elapsed)
	}
	if atomic.LoadInt32(&tr.maxActive) < 2 {
		t.Fatalf("max concurrency %d, expected >=2 for batchSize %d", atomic.LoadInt32(&tr.maxActive), batchSize)
	}
}

func TestSynthesizeParallelBatchSizeOneIsSequential(t *testing.T) {
	srv, tr := newConcurrencyTrackerServer(t, 30*time.Millisecond)
	defer srv.Close()
	client := tts.New(srv.URL, "", "test-model", "default", "wav", 1.0, false)
	client.SpeakerRef = []byte("preset")
	chunks := []string{"a hello world one", "b hello world two", "c hello world three"}
	results, err := synthesizeParallel(context.Background(), client, chunks, 150, "wav", 1, len(chunks), 0, func(string, ...any) {})
	if err != nil {
		t.Fatalf("%v", err)
	}
	if len(results) != 3 {
		t.Fatalf("len %d", len(results))
	}
	if max := atomic.LoadInt32(&tr.maxActive); max != 1 {
		t.Fatalf("batchSize 1 should have max concurrency 1, got %d", max)
	}
}

func TestRenderAudioSelfCloneIsolation(t *testing.T) {
	srv, tr := newConcurrencyTrackerServer(t, 40*time.Millisecond)
	defer srv.Close()

	cfg := config.Default()
	cfg.LLM.BaseURL = "http://x/v1"
	cfg.LLM.Model = "m"
	cfg.Critic.LLM.BaseURL = "http://x/v1"
	cfg.Critic.LLM.Model = "m"
	cfg.TTS.BaseURL = srv.URL
	cfg.TTS.Model = "test-tts"
	cfg.TTS.BatchSize = 4
	cfg.TTS.MaxChars = 500
	cfg.TTS.SpeakerRef = ""
	cfg.Pipeline.TargetMinutes = 17
	cfg.Pipeline.WordsPerMinute = 150

	segText := strings.Repeat("This is a sentence about testing. ", 30)
	segText2 := strings.Repeat("Another segment with more content here. ", 30)
	script := &pipeline.Script{
		Title: "Test",
		Segments: []pipeline.Segment{
			{Kind: "intro", Title: "Intro", Text: segText},
			{Kind: "body", Title: "Body", Text: segText2},
		},
	}

	dir := t.TempDir()
	ctx := context.Background()
	_, _, nparts, _, err := renderAudio(ctx, cfg, script, dir, func(string, ...any) {}, false)
	if err != nil {
		t.Fatalf("renderAudio: %v", err)
	}
	if nparts < 3 {
		t.Fatalf("expected >=3 parts, got %d", nparts)
	}
	if len(tr.records) != nparts {
		t.Fatalf("server saw %d requests, expected %d", len(tr.records), nparts)
	}
	foundFirstWithoutRef := false
	var firstEnd time.Time
	for _, rec := range tr.records {
		if !rec.HasRef {
			if foundFirstWithoutRef {
				t.Fatalf("more than one request without ref")
			}
			foundFirstWithoutRef = true
			firstEnd = rec.EndTime
		}
	}
	if !foundFirstWithoutRef {
		t.Fatalf("no request without ref — first chunk should be isolated without ref")
	}
	for _, rec := range tr.records {
		if rec.EndTime.Equal(firstEnd) {
			continue
		}
		if !rec.HasRef {
			t.Fatalf("request %q missing ref after isolation", rec.Input)
		}
	}
	for _, rec := range tr.records {
		if rec.EndTime.Equal(firstEnd) {
			continue
		}
		if rec.StartTime.Before(firstEnd) {
			t.Fatalf("isolation violated: parallel request started %v before first finished %v", rec.StartTime, firstEnd)
		}
	}
}

func TestRenderAudioWithSpeakerRefAllHaveRefAndParallel(t *testing.T) {
	srv, tr := newConcurrencyTrackerServer(t, 40*time.Millisecond)
	defer srv.Close()

	cfg := config.Default()
	cfg.LLM.BaseURL = "http://x/v1"
	cfg.LLM.Model = "m"
	cfg.Critic.LLM.BaseURL = "http://x/v1"
	cfg.Critic.LLM.Model = "m"
	cfg.TTS.BaseURL = srv.URL
	cfg.TTS.Model = "test-tts"
	cfg.TTS.BatchSize = 3
	cfg.TTS.MaxChars = 500
	cfg.Pipeline.TargetMinutes = 17
	cfg.Pipeline.WordsPerMinute = 150

	refPath := t.TempDir() + "/ref.wav"
	if err := os.WriteFile(refPath, []byte("fake-ref"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg.TTS.SpeakerRef = refPath
	cfg.TTS.SpeakerRefText = "hello reference"

	segText := strings.Repeat("This is a sentence about testing. ", 30)
	segText2 := strings.Repeat("Another segment with more content here. ", 30)
	script := &pipeline.Script{
		Title: "Test",
		Segments: []pipeline.Segment{
			{Kind: "intro", Title: "Intro", Text: segText},
			{Kind: "body", Title: "Body", Text: segText2},
		},
	}
	dir := t.TempDir()
	_, _, nparts, _, err := renderAudio(context.Background(), cfg, script, dir, func(string, ...any) {}, false)
	if err != nil {
		t.Fatalf("renderAudio: %v", err)
	}
	if nparts < 3 {
		t.Fatalf("expected >=3 parts, got %d", nparts)
	}
	if len(tr.records) != nparts {
		t.Fatalf("server saw %d, want %d", len(tr.records), nparts)
	}
	for _, rec := range tr.records {
		if !rec.HasRef {
			t.Fatalf("request %q missing ref when speaker_ref configured", rec.Input)
		}
	}
	if atomic.LoadInt32(&tr.maxActive) <= 1 && nparts > 2 {
		t.Fatalf("expected parallelism with preset ref, maxActive=%d", atomic.LoadInt32(&tr.maxActive))
	}
}

func TestSynthesizeParallelErrorPropagation(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var payload map[string]any
		json.Unmarshal(body, &payload)
		input, _ := payload["input"].(string)
		if strings.Contains(input, "FAILME") {
			http.Error(w, "forced failure", 500)
			return
		}
		w.Header().Set("Content-Type", "audio/wav")
		w.Write(makeTestWAV(0.5, 24000))
	}))
	defer srv.Close()
	client := tts.New(srv.URL, "", "test-model", "default", "wav", 1.0, false)
	client.SpeakerRef = []byte("preset")
	chunks := []string{"hello world one", "this will FAILME", "hello world three"}
	_, err := synthesizeParallel(context.Background(), client, chunks, 150, "wav", 3, len(chunks), 0, func(string, ...any) {})
	if err == nil {
		t.Fatal("expected error when chunk fails")
	}
	if !strings.Contains(err.Error(), "chunk") {
		t.Fatalf("error should mention chunk, got %v", err)
	}
}

func TestSynthesizeParallelRespectsContextCancel(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(200 * time.Millisecond)
		w.Header().Set("Content-Type", "audio/wav")
		w.Write(makeTestWAV(0.5, 24000))
	}))
	defer srv.Close()
	client := tts.New(srv.URL, "", "test-model", "default", "wav", 1.0, false)
	client.SpeakerRef = []byte("preset")
	chunks := []string{"a b c d e", "f g h i j", "k l m n o", "p q r s t"}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err := synthesizeParallel(ctx, client, chunks, 150, "wav", 4, len(chunks), 0, func(string, ...any) {})
	if err == nil {
		t.Fatal("expected context cancellation error")
	}
}
