package server

import (
	"crypto/rand"
	"encoding/hex"
	"sync"
	"time"
)

// JobManager tracks async episode-creation jobs in memory.
type JobManager struct {
	mu   sync.RWMutex
	jobs map[string]*Job
	// maxJobs caps stored job history to avoid unbounded growth.
	maxJobs int
}

// NewJobManager creates a JobManager.
func NewJobManager() *JobManager {
	return &JobManager{
		jobs:    make(map[string]*Job),
		maxJobs: 1000,
	}
}

// NewJob creates a new job entry.
func (m *JobManager) NewJob(req CreateEpisodeRequest, episodeID, promptHash, episodeDir string) *Job {
	id := newJobID()
	now := time.Now()
	job := &Job{
		ID:         id,
		EpisodeID:  episodeID,
		PromptHash: promptHash,
		Topic:      req.Topic,
		Status:     JobPending,
		CreatedAt:  now,
		UpdatedAt:  now,
		Request:    req,
		EpisodeDir: episodeDir,
		Logs:       []string{},
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	// Prune oldest if at cap.
	if len(m.jobs) >= m.maxJobs {
		var oldest string
		var oldestTime time.Time
		for k, v := range m.jobs {
			if oldest == "" || v.CreatedAt.Before(oldestTime) {
				oldest = k
				oldestTime = v.CreatedAt
			}
		}
		delete(m.jobs, oldest)
	}
	m.jobs[id] = job
	return job
}

// Get returns a job by ID.
func (m *JobManager) Get(id string) (*Job, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	j, ok := m.jobs[id]
	if !ok {
		return nil, false
	}
	// Return a copy to avoid races.
	clone := *j
	clone.Logs = append([]string(nil), j.Logs...)
	return &clone, true
}

// GetRef returns the live pointer (caller must not hold lock while doing I/O).
// Prefer Get for safe copies; use GetRef only when you need to mutate.
func (m *JobManager) GetRef(id string) (*Job, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	j, ok := m.jobs[id]
	return j, ok
}

// List returns all jobs newest-first.
func (m *JobManager) List() []Job {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]Job, 0, len(m.jobs))
	for _, j := range m.jobs {
		clone := *j
		clone.Logs = append([]string(nil), j.Logs...)
		out = append(out, clone)
	}
	// Sort by created_at desc.
	// Using simple bubble for small N is fine; we have at most 1000.
	for i := 0; i < len(out); i++ {
		for j := i + 1; j < len(out); j++ {
			if out[j].CreatedAt.After(out[i].CreatedAt) {
				out[i], out[j] = out[j], out[i]
			}
		}
	}
	return out
}

// UpdateStatus sets status and timestamps.
func (m *JobManager) UpdateStatus(id string, status JobStatus) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if j, ok := m.jobs[id]; ok {
		j.Status = status
		j.UpdatedAt = time.Now()
		if status == JobRunning && j.StartedAt == nil {
			now := time.Now()
			j.StartedAt = &now
		}
		if status == JobCompleted || status == JobFailed {
			now := time.Now()
			j.FinishedAt = &now
		}
	}
}

// AppendLog appends a log line.
func (m *JobManager) AppendLog(id, line string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if j, ok := m.jobs[id]; ok {
		j.Logs = append(j.Logs, line)
		j.UpdatedAt = time.Now()
	}
}

// SetError marks job failed with error.
func (m *JobManager) SetError(id, msg string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if j, ok := m.jobs[id]; ok {
		j.Status = JobFailed
		j.Error = msg
		j.UpdatedAt = time.Now()
		now := time.Now()
		j.FinishedAt = &now
	}
}

// SetCompleted marks job completed.
func (m *JobManager) SetCompleted(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if j, ok := m.jobs[id]; ok {
		j.Status = JobCompleted
		j.UpdatedAt = time.Now()
		now := time.Now()
		j.FinishedAt = &now
	}
}

// SetVoiceSample stores the voice sample path for a job.
func (m *JobManager) SetVoiceSample(id, path, text string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if j, ok := m.jobs[id]; ok {
		j.VoiceSamplePath = path
		j.VoiceSampleText = text
		j.HasVoiceSample = path != ""
		j.UpdatedAt = time.Now()
	}
}

// newJobID returns a random hex ID.
func newJobID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}
