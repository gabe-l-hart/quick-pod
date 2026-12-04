// Package tts is the text-to-speech client. It talks to any OpenAI-compatible
// /v1/audio/speech endpoint (cloud OpenAI or local llama.cpp llama-server).
package tts

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"regexp"
	"strings"
	"time"
)

// Client is one TTS endpoint.
type Client struct {
	BaseURL string
	APIKey  string
	Model   string
	Voice   string
	Format  string
	Speed   float64
	HTTP    *http.Client
	// SpeakerRef is an optional reference clip (wav/mp3, <=30s) sent to the
	// server as speaker_ref_b64 so the voice is pinned to one clone for the
	// lifetime of this client. The voice-cloning variant of Qwen3-TTS has no
	// predefined voices, so without a reference every chunk is rendered with
	// a differently-seeded random speaker.
	SpeakerRef []byte
	// SpeakerRefText is the transcript of SpeakerRef, sent as speaker_ref_text
	// (some models, e.g. Qwen3-TTS, put it in the prompt for ICL mode; the
	// speaker embedding alone works either way).
	SpeakerRefText string
	// Verbose, when true, logs the JSON body of every Synthesize request
	// (the request body carries the "model" field but no Authorization header;
	// the speaker reference is masked).
	Verbose bool
}

// New constructs the client. verbose controls whether each Synthesize request
// body is written to the standard logger.
func New(baseURL, apiKey, model, voice, format string, speed float64, verbose bool) *Client {
	if format == "" {
		format = "wav"
	}
	if speed == 0 {
		speed = 1.0
	}
	return &Client{BaseURL: baseURL, APIKey: apiKey, Model: model, Voice: voice, Format: format, Speed: speed, HTTP: &http.Client{Timeout: 10 * time.Minute}, Verbose: verbose}
}

// NewWithTimeout is like New but allows overriding the HTTP client timeout.
// An empty timeout string leaves the default (10m). A duration string like "5m"
// is parsed; invalid values fall back to the default.
func NewWithTimeout(baseURL, apiKey, model, voice, format string, speed float64, timeout string, verbose bool) *Client {
	c := New(baseURL, apiKey, model, voice, format, speed, verbose)
	if timeout != "" {
		if d, err := time.ParseDuration(timeout); err == nil && d > 0 {
			c.HTTP = &http.Client{Timeout: d}
		}
	}
	return c
}

// Clone returns a shallow copy of the client with its SpeakerRef bytes
// duplicated, suitable for concurrent use. The underlying http.Client is
// shared (it is safe for concurrent use).
func (c *Client) Clone() *Client {
	nc := *c
	if len(c.SpeakerRef) > 0 {
		nc.SpeakerRef = append([]byte(nil), c.SpeakerRef...)
	}
	return &nc
}

// DefaultBatchSize is the default parallelism limit for concurrent TTS
// requests. It reflects the batch capacity of the TTS model itself; callers
// should not exceed it without risking server overload or degraded quality.
const DefaultBatchSize = 4

// Synthesize renders one chunk of text and returns the audio bytes.
func (c *Client) Synthesize(ctx context.Context, text string) ([]byte, error) {
	if c.BaseURL == "" {
		return nil, fmt.Errorf("tts: base_url is empty")
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return nil, fmt.Errorf("tts: empty text")
	}
	hadRef := len(c.SpeakerRef) > 0
	reqBody := map[string]any{
		"model":           c.Model,
		"input":           text,
		"voice":           c.Voice,
		"response_format": c.Format,
		"speed":           c.Speed,
	}
	if len(c.SpeakerRef) > 0 {
		reqBody["speaker_ref_b64"] = base64.StdEncoding.EncodeToString(c.SpeakerRef)
		if c.SpeakerRefText != "" {
			reqBody["speaker_ref_text"] = c.SpeakerRefText
		}
	}
	payload, err := json.Marshal(reqBody)
	if err != nil {
		return nil, err
	}
	if c.Verbose {
		log.Printf("tts request body: %s", redactedPayload(payload))
	}
	// base_url like "http://host/v1" → "/audio/speech"
	endpoint := strings.TrimRight(c.BaseURL, "/") + "/audio/speech"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, fmt.Errorf("tts: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if c.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.APIKey)
	}
	resp, err := c.httpClient().Do(req)
	if err != nil {
		return nil, fmt.Errorf("tts: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return nil, fmt.Errorf("tts: HTTP %d: %s", resp.StatusCode, truncate(string(raw), 300))
	}
	out, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("tts: read response: %w", err)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("tts: empty audio response")
	}
	// If no voice was pre-configured, pin the voice to the first successful
	// render. Subsequent chunks then clone that voice instead of getting a
	// differently-seeded random speaker each time.
	if !hadRef {
		c.SpeakerRef = append([]byte(nil), out...)
		c.SpeakerRefText = text
	}
	return out, nil
}

func (c *Client) httpClient() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return &http.Client{Timeout: 10 * time.Minute}
}

// DefaultMaxChars is the fallback per-request input cap used when a caller
// passes 0. It is deliberately far below the 4096-character limit of the
// cloud OpenAI API. The local Qwen3-TTS model served by llama.cpp silently
// caps the rendered audio at ~40 seconds (~800 chars of input): a request
// that exceeds that limit is truncated in the OUTPUT, not rejected. 500 chars
// keeps even a slow voice well under the ceiling.
const DefaultMaxChars = 500

// Chunks splits text into chunks that fit the TTS provider's input limit
// (default DefaultMaxChars chars), preferring sentence boundaries.
func Chunks(text string, maxChars int) []string {
	if maxChars <= 0 {
		maxChars = DefaultMaxChars
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return nil
	}
	if len(text) <= maxChars {
		return []string{text}
	}
	// split into sentences up to each terminal mark, keeping the terminator;
	// trailing text without a terminal mark is captured by the leftover tail
	// instead of being silently dropped.
	re := regexp.MustCompile(`[^.!?]+[.!?]+`)
	matches := re.FindAllStringIndex(text, -1)
	sentences := make([]string, 0, len(matches)+1)
	start := 0
	for _, m := range matches {
		if seg := strings.TrimSpace(text[start:m[1]]); seg != "" {
			sentences = append(sentences, seg)
		}
		start = m[1]
	}
	if start < len(text) {
		if seg := strings.TrimSpace(text[start:]); seg != "" {
			sentences = append(sentences, seg)
		}
	}
	if len(sentences) == 0 {
		sentences = []string{text}
	}
	var chunks []string
	var cur strings.Builder
	for _, sentence := range sentences {
		sentence = strings.TrimSpace(sentence)
		if sentence == "" {
			continue
		}
		// single sentence over the limit: hard-split
		for len(sentence) > maxChars {
			if cur.Len() > 0 {
				chunks = append(chunks, cur.String())
				cur.Reset()
			}
			chunks = append(chunks, sentence[:maxChars])
			sentence = strings.TrimSpace(sentence[maxChars:])
		}
		// join the sentence to the current chunk if it fits
		sep := 0
		if cur.Len() > 0 {
			sep = 1
			if cur.Len()+sep+len(sentence) > maxChars {
				chunks = append(chunks, cur.String())
				cur.Reset()
				sep = 0
			}
		}
		if sep == 1 {
			cur.WriteByte(' ')
		}
		cur.WriteString(sentence)
	}
	if cur.Len() > 0 {
		chunks = append(chunks, cur.String())
	}
	return chunks
}

// redactedPayload masks the speaker reference (base64) in a request body so
// logs stay readable.
func redactedPayload(payload []byte) string {
	var m map[string]any
	if err := json.Unmarshal(payload, &m); err != nil {
		return "<unparseable request body>"
	}
	if ref, ok := m["speaker_ref_b64"]; ok {
		if s, ok := ref.(string); ok {
			m["speaker_ref_b64"] = fmt.Sprintf("<%d bytes base64>", len(s)*3/4)
		} else {
			m["speaker_ref_b64"] = "<reference>"
		}
	}
	out, err := json.Marshal(m)
	if err != nil {
		return "<unparseable request body>"
	}
	return string(out)
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
