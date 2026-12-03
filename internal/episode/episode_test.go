package episode

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPromptHashDeterministic(t *testing.T) {
	h1 := PromptHash("hello world")
	h2 := PromptHash("hello world")
	if h1 != h2 {
		t.Fatalf("hash not deterministic: %q vs %q", h1, h2)
	}
	if len(h1) != 64 {
		t.Fatalf("hash length = %d, want 64", len(h1))
	}
}

func TestPromptHashNormalization(t *testing.T) {
	h1 := PromptHash("hello world")
	h2 := PromptHash("  hello   world  ")
	if h1 != h2 {
		t.Fatalf("hash should normalize whitespace: %q vs %q", h1, h2)
	}
	h3 := PromptHash("hello  world")
	if h1 != h3 {
		t.Fatalf("hash whitespace collapse failed")
	}
}

func TestPromptHashShort(t *testing.T) {
	s := PromptHashShort("test prompt")
	if len(s) != 12 {
		t.Fatalf("short hash len = %d, want 12", len(s))
	}
	if !strings.HasPrefix(PromptHash("test prompt"), s) {
		t.Fatalf("short hash not prefix of full")
	}
}

func TestEpisodeIDShorter(t *testing.T) {
	topic := "Retrieval-augmented generation: how it changed the field and why it matters for modern LLMs with a very long description that exceeds sixty characters"
	slug := slugFromPrompt(topic)
	id := EpisodeID(topic)
	if len(id) >= len(slug) {
		t.Fatalf("episode ID not shorter: id=%q (%d) slug=%q (%d)", id, len(id), slug, len(slug))
	}
	if !strings.Contains(id, PromptHash(topic)[:8]) {
		t.Fatalf("episode ID should contain hash suffix: %q", id)
	}
}

func TestEpisodeIDDeterministic(t *testing.T) {
	t1 := "hello world"
	t2 := "hello world"
	if EpisodeID(t1) != EpisodeID(t2) {
		t.Fatalf("EpisodeID not deterministic")
	}
}

func TestValidateUpdatePhase(t *testing.T) {
	for _, p := range []string{"research", "script", "render"} {
		if err := ValidateUpdatePhase(p); err != nil {
			t.Fatalf("valid phase %q rejected: %v", p, err)
		}
	}
	if err := ValidateUpdatePhase("invalid"); err == nil {
		t.Fatal("invalid phase should be rejected")
	}
	if err := ValidateUpdatePhase(""); err != nil {
		t.Fatalf("empty phase should be valid: %v", err)
	}
}

func TestFindExistingDetectsHash(t *testing.T) {
	outDir := t.TempDir()
	topic := "unique prompt for testing hash conflict"
	id := EpisodeID(topic)
	hash := PromptHash(topic)
	dir := filepath.Join(outDir, id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	// Write minimal meta.json with prompt_hash
	meta := map[string]any{
		"topic":       topic,
		"slug":        slugFromPrompt(topic),
		"episode_id":  id,
		"prompt_hash": hash,
	}
	raw := `{"topic":"` + topic + `","slug":"` + slugFromPrompt(topic) + `","episode_id":"` + id + `","prompt_hash":"` + hash + `"}`

	_ = meta
	if err := os.WriteFile(filepath.Join(dir, "meta.json"), []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
	found, info, err := FindExisting(outDir, topic)
	if err != nil {
		t.Fatal(err)
	}
	if found == "" {
		t.Fatal("expected to find existing episode")
	}
	if info.PromptHash != hash {
		t.Fatalf("info hash mismatch: %q vs %q", info.PromptHash, hash)
	}
	// Different prompt should not match
	found2, _, err := FindExisting(outDir, "different prompt entirely")
	if err != nil {
		t.Fatal(err)
	}
	if found2 != "" {
		t.Fatalf("should not find existing for different prompt, got %q", found2)
	}
}

func TestConflictErrorMessage(t *testing.T) {
	err := &ConflictError{
		ExistingDir: "out/test-abc123",
		ExistingInfo: &Info{Topic: "hello", PromptHash: "abc123"},
		PromptHash:  "abc123",
		EpisodeID:   "test-abc123",
	}
	msg := err.Error()
	if !strings.Contains(msg, "--force") {
		t.Fatalf("conflict error should mention --force: %q", msg)
	}
	if !strings.Contains(msg, "--update") {
		t.Fatalf("conflict error should mention --update: %q", msg)
	}
	if !strings.Contains(msg, "research, script, render") {
		t.Fatalf("conflict error should list phases: %q", msg)
	}
}
