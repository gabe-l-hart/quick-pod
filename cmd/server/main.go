// Command server runs the quick-pod REST API backend.
//
// Usage:
//
//	go run ./cmd/server --config podcasts.yaml --addr :8080
//	quick-pod-server --config podcasts.yaml --addr :8080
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

	"github.com/gabe-l-hart/podcasts/internal/config"
	"github.com/gabe-l-hart/podcasts/internal/home"
	"github.com/gabe-l-hart/podcasts/internal/server"
)

func main() {
	var (
		configPath string
		addr       string
		outDir     string
		enableWeb  bool
	)
	flag.StringVar(&configPath, "config", "", "path to config file (default: $QUICK_POD_HOME/podcasts.yaml)")
	flag.StringVar(&addr, "addr", "", "listen address (overrides server.addr in config, default :8080)")
	flag.StringVar(&outDir, "out", "", "output directory for episodes (overrides paths.output_dir, default $QUICK_POD_HOME/out)")
	flag.BoolVar(&enableWeb, "web", false, "enable web UI (also server.enable_web in config)")
	flag.Usage = func() {
		fmt.Fprintf(os.Stderr, "quick-pod server — REST API backend\n\n")
		fmt.Fprintf(os.Stderr, "Usage: %s [flags]\n\nFlags:\n", os.Args[0])
		flag.PrintDefaults()
		fmt.Fprintf(os.Stderr, "\nExamples:\n")
		fmt.Fprintf(os.Stderr, "  %s --addr :8080\n", os.Args[0])
		fmt.Fprintf(os.Stderr, "  %s --addr :8080 --web\n", os.Args[0])
		fmt.Fprintf(os.Stderr, "  %s --config ./podcasts.yaml --addr :9090\n", os.Args[0])
		fmt.Fprintf(os.Stderr, "\nEndpoints:\n")
		fmt.Fprintf(os.Stderr, "  POST   /api/episodes          create episode\n")
		fmt.Fprintf(os.Stderr, "  GET    /api/episodes          list episodes\n")
		fmt.Fprintf(os.Stderr, "  GET    /api/episodes/{id}     episode detail\n")
		fmt.Fprintf(os.Stderr, "  GET    /api/episodes/{id}/audio   stream audio (HTTP Range)\n")
		fmt.Fprintf(os.Stderr, "  GET    /api/episodes/{id}/stream  chunked stream\n")
		fmt.Fprintf(os.Stderr, "  GET    /api/episodes/{id}/ws      websocket audio\n")
		fmt.Fprintf(os.Stderr, "  GET    /api/jobs              list jobs\n")
		fmt.Fprintf(os.Stderr, "  GET    /api/jobs/{id}         job status\n")
		fmt.Fprintf(os.Stderr, "  GET    /health                health check\n")
	}
	flag.Parse()

	// Load config (reuse same search logic as CLI)
	cfg, err := loadConfig(configPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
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

	// Ensure output dir exists
	if err := os.MkdirAll(effectiveOut, 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "create out dir %s: %v\n", effectiveOut, err)
		os.Exit(1)
	}

	logger := log.New(os.Stdout, "", log.LstdFlags)

	// Build server
	srvOpts := server.Options{
		Config:     cfg,
		ConfigPath: resolveConfigPath(configPath),
		OutDir:     effectiveOut,
		Logger:     logger,
		EnableWeb:  enableWeb,
	}
	srv, err := server.New(srvOpts)
	if err != nil {
		fmt.Fprintf(os.Stderr, "create server: %v\n", err)
		os.Exit(1)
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

	// Run in goroutine
	go func() {
		logger.Printf("starting server on %s (out=%s config=%s)", cfg.Server.Addr, effectiveOut, resolveConfigPath(configPath))
		if err := httpSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			logger.Fatalf("listen: %v", err)
		}
	}()

	// Wait for interrupt
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
	<-stop

	logger.Println("shutting down...")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := httpSrv.Shutdown(ctx); err != nil {
		logger.Printf("shutdown: %v", err)
	}
	logger.Println("stopped")
}

func loadConfig(explicitPath string) (*config.Config, error) {
	if explicitPath != "" {
		explicitPath = home.ExpandPath(explicitPath)
		cfg, err := config.Load(explicitPath)
		return cfg, err
	}
	// Search via home.
	for _, p := range home.ConfigSearchPaths() {
		if p != "" && fileExists(p) {
			return config.Load(p)
		}
	}
	// No file found: try default home path; if missing, config.Load will
	// return defaults + validation error – surface with hint.
	homePath := home.ConfigPath()
	if _, err := os.Stat(homePath); err == nil {
		return config.Load(homePath)
	}
	// Fall back to defaults but validate will fail if required fields missing.
	// For server, we allow mock-only operation without real LLM keys? But
	// Validate requires llm.base_url etc. So we try to give helpful error.
	cfgPath := home.ConfigPath()
	if cfgPath != "" && fileExists(cfgPath) {
		return config.Load(cfgPath)
	}
	// If no config exists, use Default and warn – it will fail validation
	// unless user passes --mock jobs only. For now, return an error with hint.
	return nil, fmt.Errorf("config file not found: tried %v (pass --config, or create one at %s — see examples/podcasts.yaml)", home.ConfigSearchPaths(), home.ConfigPath())
}

func resolveConfigPath(explicit string) string {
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
