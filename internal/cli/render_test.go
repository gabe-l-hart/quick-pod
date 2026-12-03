package cli

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gabe-l-hart/podcasts/internal/audio"
	"github.com/gabe-l-hart/podcasts/internal/tts"
)

// makeTestWAV builds a valid, silent 16-bit mono WAV of durationSec seconds.
func makeTestWAV(durationSec float64, sampleRate uint32) []byte {
	dataLen := int(durationSec*float64(sampleRate)) * 2
	var buf bytes.Buffer
	buf.WriteString("RIFF")
	binary.Write(&buf, binary.LittleEndian, uint32(36+dataLen))
	buf.WriteString("WAVE")
	buf.WriteString("fmt ")
	binary.Write(&buf, binary.LittleEndian, uint32(16))
	binary.Write(&buf, binary.LittleEndian, uint16(1))
	binary.Write(&buf, binary.LittleEndian, uint16(1))
	binary.Write(&buf, binary.LittleEndian, sampleRate)
	binary.Write(&buf, binary.LittleEndian, sampleRate*2)
	binary.Write(&buf, binary.LittleEndian, uint16(2))
	binary.Write(&buf, binary.LittleEndian, uint16(16))
	buf.WriteString("data")
	binary.Write(&buf, binary.LittleEndian, uint32(dataLen))
	buf.Write(make([]byte, dataLen))
	return buf.Bytes()
}

// newTruncCapServer emulates the local Qwen3-TTS endpoint: it renders audio
// at ~150 wpm but caps each request at maxAudioSec regardless of input size,
// which is what the real model does past ~800 characters. The returned server
// records the bodies it was sent.
func newTruncCapServer(t *testing.T, maxAudioSec float64) (*httptest.Server, *[]map[string]any) {
	t.Helper()
	var bodies []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var payload map[string]any
		json.Unmarshal(body, &payload)
		bodies = append(bodies, payload)
		words := len(strings.Fields(payload["input"].(string)))
		dur := float64(words) / 150 * 60
		if dur > maxAudioSec {
			dur = maxAudioSec
		}
		w.Header().Set("Content-Type", "audio/wav")
		w.Write(makeTestWAV(dur, 24000))
	}))
	return srv, &bodies
}

// newCaptureServer returns a minimal mock endpoint and records the request bodies.
func newCaptureServer(t *testing.T) (*httptest.Server, *[]map[string]any) {
	t.Helper()
	var bodies []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var payload map[string]any
		json.Unmarshal(body, &payload)
		bodies = append(bodies, payload)
		w.Header().Set("Content-Type", "audio/wav")
		w.Write(makeTestWAV(1.0, 24000))
	}))
	return srv, &bodies
}

func TestSynthSendsSpeakerReference(t *testing.T) {
	srv, bodies := newCaptureServer(t)
	defer srv.Close()
	client := tts.New(srv.URL, "", "test-model", "default", "wav", 1.0, false)
	client.SpeakerRef = []byte("fake-wav-bytes")
	client.SpeakerRefText = "the transcript"
	if _, err := client.Synthesize(context.Background(), "Hello world."); err != nil {
		t.Fatalf("Synthesize: %v", err)
	}
	if len(*bodies) != 1 {
		t.Fatalf("expected 1 request, got %d", len(*bodies))
	}
	payload := (*bodies)[0]
	ref, _ := payload["speaker_ref_b64"].(string)
	if ref == "" {
		t.Fatal("request missing speaker_ref_b64")
	}
	decoded, err := base64.StdEncoding.DecodeString(ref)
	if err != nil {
		t.Fatal(err)
	}
	if string(decoded) != "fake-wav-bytes" {
		t.Fatalf("speaker_ref_b64 decodes to %q", decoded)
	}
	if payload["speaker_ref_text"] != "the transcript" {
		t.Fatalf("speaker_ref_text = %v", payload["speaker_ref_text"])
	}
}

func TestSynthOmitsSpeakerReferenceWhenUnset(t *testing.T) {
	srv, bodies := newCaptureServer(t)
	defer srv.Close()
	client := tts.New(srv.URL, "", "test-model", "default", "wav", 1.0, false)
	if _, err := client.Synthesize(context.Background(), "Hello world."); err != nil {
		t.Fatalf("Synthesize: %v", err)
	}
	if _, ok := (*bodies)[0]["speaker_ref_b64"]; ok {
		t.Fatal("request should not carry speaker_ref_b64 when no reference is set")
	}
	if _, ok := (*bodies)[0]["speaker_ref_text"]; ok {
		t.Fatal("request should not carry speaker_ref_text when no reference is set")
	}
}

func TestSynthVerifiedSplitsTruncatedChunk(t *testing.T) {
	srv, _ := newTruncCapServer(t, 40.96)
	defer srv.Close()
	client := tts.New(srv.URL, "", "test-model", "default", "wav", 1.0, false)
	text := strings.Repeat("The quick brown fox jumps over the lazy dog. ", 40)
	out, err := synthVerified(context.Background(), client, text, 150, "wav", 0, func(string, ...any) {})
	if err != nil {
		t.Fatalf("synthVerified: %v", err)
	}
	dur, err := audio.Duration(out)
	if err != nil {
		t.Fatal(err)
	}
	expected := float64(len(strings.Fields(text))) / 150 * 60
	if dur < expected*0.9 || dur > expected*1.1 {
		t.Fatalf("merged duration %.1fs, expected ~%.1fs", dur, expected)
	}
}

func TestSynthVerifiedPassesFullChunk(t *testing.T) {
	srv, _ := newTruncCapServer(t, 40.96)
	defer srv.Close()
	client := tts.New(srv.URL, "", "test-model", "default", "wav", 1.0, false)
	text := "The quick brown fox jumps over the lazy dog. " // single short chunk
	out, err := synthVerified(context.Background(), client, text, 150, "wav", 0, func(string, ...any) {})
	if err != nil {
		t.Fatalf("synthVerified: %v", err)
	}
	dur, err := audio.Duration(out)
	if err != nil {
		t.Fatal(err)
	}
	expected := float64(len(strings.Fields(text))) / 150 * 60
	if dur < expected*0.9 || dur > expected*1.1 {
		t.Fatalf("duration %.2fs, expected ~%.2f", dur, expected)
	}
}
