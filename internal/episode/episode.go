// Package episode manages episode storage and identity.
//
// Episodes are now identified by a short ID derived from the prompt hash,
// rather than the long slug derived from the prompt text. The ID is
// deterministic, short, and hash-grounded so that re-submitting the same
// prompt can be detected as a conflict.
package episode

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/gabe-l-hart/podcasts/internal/config"
)

// ValidPhases is the set of phases that --update may target.
var ValidPhases = map[string]bool{
	"research": true,
	"script":   true,
	"render":   true,
}

// NormalizePrompt canonicalizes a prompt for hashing. It trims surrounding
// whitespace and collapses internal runs of whitespace to a single space.
func NormalizePrompt(prompt string) string {
	return strings.Join(strings.Fields(strings.TrimSpace(prompt)), " ")
}

// PromptHash returns the full hex-encoded SHA-256 of the normalized prompt.
func PromptHash(prompt string) string {
	norm := NormalizePrompt(prompt)
	h := sha256.Sum256([]byte(norm))
	return hex.EncodeToString(h[:])
}

// PromptHashShort returns the first 12 hex characters of the prompt hash
// (48 bits). Long enough to be effectively unique for the expected number
// of episodes, short enough for a readable directory name.
func PromptHashShort(prompt string) string {
	h := PromptHash(prompt)
	if len(h) > 12 {
		return h[:12]
	}
	return h
}

// slugFromPrompt delegates to config.Slug for a single source of truth.
func slugFromPrompt(topic string) string {
	return config.Slug(topic)
}

// EpisodeID returns a shorter ID that embeds the prompt hash. It consists of
// a truncated slug (for human readability) and an 8-character hash suffix
// for collision resistance:
//
//	<slug-truncated-to-20>-<hash8>
//
// The total length is capped around 30 characters, well below the previous
// 60-character slug. The hash suffix guarantees that identical prompts map
// to identical IDs, and distinct prompts are extremely unlikely to collide.
func EpisodeID(prompt string) string {
	slug := slugFromPrompt(prompt)
	// Keep the human-readable prefix short.
	const maxPrefix = 20
	if len(slug) > maxPrefix {
		slug = slug[:maxPrefix]
		slug = strings.TrimRight(slug, "-")
		if slug == "" {
			slug = "episode"
		}
	}
	hash := PromptHash(prompt)
	short := hash[:8]
	return fmt.Sprintf("%s-%s", slug, short)
}

// EpisodeDir returns the filesystem directory for the episode with the given
// prompt under outDir.
func EpisodeDir(outDir, prompt string) string {
	return filepath.Join(outDir, EpisodeID(prompt))
}

// Info describes a discovered existing episode.
type Info struct {
	Dir        string `json:"dir"`
	EpisodeID  string `json:"episode_id"`
	PromptHash string `json:"prompt_hash"`
	Topic      string `json:"topic"`
	Slug       string `json:"slug"`
}

// metaFile is the subset of meta.json we read for conflict detection.
type metaFile struct {
	Topic      string `json:"topic"`
	Slug       string `json:"slug"`
	EpisodeID  string `json:"episode_id"`
	PromptHash string `json:"prompt_hash"`
	// Legacy: older meta.json may store prompt_hash at top-level or inside
	// other keys; we handle via generic map fallback.
}

// FindExisting scans outDir for an episode whose prompt hash matches the
// given prompt. It returns the directory and info if found, or nil if no
// conflict exists. It checks both the deterministic ID directory and a full
// scan of all child meta.json files (to handle legacy slugs and renamed
// output dirs).
func FindExisting(outDir, prompt string) (string, *Info, error) {
	if outDir == "" {
		return "", nil, nil
	}
	hash := PromptHash(prompt)

	// Fast path: deterministic directory exists.
	candidate := EpisodeDir(outDir, prompt)
	if st, err := os.Stat(candidate); err == nil && st.IsDir() {
		// Verify via meta.json if present; otherwise treat existence as conflict.
		info, _ := readMeta(candidate)
		if info != nil {
			// If meta has a stored hash, compare; otherwise topic match.
			if info.PromptHash != "" && info.PromptHash != hash {
				// Hash mismatch but directory exists — still a potential
				// collision (different prompt hashed to same short ID prefix).
				// Fall back to full scan to be precise.
			} else {
				return candidate, &Info{
					Dir:        candidate,
					EpisodeID:  info.EpisodeID,
					PromptHash: hash,
					Topic:      info.Topic,
					Slug:       info.Slug,
				}, nil
			}
		} else {
			// No meta yet (partial previous run): still counts as existing.
			return candidate, &Info{
				Dir:        candidate,
				EpisodeID:  EpisodeID(prompt),
				PromptHash: hash,
				Topic:      prompt,
			}, nil
		}
	}

	// Also check legacy slug location (for migration).
	legacySlug := slugFromPrompt(prompt)
	legacyDir := filepath.Join(outDir, legacySlug)
	if legacyDir != candidate {
		if st, err := os.Stat(legacyDir); err == nil && st.IsDir() {
			if info, _ := readMeta(legacyDir); info != nil {
				if info.PromptHash == hash || NormalizePrompt(info.Topic) == NormalizePrompt(prompt) {
					return legacyDir, &Info{
						Dir:        legacyDir,
						EpisodeID:  info.EpisodeID,
						PromptHash: hash,
						Topic:      info.Topic,
						Slug:       info.Slug,
					}, nil
				}
			}
		}
	}

	// Full scan: look for any episode whose meta.json hash matches.
	entries, err := os.ReadDir(outDir)
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil, nil
		}
		return "", nil, err
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		dir := filepath.Join(outDir, e.Name())
		info, err := readMeta(dir)
		if err != nil || info == nil {
			continue
		}
		if info.PromptHash != "" && info.PromptHash == hash {
			return dir, &Info{
				Dir:        dir,
				EpisodeID:  info.EpisodeID,
				PromptHash: info.PromptHash,
				Topic:      info.Topic,
				Slug:       info.Slug,
			}, nil
		}
		// Fallback for legacy metas without prompt_hash: compare topic
		// normalization. This preserves conflict detection for episodes
		// created before the hash field existed.
		if info.PromptHash == "" && info.Topic != "" {
			if NormalizePrompt(info.Topic) == NormalizePrompt(prompt) {
				return dir, &Info{
					Dir:        dir,
					EpisodeID:  info.EpisodeID,
					PromptHash: hash,
					Topic:      info.Topic,
					Slug:       info.Slug,
				}, nil
			}
		}
	}
	return "", nil, nil
}

// readMeta reads and parses meta.json in dir, returning nil if not present.
func readMeta(dir string) (*metaFile, error) {
	path := filepath.Join(dir, "meta.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	// Try direct unmarshal.
	var m metaFile
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, err
	}
	// Also handle generic map fallback for prompt_hash stored at top-level
	// with different naming.
	if m.PromptHash == "" {
		var generic map[string]any
		if err := json.Unmarshal(raw, &generic); err == nil {
			if v, ok := generic["prompt_hash"].(string); ok && v != "" {
				m.PromptHash = v
			}
			if v, ok := generic["promptHash"].(string); ok && v != "" {
				m.PromptHash = v
			}
		}
	}
	return &m, nil
}

// ConflictError is returned when a prompt hash collides with an existing
// episode and neither --force nor --update was supplied.
type ConflictError struct {
	ExistingDir string
	ExistingInfo *Info
	PromptHash  string
	EpisodeID   string
}

func (e *ConflictError) Error() string {
	phaseList := "research, script, render"
	dir := e.ExistingDir
	if dir == "" {
		dir = e.EpisodeID
	}
	return fmt.Sprintf(
		"episode with prompt hash %s already exists at %s (topic %q). Use --force to overwrite or --update <%s> to update a phase",
		e.PromptHash, dir, e.ExistingInfo.Topic, phaseList,
	)
}

// ValidateUpdatePhase checks that phase is one of the allowed values.
func ValidateUpdatePhase(phase string) error {
	if phase == "" {
		return nil
	}
	if !ValidPhases[phase] {
		return fmt.Errorf("--update must be one of research, script, render; got %q", phase)
	}
	return nil
}
