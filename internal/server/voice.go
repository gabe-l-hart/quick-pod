package server

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/gabe-l-hart/podcasts/internal/audio"
	"github.com/gabe-l-hart/podcasts/internal/config"
	"github.com/gabe-l-hart/podcasts/internal/tts"
)

const (
	maxVoiceBytes   = 10 << 20 // 10 MB
	maxVoiceSeconds = 30.0
)

// voiceTempDir returns the directory for temporary voice uploads.
func (s *Server) voiceTempDir() string {
	dir := filepath.Join(s.outDir, ".voice-uploads")
	_ = os.MkdirAll(dir, 0o755)
	return dir
}

// validateVoiceData checks that data is within limits.
func validateVoiceData(data []byte) error {
	if len(data) == 0 {
		return fmt.Errorf("voice sample is empty")
	}
	if len(data) > maxVoiceBytes {
		return fmt.Errorf("voice sample too large: %d bytes (max %d)", len(data), maxVoiceBytes)
	}
	if len(data) >= 12 && string(data[0:4]) == "RIFF" && string(data[8:12]) == "WAVE" {
		if _, err := audio.ParseWAV(data); err != nil {
			return fmt.Errorf("invalid WAV: %w", err)
		}
		if dur, err := audio.Duration(data); err == nil && dur > maxVoiceSeconds {
			return fmt.Errorf("voice sample too long: %.1fs (max %.0fs)", dur, maxVoiceSeconds)
		}
	}
	return nil
}

// saveVoiceSample writes data to a temp file for jobID and returns the path.
func (s *Server) saveVoiceSample(jobID string, data []byte, ext string) (string, error) {
	if err := validateVoiceData(data); err != nil {
		return "", err
	}
	if ext == "" {
		if len(data) >= 12 && string(data[0:4]) == "RIFF" {
			ext = ".wav"
		} else if len(data) >= 3 && string(data[0:3]) == "ID3" {
			ext = ".mp3"
		} else {
			ext = ".wav"
		}
	}
	if !strings.HasPrefix(ext, ".") {
		ext = "." + ext
	}
	dir := s.voiceTempDir()
	path := filepath.Join(dir, jobID+ext)
	if err := os.WriteFile(path, data, 0o644); err != nil {
		return "", fmt.Errorf("write voice sample: %w", err)
	}
	return path, nil
}

// cleanupVoiceSample removes the temp voice file if it exists.
func (s *Server) cleanupVoiceSample(path string) {
	if path == "" {
		return
	}
	if strings.Contains(path, ".voice-uploads") || strings.Contains(path, os.TempDir()) {
		_ = os.Remove(path)
	}
}

func newTTSClientForPreview(cfg *config.Config, voiceData []byte, voiceText string) *tts.Client {
	c := tts.New(cfg.TTS.BaseURL, cfg.TTS.APIKey, cfg.TTS.Model, cfg.TTS.Voice, cfg.TTS.Format, cfg.TTS.Speed, false)
	if len(voiceData) > 0 {
		c.SpeakerRef = voiceData
		c.SpeakerRefText = voiceText
	} else if cfg.TTS.SpeakerRef != "" {
		if b, err := os.ReadFile(cfg.TTS.SpeakerRef); err == nil {
			c.SpeakerRef = b
			c.SpeakerRefText = cfg.TTS.SpeakerRefText
		}
	}
	return c
}

// handleVoicePreview handles POST /api/voice/preview
func (s *Server) handleVoicePreview(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, 405, "method not allowed")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxVoiceBytes+4096)
	var voiceData []byte
	var voiceText string
	var previewText string

	contentType := r.Header.Get("Content-Type")
	if strings.HasPrefix(contentType, "multipart/form-data") {
		if err := r.ParseMultipartForm(maxVoiceBytes); err != nil {
			writeErrorf(w, 400, "parse form: %v", err)
			return
		}
		if file, header, err := r.FormFile("voice_sample"); err == nil {
			defer file.Close()
			if header.Size > maxVoiceBytes {
				writeErrorf(w, 400, "voice sample too large: %d bytes", header.Size)
				return
			}
			data, err := io.ReadAll(io.LimitReader(file, maxVoiceBytes+1))
			if err != nil {
				writeErrorf(w, 400, "read voice sample: %v", err)
				return
			}
			if len(data) > maxVoiceBytes {
				writeErrorf(w, 400, "voice sample too large")
				return
			}
			voiceData = data
		} else if file, _, err := r.FormFile("voice_sample_file"); err == nil {
			defer file.Close()
			data, err := io.ReadAll(io.LimitReader(file, maxVoiceBytes+1))
			if err != nil {
				writeErrorf(w, 400, "read voice sample: %v", err)
				return
			}
			voiceData = data
		}
		if len(voiceData) == 0 {
			if b64 := r.FormValue("voice_sample_b64"); b64 != "" {
				if decoded, err := base64.StdEncoding.DecodeString(b64); err == nil {
					voiceData = decoded
				} else if decoded2, err2 := base64.URLEncoding.DecodeString(b64); err2 == nil {
					voiceData = decoded2
				} else {
					writeErrorf(w, 400, "invalid base64: %v", err)
					return
				}
			} else if b64 := r.FormValue("speaker_ref_b64"); b64 != "" {
				if decoded, err := base64.StdEncoding.DecodeString(b64); err == nil {
					voiceData = decoded
				}
			}
		}
		voiceText = r.FormValue("voice_sample_text")
		if voiceText == "" {
			voiceText = r.FormValue("speaker_ref_text")
		}
		previewText = r.FormValue("text")
		if previewText == "" {
			previewText = r.FormValue("preview_text")
		}
	} else {
		var req struct {
			VoiceSampleB64  string `json:"voice_sample_b64"`
			SpeakerRefB64   string `json:"speaker_ref_b64"`
			VoiceSampleText string `json:"voice_sample_text"`
			SpeakerRefText  string `json:"speaker_ref_text"`
			Text            string `json:"text"`
			PreviewText     string `json:"preview_text"`
		}
		limited := io.LimitReader(r.Body, maxVoiceBytes+4096)
		if err := json.NewDecoder(limited).Decode(&req); err != nil {
			writeErrorf(w, 400, "invalid JSON: %v", err)
			return
		}
		b64 := req.VoiceSampleB64
		if b64 == "" {
			b64 = req.SpeakerRefB64
		}
		if b64 != "" {
			if decoded, err := base64.StdEncoding.DecodeString(b64); err == nil {
				voiceData = decoded
			} else if decoded2, err2 := base64.URLEncoding.DecodeString(b64); err2 == nil {
				voiceData = decoded2
			} else {
				writeErrorf(w, 400, "invalid base64: %v", err)
				return
			}
		}
		voiceText = req.VoiceSampleText
		if voiceText == "" {
			voiceText = req.SpeakerRefText
		}
		previewText = req.Text
		if previewText == "" {
			previewText = req.PreviewText
		}
	}

	if len(voiceData) == 0 {
		writeError(w, 400, "voice_sample is required (WAV file or base64)")
		return
	}
	if err := validateVoiceData(voiceData); err != nil {
		writeErrorf(w, 400, "voice sample invalid: %v", err)
		return
	}
	if previewText == "" {
		previewText = "Hello, this is a preview of your cloned voice. Quick-pod will use this voice for the entire episode."
	}
	if len(previewText) > 2000 {
		previewText = previewText[:2000]
	}
	if s.cfg.TTS.BaseURL == "" {
		writeError(w, 400, "TTS not configured (tts.base_url is empty)")
		return
	}
	ttsClient := newTTSClientForPreview(s.cfg, voiceData, voiceText)
	ctx := r.Context()
	audioBytes, err := ttsClient.Synthesize(ctx, previewText)
	if err != nil {
		writeErrorf(w, 502, "TTS preview failed: %v", err)
		return
	}
	format := s.cfg.TTS.Format
	if format == "" {
		format = "wav"
	}
	ct := contentTypeForFormat(format)
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Content-Length", fmt.Sprintf("%d", len(audioBytes)))
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(200)
	_, _ = w.Write(audioBytes)
}

// handleGetEpisodeVoice serves the voice sample used for an episode, if any.
func (s *Server) handleGetEpisodeVoice(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	dir, err := findEpisodeDir(s.outDir, id)
	if err != nil {
		writeErrorf(w, 404, "episode %q not found", id)
		return
	}
	candidates := []string{
		filepath.Join(dir, "voice-sample.wav"),
		filepath.Join(dir, "voice.wav"),
		filepath.Join(dir, "voice-reference.wav"),
	}
	var voicePath string
	var format string
	for _, c := range candidates {
		if _, err := os.Stat(c); err == nil {
			voicePath = c
			format = strings.TrimPrefix(filepath.Ext(c), ".")
			break
		}
	}
	if voicePath == "" {
		if meta, err := loadEpisodeMeta(dir); err == nil {
			if audioMeta, ok := meta["audio"].(map[string]any); ok {
				if ref, ok := audioMeta["speaker_ref"].(string); ok && ref != "" {
					if _, err := os.Stat(ref); err == nil {
						voicePath = ref
						format = strings.TrimPrefix(filepath.Ext(ref), ".")
					} else {
						candidate := filepath.Join(dir, filepath.Base(ref))
						if _, err := os.Stat(candidate); err == nil {
							voicePath = candidate
							format = strings.TrimPrefix(filepath.Ext(candidate), ".")
						}
					}
				}
			}
		}
	}
	if voicePath == "" {
		writeErrorf(w, 404, "voice sample not found for episode %q (episode was created without a custom voice)", id)
		return
	}
	f, err := os.Open(voicePath)
	if err != nil {
		writeErrorf(w, 500, "open voice sample: %v", err)
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		writeErrorf(w, 500, "stat voice sample: %v", err)
		return
	}
	ct := contentTypeForFormat(format)
	if ct == "application/octet-stream" {
		ct = "audio/wav"
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Accept-Ranges", "bytes")
	w.Header().Set("Cache-Control", "public, max-age=3600")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`inline; filename="%s-voice.%s"`, id, format))
	http.ServeContent(w, r, filepath.Base(voicePath), st.ModTime(), f)
}
