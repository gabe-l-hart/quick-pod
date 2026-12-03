package tts

import (
	"strings"
	"testing"
)

func TestChunksBasic(t *testing.T) {
	text := strings.Repeat("This is a sentence. ", 100)
	chunks := Chunks(text, 100)
	if len(chunks) < 2 {
		t.Fatalf("chunks = %d", len(chunks))
	}
	for _, c := range chunks {
		if len(c) > 100 {
			t.Fatalf("chunk over limit: %d chars", len(c))
		}
	}
}

func TestChunksShortText(t *testing.T) {
	chunks := Chunks("one sentence", 4096)
	if len(chunks) != 1 || chunks[0] != "one sentence" {
		t.Fatalf("chunks = %v", chunks)
	}
}

func TestChunksNeverDropsSentences(t *testing.T) {
	text := "First sentence. Second sentence. Third sentence."
	chunks := Chunks(text, 100)
	joined := strings.Join(chunks, " ")
	if !strings.Contains(joined, "First") || !strings.Contains(joined, "Third") {
		t.Fatalf("chunks = %v", chunks)
	}
}

func TestChunksKeepsUnpunctuatedTail(t *testing.T) {
	prefix := strings.Repeat("A sentence ends here. ", 60)
	text := prefix + "and a tail with no terminal punctuation at all"
	chunks := Chunks(text, 150)
	joined := strings.Join(chunks, " ")
	if !strings.Contains(joined, "a tail with no terminal punctuation at all") {
		t.Fatalf("unpunctuated tail lost: %q", chunks)
	}
	if total := strings.Fields(joined); len(total) != len(strings.Fields(text)) {
		t.Fatalf("word count mismatch: text=%d chunks=%d", len(strings.Fields(text)), len(total))
	}
}

func TestChunksPreserveAllWords(t *testing.T) {
	text := strings.Repeat("This is a sentence for the chunker test. ", 50) + "and a final tail"
	for _, c := range Chunks(text, 150) {
		if len(c) > 150 {
			t.Fatalf("chunk over limit: %d chars", len(c))
		}
	}
	joined := strings.Join(Chunks(text, 150), " ")
	if total := len(strings.Fields(joined)); total != len(strings.Fields(text)) {
		t.Fatalf("dropped words: text=%d chunks=%d", len(strings.Fields(text)), total)
	}
}

func TestChunksKeepsSpaceBetweenSentences(t *testing.T) {
	text := strings.Repeat("First sentence. Second sentence. Third sentence. ", 10)
	chunks := Chunks(text, 150)
	for _, c := range chunks {
		// a chunk holding more than one sentence must have a space between them
		if strings.Count(c, ".") > 1 && !strings.Contains(c, ". ") {
			t.Fatalf("sentences lost their separator: %q", c)
		}
	}
}

func TestChunksDefaultLimitIsConservative(t *testing.T) {
	text := strings.Repeat("This is a sentence. ", 300)
	chunks := Chunks(text, 0)
	if len(chunks) < 2 {
		t.Fatalf("chunks = %d", len(chunks))
	}
	for _, c := range chunks {
		if len(c) > DefaultMaxChars {
			t.Fatalf("chunk over default limit: %d chars", len(c))
		}
	}
}

func TestChunksHardSplit(t *testing.T) {
	// a single very long sentence with no terminal mark must be hard-split
	text := strings.Repeat("word ", 120) // ~600 chars, no punctuation
	chunks := Chunks(text, 100)
	for _, c := range chunks {
		if len(c) > 100 {
			t.Fatalf("chunk over limit: %d chars", len(c))
		}
	}
	joined := strings.Join(chunks, " ")
	if len(strings.Fields(joined)) != len(strings.Fields(text)) {
		t.Fatalf("hard-split dropped words")
	}
}
