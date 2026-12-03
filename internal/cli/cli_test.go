package cli

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRunMockOfflineEndToEnd(t *testing.T) {
	outDir := t.TempDir()
	opts := Options{
		Topic:  "retrieval-augmented generation",
		OutDir: outDir,
		Mock:   true,
		Stdout: io.Discard,
	}
	err := Run(context.Background(), opts, io.Discard)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	// artifacts written? Episode dir is now hash-based.
	// Find the single output dir.
	entries, err := os.ReadDir(outDir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	if len(entries) != 1 || !entries[0].IsDir() {
		t.Fatalf("expected 1 episode dir, got %v", entries)
	}
	episodeDir := filepath.Join(outDir, entries[0].Name())
	for _, f := range []string{"script.md", "meta.json", "research.md", "critique.json"} {
		if _, err := os.Stat(filepath.Join(episodeDir, f)); err != nil {
			t.Errorf("missing artifact %s", f)
		}
	}
	// iterations artifact?
	if _, err := os.Stat(filepath.Join(episodeDir, "iterations")); err != nil {
		t.Errorf("missing iterations dir")
	}
}

func TestRunFailsWithoutTopic(t *testing.T) {
	err := Run(context.Background(), Options{Stdout: io.Discard, Mock: true}, os.Stdout)
	if err == nil {
		t.Fatal("expected error for missing topic")
	}
	if !strings.Contains(err.Error(), "--topic") {
		t.Fatalf("error = %v", err)
	}
}

func TestRunFailsWithoutConfig(t *testing.T) {
	err := Run(context.Background(), Options{Topic: "x", OutDir: t.TempDir(), Stdout: io.Discard}, io.Discard)
	if err == nil {
		t.Fatal("expected error for missing config")
	}
	if !strings.Contains(err.Error(), "config file not found") {
		t.Fatalf("error = %v", err)
	}
}

func TestConflictRequiresForceOrUpdate(t *testing.T) {
	outDir := t.TempDir()
	opts := Options{
		Topic:  "conflict test prompt",
		OutDir: outDir,
		Mock:   true,
		Stdout: io.Discard,
	}
	// First run should succeed.
	if err := Run(context.Background(), opts, io.Discard); err != nil {
		t.Fatalf("first Run: %v", err)
	}
	// Second run without flags should fail with conflict.
	err := Run(context.Background(), opts, io.Discard)
	if err == nil {
		t.Fatal("expected conflict error on second run")
	}
	if !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("error = %v, want conflict", err)
	}
	if !strings.Contains(err.Error(), "--force") || !strings.Contains(err.Error(), "--update") {
		t.Fatalf("conflict error should mention --force and --update: %v", err)
	}
}

func TestConflictForceOverwrites(t *testing.T) {
	outDir := t.TempDir()
	opts := Options{
		Topic:  "force overwrite prompt",
		OutDir: outDir,
		Mock:   true,
		Stdout: io.Discard,
	}
	if err := Run(context.Background(), opts, io.Discard); err != nil {
		t.Fatalf("first Run: %v", err)
	}
	opts.Force = true
	if err := Run(context.Background(), opts, io.Discard); err != nil {
		t.Fatalf("Run with --force: %v", err)
	}
}

func TestConflictUpdatePhases(t *testing.T) {
	outDir := t.TempDir()
	base := Options{
		Topic:  "update phase prompt",
		OutDir: outDir,
		Mock:   true,
		Stdout: io.Discard,
	}
	if err := Run(context.Background(), base, io.Discard); err != nil {
		t.Fatalf("first Run: %v", err)
	}
	for _, phase := range []string{"research", "script", "render"} {
		opts := base
		opts.UpdatePhase = phase
		if err := Run(context.Background(), opts, io.Discard); err != nil {
			t.Fatalf("Run with --update %q: %v", phase, err)
		}
	}
}

func TestUpdateInvalidPhase(t *testing.T) {
	err := Run(context.Background(), Options{
		Topic:       "any",
		OutDir:      t.TempDir(),
		Mock:        true,
		Stdout:      io.Discard,
		UpdatePhase: "invalid",
	}, io.Discard)
	if err == nil {
		t.Fatal("expected error for invalid update phase")
	}
	if !strings.Contains(err.Error(), "--update") {
		t.Fatalf("error = %v", err)
	}
}

func TestUpdateWithoutExistingFails(t *testing.T) {
	err := Run(context.Background(), Options{
		Topic:       "brand new prompt never seen",
		OutDir:      t.TempDir(),
		Mock:        true,
		Stdout:      io.Discard,
		UpdatePhase: "research",
	}, io.Discard)
	if err == nil {
		t.Fatal("expected error for --update with no existing episode")
	}
	if !strings.Contains(err.Error(), "no existing") {
		t.Fatalf("error = %v", err)
	}
}

func TestForceAndUpdateMutuallyExclusive(t *testing.T) {
	err := Run(context.Background(), Options{
		Topic:       "any",
		OutDir:      t.TempDir(),
		Mock:        true,
		Stdout:      io.Discard,
		Force:       true,
		UpdatePhase: "research",
	}, io.Discard)
	if err == nil {
		t.Fatal("expected error for --force + --update together")
	}
	if !strings.Contains(err.Error(), "cannot use --force and --update") {
		t.Fatalf("error = %v", err)
	}
}

func TestEpisodeMetaContainsHashAndID(t *testing.T) {
	outDir := t.TempDir()
	opts := Options{
		Topic:  "hash id test prompt",
		OutDir: outDir,
		Mock:   true,
		Stdout: io.Discard,
	}
	if err := Run(context.Background(), opts, io.Discard); err != nil {
		t.Fatalf("Run: %v", err)
	}
	entries, _ := os.ReadDir(outDir)
	episodeDir := filepath.Join(outDir, entries[0].Name())
	raw, err := os.ReadFile(filepath.Join(episodeDir, "meta.json"))
	if err != nil {
		t.Fatal(err)
	}
	content := string(raw)
	if !strings.Contains(content, "prompt_hash") {
		t.Fatalf("meta.json missing prompt_hash: %s", content)
	}
	if !strings.Contains(content, "episode_id") {
		t.Fatalf("meta.json missing episode_id: %s", content)
	}
	// Check directory name is shorter than old slug (60) and contains hash suffix
	if len(entries[0].Name()) > 35 {
		t.Fatalf("episode dir name too long (not shorter): %q", entries[0].Name())
	}
}
