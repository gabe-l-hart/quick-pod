package server

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gabe-l-hart/podcasts/internal/cli"
	"github.com/gabe-l-hart/podcasts/internal/config"
	"github.com/gabe-l-hart/podcasts/internal/episode"
	"github.com/gabe-l-hart/podcasts/internal/home"
)

// Server is the REST backend.
type Server struct {
	cfg        *config.Config
	outDir     string
	configPath string
	mux        *http.ServeMux
	jobs       *JobManager
	logger     *log.Logger
	enableWeb  bool
}

// Options configures the server.
type Options struct {
	Config     *config.Config
	ConfigPath string // path to podcasts.yaml, for job workers to reload
	OutDir     string // overrides cfg.Paths.OutputDir
	Logger     *log.Logger
	EnableWeb  bool // force-enable embedded web UI (flag overrides config)
}

// New creates a Server. cfg must be validated.
func New(opts Options) (*Server, error) {
	if opts.Config == nil {
		return nil, fmt.Errorf("config is required")
	}
	outDir := opts.OutDir
	if outDir == "" {
		outDir = opts.Config.Paths.OutputDir
		if outDir == "" {
			outDir = home.OutputDir()
		}
	}
	outDir = home.ExpandPath(outDir)

	s := &Server{
		cfg:        opts.Config,
		outDir:     outDir,
		configPath: opts.ConfigPath,
		jobs:       NewJobManager(),
		logger:     opts.Logger,
		enableWeb:  opts.EnableWeb || opts.Config.Server.EnableWeb,
	}
	if s.logger == nil {
		s.logger = log.New(os.Stdout, "[server] ", log.LstdFlags)
	}
	s.mux = http.NewServeMux()
	s.routes()
	return s, nil
}

// Handler returns the HTTP handler (mux with middleware).
func (s *Server) Handler() http.Handler {
	return s.mux
}

// OutDir returns the episodes output directory.
func (s *Server) OutDir() string { return s.outDir }

// Jobs returns the job manager.
func (s *Server) Jobs() *JobManager { return s.jobs }

func (s *Server) routes() {
	// Health
	s.mux.HandleFunc("GET /health", s.handleHealth)
	s.mux.HandleFunc("GET /api/health", s.handleHealth)

	// Episodes
	s.mux.HandleFunc("POST /api/episodes", s.handleCreateEpisode)
	s.mux.HandleFunc("GET /api/episodes", s.handleListEpisodes)
	s.mux.HandleFunc("GET /api/episodes/{id}", s.handleGetEpisode)
	s.mux.HandleFunc("GET /api/episodes/{id}/meta", s.handleGetEpisodeMeta)
	s.mux.HandleFunc("GET /api/episodes/{id}/script", s.handleGetEpisodeScript)
	s.mux.HandleFunc("GET /api/episodes/{id}/research", s.handleGetEpisodeResearch)
	s.mux.HandleFunc("GET /api/episodes/{id}/critique", s.handleGetEpisodeCritique)
	s.mux.HandleFunc("GET /api/episodes/{id}/iterations", s.handleListIterations)
	s.mux.HandleFunc("GET /api/episodes/{id}/iterations/{n}", s.handleGetIteration)
	s.mux.HandleFunc("DELETE /api/episodes/{id}", s.handleDeleteEpisode)

	// Audio streaming (multiple endpoints for flexibility)
	// Primary: HTTP Range streaming (ideal for <audio> tags)
	s.mux.HandleFunc("GET /api/episodes/{id}/audio", s.handleAudio)
	// Chunked streaming variant
	s.mux.HandleFunc("GET /api/episodes/{id}/stream", s.handleAudioStream)
	// WebSocket streaming
	s.mux.HandleFunc("GET /api/episodes/{id}/ws", s.handleAudioWebSocket)
	s.mux.HandleFunc("GET /api/episodes/{id}/audio/ws", s.handleAudioWebSocket)

	// Voice (preview and per-episode)
	s.mux.HandleFunc("POST /api/voice/preview", s.handleVoicePreview)
	s.mux.HandleFunc("GET /api/episodes/{id}/voice", s.handleGetEpisodeVoice)

	// Jobs
	s.mux.HandleFunc("GET /api/jobs", s.handleListJobs)
	s.mux.HandleFunc("GET /api/jobs/{id}", s.handleGetJob)
	s.mux.HandleFunc("GET /api/jobs/{id}/logs", s.handleGetJobLogs)

	// Static files or embedded web UI at /
	if s.cfg.Server.StaticDir != "" {
		staticDir := home.ExpandPath(s.cfg.Server.StaticDir)
		s.mux.Handle("GET /", http.FileServer(http.Dir(staticDir)))
	} else if s.enableWeb {
		// Embedded web UI (index.html, style.css, app.js)
		s.mux.Handle("GET /", webHandler())
		s.mux.HandleFunc("GET /api", s.handleAPIRoot)
	} else {
		// Root info page (when UI not enabled)
		s.mux.HandleFunc("GET /", s.handleRoot)
		s.mux.HandleFunc("GET /api", s.handleAPIRoot)
	}
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, map[string]any{
		"status":               "ok",
		"time":                 time.Now().UTC().Format(time.RFC3339),
		"out_dir":              s.outDir,
		"default_duration":     s.cfg.Pipeline.TargetMinutes,
		"max_duration":         s.cfg.Pipeline.MaxTargetMinutes,
		"words_per_minute":     s.cfg.Pipeline.WordsPerMinute,
	})
}

func (s *Server) handleRoot(w http.ResponseWriter, r *http.Request) {
	// Only serve root exactly, not catch-all.
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	fmt.Fprintf(w, `<!doctype html>
<html><head><title>quick-pod server</title>
<style>body{font-family:system-ui,sans-serif;max-width:720px;margin:2rem auto;padding:0 1rem} code{background:#f4f4f5;padding:0.2em 0.4em;border-radius:4px} pre{background:#f4f4f5;padding:1rem;overflow:auto;border-radius:8px} a{color:#2563eb}</style>
</head><body>
<h1>quick-pod API server</h1>
<p>Episode output: <code>%s</code></p>
<h2>Endpoints</h2>
<pre>
POST   /api/episodes          create episode (body: {topic, docs, dry_run, mock, force, ...})
GET    /api/episodes          list episodes
GET    /api/episodes/{id}     episode detail (meta + script + research)
GET    /api/episodes/{id}/audio   stream audio (HTTP Range, for &lt;audio&gt; tags)
GET    /api/episodes/{id}/stream  chunked audio stream
GET    /api/episodes/{id}/ws      websocket audio stream
GET    /api/jobs              list jobs
GET    /api/jobs/{id}         job status + logs
GET    /health                health check
</pre>
<h2>Quick test</h2>
<pre>curl -s http://localhost%s/api/episodes | jq
curl -s -X POST http://localhost%s/api/episodes -H 'Content-Type: application/json' -d '{"topic":"quantum computing noise","mock":true}' | jq
</pre>
<p><a href="/api">API index (JSON)</a> &middot; <a href="/api/episodes">Episodes</a> &middot; <a href="/health">Health</a></p>
</body></html>`, htmlEscape(s.outDir), htmlEscape(s.cfg.Server.Addr), htmlEscape(s.cfg.Server.Addr))
}

func (s *Server) handleAPIRoot(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, map[string]any{
		"name":    "quick-pod API",
		"version": "1.0",
		"endpoints": map[string]string{
			"POST /api/episodes":              "create episode (supports JSON or multipart with voice_sample file + voice_sample_text)",
			"POST /api/voice/preview":         "preview TTS voice: multipart voice_sample + text → audio/wav",
			"GET /api/episodes":               "list episodes",
			"GET /api/episodes/{id}":          "episode detail",
			"GET /api/episodes/{id}/audio":    "stream audio (HTTP Range)",
			"GET /api/episodes/{id}/stream":   "chunked audio stream",
			"GET /api/episodes/{id}/ws":       "websocket audio stream",
			"GET /api/episodes/{id}/voice":    "download voice sample used for episode (if any)",
			"GET /api/jobs":                   "list jobs",
			"GET /api/jobs/{id}":              "job status",
			"GET /health":                     "health check",
		},
		"out_dir": s.outDir,
	})
}

func htmlEscape(s string) string {
	r := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;")
	return r.Replace(s)
}

// --- helpers ---

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
}

func writeError(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, ErrorResponse{Error: msg})
}

func writeErrorf(w http.ResponseWriter, code int, format string, args ...any) {
	writeJSON(w, code, ErrorResponse{Error: fmt.Sprintf(format, args...)})
}

// cors middleware (applied per-handler where needed)
func (s *Server) withCORS(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.cfg.Server.AllowCORS {
			w.Header().Set("Access-Control-Allow-Origin", "*")
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization, Range")
			w.Header().Set("Access-Control-Expose-Headers", "Content-Range, Content-Length, Accept-Ranges")
			if r.Method == http.MethodOptions {
				w.WriteHeader(204)
				return
			}
		}
		h(w, r)
	}
}

// ServeHTTP implements http.Handler with CORS support.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Server.AllowCORS {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization, Range")
		w.Header().Set("Access-Control-Expose-Headers", "Content-Range, Content-Length, Accept-Ranges")
		if r.Method == http.MethodOptions {
			w.WriteHeader(204)
			return
		}
	}
	s.mux.ServeHTTP(w, r)
}

// runEpisodeJob executes the pipeline for a job in a goroutine.
// It supports per-job voice overrides (uploaded WAV + transcript) that are
// threaded to the CLI via Options so the render step can pin the voice.
func (s *Server) runEpisodeJob(job *Job) {
	go func() {
		// Ensure temp voice file is cleaned up when the job finishes, whether success or failure.
		// The pipeline copies the voice sample into the episode dir (voice-sample.wav) so we can
		// safely remove the temp upload afterwards.
		defer func() {
			if job.VoiceSamplePath != "" {
				s.cleanupVoiceSample(job.VoiceSamplePath)
			}
		}()
		s.jobs.UpdateStatus(job.ID, JobRunning)
		s.logger.Printf("job %s: starting episode %s topic=%q has_voice=%v", job.ID, job.EpisodeID, job.Topic, job.HasVoiceSample)

		// Build a log-capturing writer.
		logWriter := &jobLogWriter{jm: s.jobs, jobID: job.ID, logger: s.logger}

		// Validate update phase.
		if err := episode.ValidateUpdatePhase(job.Request.UpdatePhase); err != nil {
			s.jobs.SetError(job.ID, err.Error())
			// Clean up any voice sample that was uploaded for this job.
			s.cleanupVoiceSample(job.VoiceSamplePath)
			return
		}

		// Build CLI options mirroring the POST body, including voice override.
		dur := job.Request.DurationMinutes
		if dur == 0 {
			dur = job.Request.TargetMinutes
		}
		if dur == 0 {
			dur = job.Request.Duration
		}
		opts := cli.Options{
			Topic:           job.Request.Topic,
			Docs:            job.Request.Docs,
			OutDir:          s.outDir,
			DryRun:          job.Request.DryRun,
			Mock:            job.Request.Mock,
			Force:           job.Request.Force,
			ForceRender:     job.Request.ForceRender,
			UpdatePhase:     job.Request.UpdatePhase,
			VoiceSamplePath: job.VoiceSamplePath,
			VoiceSampleText: job.VoiceSampleText,
			DurationMinutes: dur,
			Verbose:         false,
			Stdout:          logWriter,
		}
		// Fallback: if VoiceSampleText was supplied via Request alias but not via job field, use it.
		if opts.VoiceSampleText == "" {
			if job.Request.VoiceSampleText != "" {
				opts.VoiceSampleText = job.Request.VoiceSampleText
			} else if job.Request.SpeakerRefText != "" {
				opts.VoiceSampleText = job.Request.SpeakerRefText
			}
		}
		// If config path was provided, ensure CLI reloads it; otherwise CLI
		// will discover via home search. We override by setting env? Instead
		// we just run with the server's already-loaded config by calling a
		// helper that accepts a config directly. For now, use cli.Run which
		// will reload config from disk. To support mock jobs without a config
		// file on disk, we handle mock specially.

		// Job timeout must comfortably exceed the pipeline time_budget (default
		// 10m) plus TTS rendering (large episodes: 4165 words ~ 28 min audio,
		// ~80 chunks at batch 4 can take 10-15 min). 30m was too tight and
		// produced "context deadline exceeded" on chunk 72 of a 27-min episode.
		// 60m gives headroom for slow hardware or long episodes while still
		// bounding runaway jobs. It is intentionally longer than the HTTP
		// server's WriteTimeout – the handler already returned 202.
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Minute)
		defer cancel()

		// For mock jobs, we can bypass config file requirement; cli.Run
		// already handles Mock by using Default config.
		// For non-mock jobs, we need a real config file; if none exists,
		// cli.Run will error with "config file not found" which we surface.

		// Inject config path if specified.
		if s.configPath != "" {
			opts.ConfigPath = s.configPath
		}

		err := cli.Run(ctx, opts, logWriter)
		if err != nil {
			// Check if it's a conflict error – surface as 409-like but job failed.
			msg := err.Error()
			s.logger.Printf("job %s: failed: %s", job.ID, msg)
			s.jobs.SetError(job.ID, msg)
			return
		}
		s.logger.Printf("job %s: completed episode %s", job.ID, job.EpisodeID)
		s.jobs.SetCompleted(job.ID)
	}()
}

// jobLogWriter captures CLI logs into the job's log buffer.
type jobLogWriter struct {
	jm     *JobManager
	jobID  string
	logger *log.Logger
}

func (w *jobLogWriter) Write(p []byte) (int, error) {
	msg := strings.TrimRight(string(p), "\r\n")
	if msg != "" {
		w.jm.AppendLog(w.jobID, msg)
		w.logger.Printf("job %s: %s", w.jobID, msg)
	}
	return len(p), nil
}

// audioFileForEpisode locates the audio file for an episode dir.
func audioFileForEpisode(dir string) (path string, format string) {
	// Check meta.json first for format hint.
	if meta, err := loadEpisodeMeta(dir); err == nil {
		if audio, ok := meta["audio"].(map[string]any); ok {
			if fmt, ok := audio["format"].(string); ok && fmt != "" {
				candidate := filepath.Join(dir, "audio."+fmt)
				if _, err := os.Stat(candidate); err == nil {
					return candidate, fmt
				}
			}
			if p, ok := audio["path"].(string); ok && p != "" {
				if _, err := os.Stat(p); err == nil {
					ext := strings.TrimPrefix(filepath.Ext(p), ".")
					return p, ext
				}
				// path may be relative to cwd; try joining with dir's parent
				// but also try direct.
			}
		}
	}
	// Brute-force probe known extensions.
	for _, ext := range []string{"wav", "mp3", "opus", "flac", "aac", "m4a", "ogg", "pcm"} {
		candidate := filepath.Join(dir, "audio."+ext)
		if _, err := os.Stat(candidate); err == nil {
			return candidate, ext
		}
	}
	return "", ""
}

func contentTypeForFormat(format string) string {
	switch strings.ToLower(format) {
	case "wav":
		return "audio/wav"
	case "mp3":
		return "audio/mpeg"
	case "opus":
		return "audio/opus"
	case "flac":
		return "audio/flac"
	case "aac":
		return "audio/aac"
	case "m4a":
		return "audio/mp4"
	case "ogg":
		return "audio/ogg"
	case "pcm":
		return "audio/L16"
	default:
		return "application/octet-stream"
	}
}
