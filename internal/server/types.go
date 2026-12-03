// Package server implements the REST backend for quick-pod.
package server

import (
	"time"
)

// CreateEpisodeRequest mirrors the CLI flags for episode creation.
// The REST POST body uses this shape so the API is a direct translation
// of the CLI surface.
type CreateEpisodeRequest struct {
	// Topic is the episode prompt (required, mirrors --topic).
	Topic string `json:"topic"`
	// Docs are optional source documents/links (mirrors --docs, repeatable).
	// Each entry may be a local path (resolved on server), URL, or arXiv ID.
	Docs []string `json:"docs,omitempty"`
	// DryRun skips audio rendering (mirrors --dry-run).
	DryRun bool `json:"dry_run,omitempty"`
	// Mock uses the deterministic offline LLM (mirrors --mock).
	Mock bool `json:"mock,omitempty"`
	// Force overwrites an existing episode with the same prompt hash (mirrors --force).
	Force bool `json:"force,omitempty"`
	// ForceRender renders audio even when verdict is FAIL (mirrors --force-render).
	ForceRender bool `json:"force_render,omitempty"`
	// UpdatePhase re-uses a prior episode's artifacts for one phase (mirrors --update).
	// Valid: "", "research", "script", "render".
	UpdatePhase string `json:"update_phase,omitempty"`
	// VoiceSampleB64 is a base64-encoded WAV/MP3 used to clone the TTS voice.
	// It is the API equivalent of tts.speaker_ref / --voice. Either this or a
	// multipart "voice_sample" file may be supplied. The server stores it as a
	// temporary file and threads it to the pipeline as an override.
	VoiceSampleB64 string `json:"voice_sample_b64,omitempty"`
	// SpeakerRefB64 is an alias for VoiceSampleB64 (matches the TTS endpoint naming).
	SpeakerRefB64 string `json:"speaker_ref_b64,omitempty"`
	// VoiceSampleText is the transcript of the voice sample, passed as
	// speaker_ref_text for ICL mode (optional).
	VoiceSampleText string `json:"voice_sample_text,omitempty"`
	// SpeakerRefText is an alias for VoiceSampleText.
	SpeakerRefText string `json:"speaker_ref_text,omitempty"`
	// DurationMinutes overrides pipeline.target_minutes for this job (per-episode).
	// Default is pipeline.target_minutes (20); max is pipeline.max_target_minutes (60).
	DurationMinutes int `json:"duration_minutes,omitempty"`
	// TargetMinutes is an alias for DurationMinutes (matches config key).
	TargetMinutes int `json:"target_minutes,omitempty"`
	// Duration is an alias for DurationMinutes (shorthand).
	Duration int `json:"duration,omitempty"`
}

// CreateEpisodeResponse is the 202 Accepted body for POST /api/episodes.
type CreateEpisodeResponse struct {
	JobID     string `json:"job_id"`
	EpisodeID string `json:"episode_id"`
	PromptHash string `json:"prompt_hash"`
	Status    string `json:"status"`
	Message   string `json:"message,omitempty"`
}

// EpisodeSummary is a brief view returned by GET /api/episodes.
type EpisodeSummary struct {
	EpisodeID      string  `json:"episode_id"`
	Slug           string  `json:"slug"`
	PromptHash     string  `json:"prompt_hash"`
	Topic          string  `json:"topic"`
	Dir            string  `json:"dir"`
	HasAudio       bool    `json:"has_audio"`
	AudioFormat    string  `json:"audio_format,omitempty"`
	AudioSeconds   float64 `json:"audio_seconds,omitempty"`
	WordCount      int     `json:"word_count,omitempty"`
	DurationSec    float64 `json:"duration_sec,omitempty"`
	Iterations     int     `json:"iterations"`
	Verdict        string  `json:"verdict,omitempty"`
	VerdictPass    *bool   `json:"verdict_pass,omitempty"`
	GeneratedAt    string  `json:"generated_at,omitempty"`
	SourcesCount   int     `json:"sources_count,omitempty"`
	HasVoiceSample bool    `json:"has_voice_sample,omitempty"`
	VoiceFormat    string  `json:"voice_format,omitempty"`
}

// EpisodeDetail is the full view returned by GET /api/episodes/{id}.
type EpisodeDetail struct {
	EpisodeSummary
	Meta      map[string]any `json:"meta,omitempty"`
	Script    any            `json:"script,omitempty"`
	Research  any            `json:"research,omitempty"`
	Critique  any            `json:"critique,omitempty"`
	BriefText string         `json:"brief_text,omitempty"`
	ScriptMD  string         `json:"script_md,omitempty"`
}

// ListEpisodesResponse is GET /api/episodes.
type ListEpisodesResponse struct {
	Episodes []EpisodeSummary `json:"episodes"`
	Count    int              `json:"count"`
}

// JobStatus is the canonical job state.
type JobStatus string

const (
	JobPending   JobStatus = "pending"
	JobRunning   JobStatus = "running"
	JobCompleted JobStatus = "completed"
	JobFailed    JobStatus = "failed"
)

// Job is one async episode-creation job.
type Job struct {
	ID         string               `json:"id"`
	EpisodeID  string               `json:"episode_id"`
	PromptHash string               `json:"prompt_hash"`
	Topic      string               `json:"topic"`
	Status     JobStatus            `json:"status"`
	CreatedAt  time.Time            `json:"created_at"`
	UpdatedAt  time.Time            `json:"updated_at"`
	StartedAt  *time.Time           `json:"started_at,omitempty"`
	FinishedAt *time.Time           `json:"finished_at,omitempty"`
	Error      string               `json:"error,omitempty"`
	Request    CreateEpisodeRequest `json:"request"`
	Logs       []string             `json:"logs,omitempty"`
	// internal: episode dir on disk
	EpisodeDir string `json:"-"`
	// Voice sample for this job (internal, not serialized to client except HasVoiceSample).
	VoiceSamplePath string `json:"-"`
	VoiceSampleText string `json:"-"`
	HasVoiceSample  bool   `json:"has_voice_sample,omitempty"`
}

// PaginatedJobsResponse is GET /api/jobs.
type PaginatedJobsResponse struct {
	Jobs  []Job `json:"jobs"`
	Count int   `json:"count"`
}

// ErrorResponse is a generic error body.
type ErrorResponse struct {
	Error   string `json:"error"`
	Code    string `json:"code,omitempty"`
	Details any    `json:"details,omitempty"`
}
