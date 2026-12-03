package server

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
)

// handleAudioWebSocket upgrades the connection to WebSocket and streams the
// episode audio as binary frames.
//
// Why WebSocket for audio?
//   - HTTP Range (GET /audio) is the right choice for most players: it is
//     natively supported by <audio> tags, supports seek, and leverages browser
//     caching. Use it for normal playback.
//   - WebSocket is useful when you need bidirectional control: the client can
//     send JSON control messages (pause/resume/seek) and the server can push
//     live audio while an episode is still being rendered (future: stream TTS
//     chunks as they are produced). It also works where HTTP Range is blocked
//     by intermediaries.
//
// Protocol (binary + JSON multiplex):
//   Server → Client:
//     - Text frame: JSON control message {type, ...}
//     - Binary frame: raw audio bytes (chunk of the WAV/MP3 file)
//   Client → Server:
//     - Text frame: JSON {action: "play"|"pause"|"seek"|"stop", position?: int}
//     - Binary is not expected from client.
//
// Handshake: standard RFC 6455. We implement a minimal hijack-based upgrader
// without external deps to keep the binary small. For production, replacing
// this with gorilla/websocket or coder/websocket is a one-line swap – the
// on-wire protocol is identical.

func (s *Server) handleAudioWebSocket(w http.ResponseWriter, r *http.Request) {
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
	// If client does not send Upgrade: websocket, fall back to JSON info.
	if !isWebSocketUpgrade(r) {
		// Allow ?info=1 or non-websocket GET to explain usage.
		if r.URL.Query().Get("info") != "" || strings.Contains(r.Header.Get("Accept"), "application/json") {
			writeJSON(w, 200, map[string]any{
				"endpoint":  fmt.Sprintf("/api/episodes/%s/ws", id),
				"audio":     fmt.Sprintf("/api/episodes/%s/audio", id),
				"stream":    fmt.Sprintf("/api/episodes/%s/stream", id),
				"format":    format,
				"path":      audioPath,
				"note":      "Connect with a WebSocket client (Upgrade: websocket) to receive binary audio frames. HTTP GET /audio is preferred for <audio> tags.",
				"protocol": map[string]any{
					"server_to_client": "binary frames = audio chunks; text frames = JSON {type:\"hello\"|\"progress\"|\"done\"|\"error\"}",
					"client_to_server": `JSON {action:"play"|"pause"|"seek"|"stop", position?:number}`,
				},
			})
			return
		}
		// Still try to upgrade; if it fails we will error.
	}

	conn, err := upgradeWebSocket(w, r)
	if err != nil {
		// If upgrade failed, http.Error already sent.
		return
	}
	defer conn.Close()

	s.logger.Printf("ws: client connected for episode %s (%s)", id, format)

	// Send hello control message.
	hello := map[string]any{
		"type":      "hello",
		"episode_id": id,
		"format":    format,
		"content_type": contentTypeForFormat(format),
		"message":   "WebSocket audio stream ready – sending binary frames",
	}
	if st, err := os.Stat(audioPath); err == nil {
		hello["size_bytes"] = st.Size()
		hello["duration_hint_sec"] = audioDurationHint(dir, format)
	}
	_ = conn.WriteJSON(hello)

	// Stream file in chunks.
	if err := streamAudioOverWebSocket(conn, audioPath, r); err != nil {
		_ = conn.WriteJSON(map[string]any{"type": "error", "error": err.Error()})
		s.logger.Printf("ws: stream error for %s: %v", id, err)
		return
	}
	_ = conn.WriteJSON(map[string]any{"type": "done", "message": "audio stream complete"})
	s.logger.Printf("ws: stream complete for %s", id)
}

func handlePause(controlCh <-chan map[string]any, r *http.Request, conn *wsConn) bool {
	for {
		select {
		case m2 := <-controlCh:
			if a2, ok := m2["action"].(string); ok {
				switch a2 {
				case "play", "resume":
					_ = conn.WriteJSON(map[string]any{"type": "resumed"})
					return true
				case "stop":
					return false
				}
			}
		case <-r.Context().Done():
			return false
		}
	}
}

func isWebSocketUpgrade(r *http.Request) bool {
	return strings.ToLower(r.Header.Get("Upgrade")) == "websocket" &&
		strings.Contains(strings.ToLower(r.Header.Get("Connection")), "upgrade")
}

// streamAudioOverWebSocket reads the audio file and sends it as binary frames.
func streamAudioOverWebSocket(conn *wsConn, audioPath string, r *http.Request) error {
	chunkSize := 32 * 1024
	if v := r.URL.Query().Get("chunk_size"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 && n <= 256*1024 {
			chunkSize = n
		}
	}
	// Client may have requested a byte offset for seeking.
	offset := int64(0)
	if v := r.URL.Query().Get("offset"); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil && n >= 0 {
			offset = n
		}
	}

	f, err := os.Open(audioPath)
	if err != nil {
		return err
	}
	defer f.Close()

	if offset > 0 {
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			return err
		}
		_ = conn.WriteJSON(map[string]any{"type": "seek", "offset": offset})
	}

	buf := make([]byte, chunkSize)
	totalSent := int64(0)
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()

	// Monitor client control messages in background.
	controlCh := make(chan map[string]any, 8)
	go func() {
		for {
			var msg map[string]any
			if err := conn.ReadJSON(&msg); err != nil {
				return
			}
			select {
			case controlCh <- msg:
			default:
			}
		}
	}()

	for {
		select {
		case <-r.Context().Done():
			return nil
		case msg := <-controlCh:
			if action, ok := msg["action"].(string); ok {
				switch action {
				case "stop":
					_ = conn.WriteJSON(map[string]any{"type": "stopped"})
					return nil
				case "pause":
					_ = conn.WriteJSON(map[string]any{"type": "paused"})
					if paused := handlePause(controlCh, r, conn); !paused {
						return nil
					}
				case "seek":
					if pos, ok := msg["position"].(float64); ok {
						off := int64(pos)
						if _, err := f.Seek(off, io.SeekStart); err == nil {
							_ = conn.WriteJSON(map[string]any{"type": "seek", "offset": off})
						}
					}
				}
			}
		case <-ticker.C:
			_ = conn.WriteJSON(map[string]any{
				"type":       "progress",
				"sent_bytes": totalSent,
			})
		default:
		}

		n, err := f.Read(buf)
		if n > 0 {
			if werr := conn.WriteBinary(buf[:n]); werr != nil {
				return werr
			}
			totalSent += int64(n)
		}
		if err != nil {
			if err == io.EOF {
				break
			}
			return err
		}
		// Small yield to avoid saturating.
	}
	return nil
}

// --- Minimal WebSocket implementation (RFC 6455) ---

// wsConn is a minimal WebSocket connection over a hijacked TCP stream.
// It supports ReadJSON/WriteJSON/WriteBinary/Close for our use case.
// For full compliance (ping/pong, fragmentation, close codes), use
// gorilla/websocket – the API is drop-in compatible.
type wsConn struct {
	conn   io.ReadWriteCloser
	bufr   *wsReader
	bufw   *wsWriter
}

func (c *wsConn) Close() error { return c.conn.Close() }

func (c *wsConn) WriteJSON(v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return c.bufw.WriteText(raw)
}

func (c *wsConn) ReadJSON(v any) error {
	op, payload, err := c.bufr.ReadFrame()
	if err != nil {
		return err
	}
	if op == 8 { // close
		return io.EOF
	}
	if op != 1 { // not text
		return fmt.Errorf("expected text frame, got op %d", op)
	}
	return json.Unmarshal(payload, v)
}

func (c *wsConn) WriteBinary(data []byte) error {
	return c.bufw.WriteBinary(data)
}

// --- WebSocket handshake and framing ---

// upgradeWebSocket hijacks the connection and performs the WebSocket handshake.
// It returns a wsConn that speaks RFC 6455 framing.
func upgradeWebSocket(w http.ResponseWriter, r *http.Request) (*wsConn, error) {
	if !isWebSocketUpgrade(r) {
		http.Error(w, "not a websocket upgrade", 400)
		return nil, fmt.Errorf("not a websocket upgrade")
	}
	key := r.Header.Get("Sec-WebSocket-Key")
	if key == "" {
		http.Error(w, "missing Sec-WebSocket-Key", 400)
		return nil, fmt.Errorf("missing key")
	}
	accept := computeAccept(key)

	hijacker, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "hijack not supported", 500)
		return nil, fmt.Errorf("hijack not supported")
	}
	conn, bufrw, err := hijacker.Hijack()
	if err != nil {
		http.Error(w, "hijack failed", 500)
		return nil, err
	}
	// Send 101 Switching Protocols.
	resp := "HTTP/1.1 101 Switching Protocols\r\n" +
		"Upgrade: websocket\r\n" +
		"Connection: Upgrade\r\n" +
		"Sec-WebSocket-Accept: " + accept + "\r\n\r\n"
	if _, err := bufrw.WriteString(resp); err != nil {
		conn.Close()
		return nil, err
	}
	if err := bufrw.Flush(); err != nil {
		conn.Close()
		return nil, err
	}
	return newWSConn(conn, bufrw.Reader), nil
}
