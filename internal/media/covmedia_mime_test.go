package media

// Coverage tests for mime.go and the MIME classifiers in types.go.

import (
	"bytes"
	"testing"
)

// covmediaFTYP builds a minimal 12-byte ISO-BMFF header: size[4] | "ftyp" | brand[4].
func covmediaFTYP(brand string) []byte {
	b := make([]byte, 12)
	b[3] = 24 // size (big-endian, value irrelevant for sniffing)
	copy(b[4:8], "ftyp")
	copy(b[8:12], brand)
	return b
}

func TestCovmediaDetectMIME(t *testing.T) {
	pngHeader := []byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A}
	riff := func(tag string) []byte {
		b := make([]byte, 12)
		copy(b[0:4], "RIFF")
		copy(b[8:12], tag)
		return b
	}

	tests := []struct {
		name string
		data []byte
		want string
	}{
		{"empty input", nil, "application/octet-stream"},
		{"html doctype", []byte("<!DOCTYPE html><html><body>"), "text/html"},
		{"html tag uppercase, leading whitespace", []byte("   <HTML lang=\"en\">"), "text/html"},
		{"xml with svg", []byte(`<?xml version="1.0"?><svg xmlns="http://www.w3.org/2000/svg"/>`), "image/svg+xml"},
		{"svg prefix", []byte(`<svg xmlns="http://www.w3.org/2000/svg"></svg>`), "image/svg+xml"},
		{"svg contained anywhere", []byte("garbage prefix <svg will be found"), "image/svg+xml"},
		{"xml without svg", []byte(`<?xml version="1.0"?><root/>`), "application/xml"},
		{"jpeg", []byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10}, "image/jpeg"},
		{"jpeg 3-byte prefix falls back to sniffing", []byte{0xFF, 0xD8, 0xFF}, "image/jpeg"},
		{"png", pngHeader, "image/png"},
		{"png short prefix is not enough", []byte{0x89, 0x50, 0x4E}, "text/plain"},
		{"gif", []byte("GIF89a\x01\x00\x01\x00"), "image/gif"},
		{"webp", riff("WEBP"), "image/webp"},
		{"webm (RIFF/WEBM)", riff("WEBM"), "video/webm"},
		{"wav (RIFF/WAVE)", riff("WAVE"), "audio/wav"},
		{"riff unknown tag", riff("XXXX"), "application/octet-stream"},
		{"pdf", []byte("%PDF-1.7\n"), "application/pdf"},
		{"mp4 brand M4A is audio", covmediaFTYP("M4A "), "audio/mp4"},
		{"mp4 brand M4B is audio", covmediaFTYP("M4B "), "audio/mp4"},
		{"mp4 brand mp41 is audio", covmediaFTYP("mp41"), "audio/mp4"},
		{"mp4 brand mp42 is audio", covmediaFTYP("mp42"), "audio/mp4"},
		{"mp4 brand isom is audio", covmediaFTYP("isom"), "audio/mp4"},
		{"mp4 brand avc1 is video container", covmediaFTYP("avc1"), "application/mp4"},
		{"mp4 brand unknown", covmediaFTYP("zzzz"), "application/mp4"},
		{"ftyp too short for brand", []byte("....ftyp"), "text/plain"},
		{"ogg", []byte("OggS\x00\x02"), "audio/ogg"},
		{"flac", []byte("fLaC\x00\x00"), "audio/flac"},
		{"id3 tagged mpeg", []byte("ID3\x04\x00\x00\x00"), "audio/mpeg"},
		{"mpeg frame sync", []byte{0xFF, 0xFB, 0x90, 0x00}, "audio/mpeg"},
		{"mpeg frame sync variant", []byte{0xFF, 0xE3, 0x00, 0x00}, "audio/mpeg"},
		{"zip", []byte("PK\x03\x04\x00\x00"), "application/zip"},
		{"plain text fallback", []byte("hello world, this is plain text"), "text/plain"},
		{"binary fallback", []byte{0x00, 0x01, 0x02, 0x03, 0x04}, "application/octet-stream"},
		{
			"input truncated to 512 bytes before sniffing",
			append(append([]byte{}, pngHeader...), make([]byte, 600)...),
			"image/png",
		},
		{
			"html beyond the 512-byte sniff window is not seen",
			append(bytes.Repeat([]byte(" "), 600), []byte("<html>")...),
			"text/plain",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := DetectMIME(tt.data); got != tt.want {
				t.Errorf("DetectMIME(%d bytes) = %q, want %q", len(tt.data), got, tt.want)
			}
		})
	}
}

func TestCovmediaDetectMP4MIME(t *testing.T) {
	for _, brand := range []string{"M4A ", "M4B ", "mp41", "mp42", "isom"} {
		if got := detectMP4MIME([]byte(brand)); got != "audio/mp4" {
			t.Errorf("detectMP4MIME(%q) = %q, want audio/mp4", brand, got)
		}
	}
	for _, brand := range []string{"avc1", "dash", "zzz", ""} {
		if got := detectMP4MIME([]byte(brand)); got != "application/mp4" {
			t.Errorf("detectMP4MIME(%q) = %q, want application/mp4", brand, got)
		}
	}
}

func TestCovmediaMIMEClassifiers(t *testing.T) {
	imageCases := map[string]bool{
		"image/jpeg": true, "image/png": true, "image/gif": true, "image/webp": true,
		"image/svg+xml": false, "image/bmp": false, "text/plain": false, "": false,
	}
	for mime, want := range imageCases {
		if got := IsSafeInlineImage(mime); got != want {
			t.Errorf("IsSafeInlineImage(%q) = %v, want %v", mime, got, want)
		}
		if got := IsImage(mime); got != want {
			t.Errorf("IsImage(%q) = %v, want %v", mime, got, want)
		}
	}

	videoCases := map[string]bool{
		"video/mp4": true, "video/webm": true, "video/ogg": true,
		"video/quicktime": false, "audio/mpeg": false, "application/mp4": false, "": false,
	}
	for mime, want := range videoCases {
		if got := IsSafeInlineVideo(mime); got != want {
			t.Errorf("IsSafeInlineVideo(%q) = %v, want %v", mime, got, want)
		}
		if got := IsVideo(mime); got != want {
			t.Errorf("IsVideo(%q) = %v, want %v", mime, got, want)
		}
	}

	audioCases := map[string]bool{
		"audio/mpeg": true, "audio/wav": true, "audio/ogg": true, "audio/mp4": true,
		"audio/webm": true, "audio/flac": true, "audio/aac": true,
		"audio/mp3": false, "video/mp4": false, "text/plain": false, "": false,
	}
	for mime, want := range audioCases {
		if got := IsAudio(mime); got != want {
			t.Errorf("IsAudio(%q) = %v, want %v", mime, got, want)
		}
	}

	inlineCases := map[string]bool{
		"image/png": true, "audio/mpeg": true, "video/mp4": true,
		"image/svg+xml": false, "application/pdf": false, "text/plain": false, "": false,
	}
	for mime, want := range inlineCases {
		if got := AllowsInline(mime); got != want {
			t.Errorf("AllowsInline(%q) = %v, want %v", mime, got, want)
		}
	}
}
