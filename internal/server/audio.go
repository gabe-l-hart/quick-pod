package server

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// handleAudio serves the episode's audio file with full HTTP Range support.
// It is the primary playback endpoint – browsers use it directly in
// <audio src="/api/episodes/{id}/audio"> and benefit from seek, preload,
// and native controls.
//
// Range semantics (bytes=..., If-Range, If-Modified-Since) are delegated to
// http.ServeContent, which handles 206 Partial Content, 416, ETag, etc.
// Content-Type is derived from the stored format (wav → audio/wav, mp3 →
// audio/mpeg, …).
func (s *Server) handleAudio(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	dir, err := findEpisodeDir(s.outDir, id)
	if err != nil {
		writeErrorf(w, 404, "episode %q not found", id)
		return
	}
	audioPath, format := audioFileForEpisode(dir)
	if audioPath == "" {
		writeErrorf(w, 404, "audio not found for episode %q (not yet rendered?)", id)
		return
	}
	f, err := os.Open(audioPath)
	if err != nil {
		writeErrorf(w, 500, "open audio: %v", err)
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		writeErrorf(w, 500, "stat audio: %v", err)
		return
	}
	// Set headers for streaming-friendly playback.
	ct := contentTypeForFormat(format)
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Accept-Ranges", "bytes")
	w.Header().Set("Cache-Control", "public, max-age=3600")
	// Optional: hint filename for download.
	w.Header().Set("Content-Disposition", fmt.Sprintf(`inline; filename="%s.%s"`, id, format))

	// http.ServeContent handles Range, If-Modified-Since, HEAD, etc.
	http.ServeContent(w, r, filepath.Base(audioPath), st.ModTime(), f)
}

// handleAudioStream is a chunked-transfer streaming variant.
//
// Unlike handleAudio (which uses Range), this endpoint streams the file
// sequentially with Transfer-Encoding: chunked. It is useful for:
//   - clients that want progressive playback without Range (e.g. curl | mpv)
//   - demonstrating true streaming semantics
//   - future live-generation where the file is still being written
//
// Query params:
//   ?chunk_size=8192  – bytes per write (default 32 KiB)
//   ?delay_ms=0       – artificial delay between chunks for demo (default 0)
//
// The response is `audio/wav` (or the stored format) with
// `Cache-Control: no-cache` and flushed per chunk so the player can start
// before the whole file is transferred.
func (s *Server) handleAudioStream(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	dir, err := findEpisodeDir(s.outDir, id)
	if err != nil {
		writeErrorf(w, 404, "episode %q not found", id)
		return
	}
	audioPath, format := audioFileForEpisode(dir)
	if audioPath == "" {
		writeErrorf(w, 404, "audio not found for episode %q", id)
		return
	}
	chunkSize := 32 * 1024
	if v := r.URL.Query().Get("chunk_size"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 && n <= 1<<20 {
			chunkSize = n
		}
	}
	delayMs := 0
	if v := r.URL.Query().Get("delay_ms"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 && n <= 5000 {
			delayMs = n
		}
	}

	f, err := os.Open(audioPath)
	if err != nil {
		writeErrorf(w, 500, "open audio: %v", err)
		return
	}
	defer f.Close()
	st, _ := f.Stat()

	ct := contentTypeForFormat(format)
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Accept-Ranges", "none")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Transfer-Encoding", "chunked")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`inline; filename="%s.%s"`, id, format))
	if st != nil {
		w.Header().Set("X-Content-Duration", fmt.Sprintf("%.2f", audioDurationHint(dir, format)))
		w.Header().Set("X-Original-Size", strconv.FormatInt(st.Size(), 10))
	}

	flusher, canFlush := w.(http.Flusher)

	// If client aborts, stop streaming.
	ctx := r.Context()
	buf := make([]byte, chunkSize)
	for {
		select {
		case <-ctx.Done():
			return
		default:
		}
		n, err := io.ReadFull(f, buf)
		if err != nil {
			if err == io.ErrUnexpectedEOF || err == io.EOF {
				if n > 0 {
					if _, werr := w.Write(buf[:n]); werr != nil {
						return
					}
					if canFlush {
						flusher.Flush()
					}
				}
			}
			break
		}
		if _, werr := w.Write(buf[:n]); werr != nil {
			return
		}
		if canFlush {
			flusher.Flush()
		}
		if delayMs > 0 {
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Duration(delayMs) * time.Millisecond):
			}
		}
	}
}

// audioDurationHint reads duration from meta.json if available.
func audioDurationHint(dir, format string) float64 {
	meta, err := loadEpisodeMeta(dir)
	if err != nil {
		return 0
	}
	if audio, ok := meta["audio"].(map[string]any); ok {
		if sec, ok := audio["seconds"].(float64); ok {
			return sec
		}
	}
	if v, ok := meta["duration_seconds"].(float64); ok {
		return v
	}
	_ = format
	return 0
}

// For non-WAV formats, we reuse the same streaming path; the client will
// handle codec. For live generation, we could stream the WAV being written
// via inotify – not yet implemented, but the chunked endpoint is ready for it.
var _ = strings.Contains
