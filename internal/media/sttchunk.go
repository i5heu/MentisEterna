package media

import (
	"context"
	"fmt"
	"math"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"unicode"
)

const (
	sttChunkSeconds        = 30.0
	sttChunkOverlapSeconds = 3.0
	// Minimum overlapping words (after normalization) required before the
	// merger dedupes; prevents collapsing on short common phrases. A 3-second
	// overlap carries roughly 5-9 words at common speech rates, so a match of
	// at least 4 normalized words is a strong signal the model transcribed the
	// same audio in both chunks.
	sttChunkMinOverlapWords = 4
)

type sttChunkWindow struct {
	Start  float64 // seconds from file start
	Length float64 // seconds, clamped to remaining file duration
}

// sttChunkWindowAt returns chunk i of a duration split into 30-second windows
// overlapping by 3 seconds: chunk i covers [i*27, i*27+30) clamped to duration.
// Computing one window at a time keeps a forged huge duration from allocating a
// proportional slice before ffmpeg gets a chance to reject the input.
func sttChunkWindowAt(duration float64, index int) (sttChunkWindow, bool) {
	if index < 0 || math.IsNaN(duration) || math.IsInf(duration, 0) || duration < 0 {
		return sttChunkWindow{}, false
	}
	if duration <= sttChunkSeconds {
		if index != 0 {
			return sttChunkWindow{}, false
		}
		return sttChunkWindow{0, duration}, true
	}
	start := float64(index) * (sttChunkSeconds - sttChunkOverlapSeconds)
	if start >= duration {
		return sttChunkWindow{}, false
	}
	return sttChunkWindow{start, math.Min(sttChunkSeconds, duration-start)}, true
}

// sttChunkAvailable reports whether both ffmpeg and ffprobe are on PATH, the
// prerequisites for chunked transcription. Without them transcription falls
// back to whole-file requests.
func sttChunkAvailable() bool {
	_, ffmpegErr := exec.LookPath("ffmpeg")
	_, ffprobeErr := exec.LookPath("ffprobe")
	return ffmpegErr == nil && ffprobeErr == nil
}

// probeAudioDuration reads the format duration of srcPath via ffprobe.
func probeAudioDuration(ctx context.Context, srcPath string) (float64, error) {
	cmd := exec.CommandContext(ctx, "ffprobe",
		"-v", "error",
		"-show_entries", "format=duration",
		"-of", "default=noprint_wrappers=1:nokey=1",
		srcPath,
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return 0, fmt.Errorf("stt: probe duration: %w\n%s", err, string(out))
	}
	dur, err := parseSTTDuration(string(out))
	if err != nil {
		return 0, fmt.Errorf("stt: probe duration: %w", err)
	}
	// Plausibility check against the file's byte size: a container-declared
	// duration far beyond what the bytes can carry is forged metadata
	// (live-proven: a 0.2 s file declaring 1,000,000 s drove ~37,000
	// ffmpeg+STT iterations). Even the lowest real speech codecs need well
	// over 25 bytes/second; the flat grace covers header-only tiny files.
	if info, statErr := os.Stat(srcPath); statErr == nil && info.Size() >= 0 {
		maxPlausible := float64(info.Size())/25 + 300
		if dur > maxPlausible {
			return 0, fmt.Errorf("stt: probed duration %.1fs is implausible for a %d-byte file (forged container metadata?)", dur, info.Size())
		}
	}
	return dur, nil
}

func parseSTTDuration(output string) (float64, error) {
	raw := strings.TrimSpace(output)
	duration, err := strconv.ParseFloat(raw, 64)
	if err != nil {
		return 0, err
	}
	if math.IsNaN(duration) || math.IsInf(duration, 0) || duration < 0 {
		return 0, fmt.Errorf("invalid audio duration %q", raw)
	}
	return duration, nil
}

// cutAudioChunk extracts [start, start+length) from srcPath as mono 16 kHz
// 16-bit PCM WAV at outPath (the whisper-standard input format; the .wav
// extension drives the STT multipart filename).
func cutAudioChunk(ctx context.Context, srcPath, outPath string, start, length float64) error {
	cmd := exec.CommandContext(ctx, "ffmpeg",
		"-y",
		"-ss", fmt.Sprintf("%.3f", start),
		"-t", fmt.Sprintf("%.3f", length),
		"-i", srcPath,
		"-ac", "1", "-ar", "16000", "-c:a", "pcm_s16le",
		outPath,
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("stt: cut chunk at %.3fs: %w\n%s", start, err, string(out))
	}
	return nil
}

// normalizeWord lowercases w and keeps only letter/digit runes, so "Hello,"
// and "hello" compare equal.
func normalizeWord(w string) string {
	var b strings.Builder
	b.Grow(len(w))
	for _, r := range strings.ToLower(w) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// sttMergeOverlap returns the largest k such that the last k words of prev
// (normalized) equal the first k words of next (normalized). k must be at
// least sttChunkMinOverlapWords; 0 is returned when no overlap meets the
// threshold.
func sttMergeOverlap(prev, next []string) int {
	maxK := len(prev)
	if len(next) < maxK {
		maxK = len(next)
	}
	for k := maxK; k >= sttChunkMinOverlapWords; k-- {
		match := true
		for j := range k {
			if normalizeWord(prev[len(prev)-k+j]) != normalizeWord(next[j]) {
				match = false
				break
			}
		}
		if match {
			return k
		}
	}
	return 0
}

// mergeTranscriptions concatenates per-chunk transcripts, dropping the
// overlapping tail of each chunk when the next chunk repeats it (deterministic
// normalized word match only; differing overlaps are kept, joined by spaces).
func mergeTranscriptions(parts []string) string {
	text, _ := mergeTranscriptionsWithLimit(parts, int(^uint(0)>>1))
	return text
}

// sttTranscriptMerger incrementally deduplicates chunk overlaps and retains at
// most maxBytes of transcript, so long audio does not accumulate every model
// response before the final cap is applied.
type sttTranscriptMerger struct {
	words     []string
	byteLen   int
	maxBytes  int
	truncated bool
}

func (m *sttTranscriptMerger) Add(part string) {
	if m.truncated {
		return
	}
	nextWords := strings.Fields(part)
	nextWords = nextWords[sttMergeOverlap(m.words, nextWords):]
	for _, word := range nextWords {
		additional := len(word)
		if len(m.words) > 0 {
			additional++ // joining space
		}
		if additional > m.maxBytes-m.byteLen {
			m.truncated = true
			return
		}
		m.words = append(m.words, word)
		m.byteLen += additional
	}
}

func (m *sttTranscriptMerger) Text() (string, bool) {
	text := strings.Join(m.words, " ")
	text, capped := capExtractedText(text, m.maxBytes)
	return text, m.truncated || capped
}

// mergeTranscriptionsWithLimit is mergeTranscriptions with a byte bound on the
// retained transcript. It stops before appending a word that would cross the
// limit, so merging long audio never builds an unbounded word slice.
func mergeTranscriptionsWithLimit(parts []string, maxBytes int) (string, bool) {
	if maxBytes <= 0 {
		return "", true
	}
	merger := sttTranscriptMerger{maxBytes: maxBytes}
	for _, part := range parts {
		merger.Add(part)
	}
	return merger.Text()
}
