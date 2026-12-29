package media

// Edge-case tests for sttchunk.go: merge overlap thresholds, chained merges,
// and the ffprobe/ffmpeg error paths (deterministic with or without the
// binaries on PATH — a missing binary surfaces the same error branch).

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCovmediaSTTMergeOverlapThresholds(t *testing.T) {
	tests := []struct {
		name string
		prev []string
		next []string
		want int
	}{
		{"exact threshold of 4", []string{"a", "b", "c", "d"}, []string{"a", "b", "c", "d", "e"}, 4},
		{"below threshold keeps everything", []string{"a", "b", "c"}, []string{"a", "b", "c", "d"}, 0},
		{"largest overlap wins", []string{"x", "a", "b", "c", "d"}, []string{"a", "b", "c", "d", "y"}, 4},
		{"empty prev", nil, []string{"a", "b", "c", "d"}, 0},
		{"empty next", []string{"a", "b", "c", "d"}, nil, 0},
		{"no overlap", []string{"a", "b", "c", "d"}, []string{"w", "x", "y", "z"}, 0},
		{"normalization ignores case and punctuation", []string{"Hello,", "WORLD.", "foo", "bar"}, []string{"hello", "world", "foo", "bar", "baz"}, 4},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := sttMergeOverlap(tt.prev, tt.next); got != tt.want {
				t.Errorf("sttMergeOverlap(%v, %v) = %d, want %d", tt.prev, tt.next, got, tt.want)
			}
		})
	}
}

func TestCovmediaMergeTranscriptionsChained(t *testing.T) {
	// Three chunks where each adjacent pair overlaps by >= 4 words.
	parts := []string{
		"a b c d e f",
		"c d e f g h",
		"e f g h i j",
	}
	want := "a b c d e f g h i j"
	if got := mergeTranscriptions(parts); got != want {
		t.Errorf("mergeTranscriptions = %q, want %q", got, want)
	}

	// Empty parts around a real part.
	if got := mergeTranscriptions([]string{"", "a b c d", ""}); got != "a b c d" {
		t.Errorf("mergeTranscriptions with empty parts = %q", got)
	}

	// A 2-word overlap is below the threshold and must be kept verbatim.
	if got := mergeTranscriptions([]string{"one two three four", "three four five six"}); got != "one two three four three four five six" {
		t.Errorf("below-threshold overlap must not dedupe, got %q", got)
	}
}

func TestCovmediaProbeAudioDurationErrors(t *testing.T) {
	ctx := context.Background()

	// Nonexistent input: ffprobe (or the exec itself, when ffprobe is
	// absent) fails.
	_, err := probeAudioDuration(ctx, filepath.Join(t.TempDir(), "missing.wav"))
	if err == nil || !strings.Contains(err.Error(), "probe duration") {
		t.Errorf("err = %v, want 'probe duration'", err)
	}

	// A text file is not probeable audio.
	textPath := filepath.Join(t.TempDir(), "not-audio.wav")
	if err := os.WriteFile(textPath, []byte("this is not audio at all"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = probeAudioDuration(ctx, textPath)
	if err == nil || !strings.Contains(err.Error(), "probe duration") {
		t.Errorf("err = %v, want 'probe duration'", err)
	}
}

// TestCovmediaProbeAudioDurationUnparseableOutput pins the ParseFloat error
// branch with a fake ffprobe earlier in PATH that prints a non-number.
func TestCovmediaProbeAudioDurationUnparseableOutput(t *testing.T) {
	binDir := t.TempDir()
	fakeFFprobe := filepath.Join(binDir, "ffprobe")
	if err := os.WriteFile(fakeFFprobe, []byte("#!/bin/sh\necho N/A\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	srcPath := filepath.Join(t.TempDir(), "in.wav")
	if err := os.WriteFile(srcPath, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := probeAudioDuration(context.Background(), srcPath)
	if err == nil || !strings.Contains(err.Error(), "probe duration") {
		t.Errorf("err = %v, want 'probe duration' parse failure", err)
	}
}

func TestCovmediaCutAudioChunkError(t *testing.T) {
	// Nonexistent source: ffmpeg (or the exec itself) fails.
	dir := t.TempDir()
	err := cutAudioChunk(context.Background(), filepath.Join(dir, "missing.wav"), filepath.Join(dir, "out.wav"), 0, 30)
	if err == nil || !strings.Contains(err.Error(), "cut chunk") {
		t.Errorf("err = %v, want 'cut chunk'", err)
	}
}

func TestCovmediaSTTChunkWindowsBoundaries(t *testing.T) {
	// Exactly at the boundary: one full window.
	wins := collectSTTChunkWindows(30)
	if len(wins) != 1 || wins[0] != (sttChunkWindow{0, 30}) {
		t.Errorf("collectSTTChunkWindows(30) = %v", wins)
	}
	// Just past it: a full window plus a 3-second-overlap tail.
	wins = collectSTTChunkWindows(30.5)
	if len(wins) != 2 || wins[0] != (sttChunkWindow{0, 30}) || wins[1] != (sttChunkWindow{27, 3.5}) {
		t.Errorf("collectSTTChunkWindows(30.5) = %v", wins)
	}
	// Exactly two steps: second window ends exactly at the duration.
	wins = collectSTTChunkWindows(57)
	if len(wins) != 3 || wins[2] != (sttChunkWindow{54, 3}) {
		t.Errorf("collectSTTChunkWindows(57) = %v", wins)
	}
}
