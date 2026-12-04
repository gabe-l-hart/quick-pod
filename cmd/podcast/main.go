// Command podcast produces a podcast episode from a topic.
//
// Usage:
//
//	podcast --topic "..." [--docs <paths...>] [--config podcasts.yaml] [--out out/] [--dry-run] [--mock]
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/gabe-l-hart/podcasts/internal/cli"
	"github.com/gabe-l-hart/podcasts/internal/config"
	"github.com/gabe-l-hart/podcasts/internal/home"
	"github.com/gabe-l-hart/podcasts/internal/server"
)

type stringSlice []string

func (s *stringSlice) String() string { return fmt.Sprint([]string(*s)) }
func (s *stringSlice) Set(v string) error {
	*s = append(*s, v)
	return nil
}

func main() {
	var (
		configPath  string
		topic      string
		outDir     string
		dryRun     bool
		mock       bool
		forceRender bool
		force       bool
		updatePhase string
		verbose    bool
		version    bool
		serve      bool
		serveAddr  string
		serveWeb        bool
		voiceSamplePath string
		voiceSampleText string
		polish          bool
		durationMinutes int
	)
	var docs stringSlice
	flag.StringVar(&configPath, "config", "", "path to the config file (default: $QUICK_POD_HOME/podcasts.yaml, or "+"~/Library/Application Support/quick-pod/podcasts.yaml on macOS)")
	flag.StringVar(&topic, "topic", "", "topic description (required)")
	flag.Var(&docs, "docs", "source document or link (repeatable): local files, URLs, arXiv IDs")
	flag.StringVar(&outDir, "out", "", "output directory (default from config, or $QUICK_POD_HOME/out)")
	flag.BoolVar(&dryRun, "dry-run", false, "stop before audio rendering (no TTS spend)")
	flag.BoolVar(&mock, "mock", false, "offline dev mode: deterministic mock LLM, no network")
	flag.BoolVar(&forceRender, "force-render", false, "render audio even when the verdict is FAIL")
	flag.BoolVar(&force, "force", false, "overwrite existing episode with same prompt hash")
	flag.StringVar(&updatePhase, "update", "", "update phase of existing episode: research, script, render")
	flag.BoolVar(&verbose, "verbose", false, "log per-iteration details")
	flag.BoolVar(&version, "version", false, "print version and exit")
	flag.BoolVar(&serve, "serve", false, "run as REST server instead of CLI (see --addr)")
	flag.StringVar(&serveAddr, "addr", "", "listen address for --serve (overrides server.addr in config, default :8080)")
	flag.StringVar(&voiceSamplePath, "voice", "", "path to WAV/MP3 file for voice cloning (overrides tts.speaker_ref, max 30s)")
	flag.StringVar(&voiceSampleText, "voice-text", "", "transcript of the voice sample for ICL mode (optional)")
	flag.BoolVar(&polish, "polish", false, "run final polish pass for continuity/noise removal (overrides pipeline.polish.enabled)")
	flag.IntVar(&durationMinutes, "duration", 0, "target episode duration in minutes (per-job, default from pipeline.target_minutes, max pipeline.max_target_minutes)")
	flag.IntVar(&durationMinutes, "target-minutes", 0, "alias for --duration")
	flag.BoolVar(&serveWeb, "web", false, "enable web UI (also server.enable_web in config)")
	flag.Usage = func() {
		fmt.Fprintf(os.Stderr, "podcast — research-driven podcast script → audio\n\n")
		fmt.Fprintf(os.Stderr, "Usage: podcast --topic \"<topic>\" [flags]\n")
		fmt.Fprintf(os.Stderr, "       podcast --serve [--addr :8080] [--config podcasts.yaml]\n\nFlags:\n")
		flag.PrintDefaults()
		fmt.Fprintf(os.Stderr, "\nExamples:\n")
		fmt.Fprintf(os.Stderr, "  podcast --topic \"retrieval-augmented generation\" --docs ../papers/attention.pdf\n")
		fmt.Fprintf(os.Stderr, "  podcast --topic \"...\" --docs 1706.03762 --dry-run\n")
		fmt.Fprintf(os.Stderr, "  podcast --topic \"...\" --mock  # offline dev mode\n")
		fmt.Fprintf(os.Stderr, "  podcast --serve --addr :8080  # REST server\n")
		fmt.Fprintf(os.Stderr, "  podcast --serve --web           # with web UI at /\n")
		fmt.Fprintf(os.Stderr, "\nServer endpoints:\n")
		fmt.Fprintf(os.Stderr, "  POST   /api/episodes          create episode\n")
		fmt.Fprintf(os.Stderr, "  GET    /api/episodes          list episodes\n")
		fmt.Fprintf(os.Stderr, "  GET    /api/episodes/{id}     episode detail\n")
		fmt.Fprintf(os.Stderr, "  GET    /api/episodes/{id}/audio   audio streaming (HTTP Range)\n")
		fmt.Fprintf(os.Stderr, "  GET    /api/episodes/{id}/ws      websocket audio\n")
	}
	flag.Parse()

	// Serve mode: start REST server.
	if serve {
		if err := runServer(configPath, serveAddr, outDir, serveWeb); err != nil {
			fmt.Fprintf(os.Stderr, "\nerror: %v\n", err)
			os.Exit(1)
		}
		return
	}

	opts := cli.Options{
		ConfigPath:      configPath,
		Topic:           topic,
		Docs:            docs,
		OutDir:          outDir,
		DryRun:          dryRun,
		Mock:            mock,
		ForceRender:     forceRender,
		Force:           force,
		UpdatePhase:     updatePhase,
		Verbose:         verbose,
		Version:         version,
		VoiceSamplePath: voiceSamplePath,
		VoiceSampleText: voiceSampleText,
		Polish:          polish,
		DurationMinutes: durationMinutes,
		Stdout:          os.Stdout,
	}

	ctx := context.Background()
	if err := cli.Run(ctx, opts, os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "\nerror: %v\n", err)
		os.Exit(1)
	}
}

func runServer(configPath, addr, outDir string, enableWeb bool) error {
	cfg, err := loadServerConfig(configPath)
	if err != nil {
		return err
	}
	if addr != "" {
		cfg.Server.Addr = addr
	}
	if outDir != "" {
		cfg.Paths.OutputDir = outDir
	}
	if enableWeb {
		cfg.Server.EnableWeb = true
	}
	effectiveOut := cfg.Paths.OutputDir
	if effectiveOut == "" {
		effectiveOut = home.OutputDir()
	}
	effectiveOut = home.ExpandPath(effectiveOut)
	if err := os.MkdirAll(effectiveOut, 0o755); err != nil {
		return fmt.Errorf("create out dir %s: %w", effectiveOut, err)
	}
	logger := log.New(os.Stdout, "", log.LstdFlags)
	srv, err := server.New(server.Options{
		Config:     cfg,
		ConfigPath: resolveServerConfigPath(configPath),
		OutDir:     effectiveOut,
		Logger:     logger,
		EnableWeb:  enableWeb,
	})
	if err != nil {
		return err
	}
	readTimeout, _ := time.ParseDuration(cfg.Server.ReadTimeout)
	writeTimeout, _ := time.ParseDuration(cfg.Server.WriteTimeout)
	httpSrv := &http.Server{
		Addr:         cfg.Server.Addr,
		Handler:      srv,
		ReadTimeout:  readTimeout,
		WriteTimeout: writeTimeout,
		IdleTimeout:  60 * time.Second,
	}
	go func() {
		logger.Printf("quick-pod server listening on %s (out=%s)", cfg.Server.Addr, effectiveOut)
		if err := httpSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			logger.Fatalf("listen: %v", err)
		}
	}()
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
	<-stop
	logger.Println("shutting down...")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return httpSrv.Shutdown(ctx)
}

func loadServerConfig(explicitPath string) (*config.Config, error) {
	if explicitPath != "" {
		explicitPath = home.ExpandPath(explicitPath)
		return config.Load(explicitPath)
	}
	for _, p := range home.ConfigSearchPaths() {
		if p != "" && fileExists(p) {
			return config.Load(p)
		}
	}
	homePath := home.ConfigPath()
	if _, err := os.Stat(homePath); err == nil {
		return config.Load(homePath)
	}
	return nil, fmt.Errorf("config file not found: tried %v (pass --config, or create one at %s — see examples/podcasts.yaml)", home.ConfigSearchPaths(), home.ConfigPath())
}

func resolveServerConfigPath(explicit string) string {
	if explicit != "" {
		return home.ExpandPath(explicit)
	}
	for _, p := range home.ConfigSearchPaths() {
		if p != "" && fileExists(p) {
			return p
		}
	}
	return home.ConfigPath()
}

func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}
