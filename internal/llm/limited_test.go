package llm

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestReadLimitedMediaResponseExactAndOversize(t *testing.T) {
	data, err := readLimitedMediaResponse(strings.NewReader("abcd"), 4)
	if err != nil || string(data) != "abcd" {
		t.Fatalf("exact-limit body = %q, %v", data, err)
	}
	data, err = readLimitedMediaResponse(strings.NewReader("abcde"), 4)
	if err == nil || !strings.Contains(err.Error(), "exceeds limit of 4 bytes") || data != nil {
		t.Fatalf("oversize body = %q, %v", data, err)
	}
}

func TestMediaClientsRejectOversizeResponses(t *testing.T) {
	ocrCall := func(baseURL string) error {
		client := &OCRClient{BaseURL: baseURL, Model: "ocr", http: &http.Client{}}
		_, err := client.RunOCR([]byte{0})
		return err
	}
	sttCall := func(baseURL string) error {
		client := &STTClient{BaseURL: baseURL, Model: "stt", http: &http.Client{}}
		_, err := client.RunSTT([]byte("audio"), "audio.wav")
		return err
	}

	tests := []struct {
		name       string
		status     int
		body       string
		call       func(string) error
		wantStatus string
	}{
		{
			name:   "OCR success body",
			status: http.StatusOK,
			body:   `{"choices":[{"message":{"content":"` + strings.Repeat("x", int(maxMediaResponseBytes)) + `"}}]}`,
			call:   ocrCall,
		},
		{
			name:   "STT success body",
			status: http.StatusOK,
			body:   `{"text":"` + strings.Repeat("x", int(maxMediaResponseBytes)) + `"}`,
			call:   sttCall,
		},
		{
			name:       "OCR error body",
			status:     http.StatusInternalServerError,
			body:       strings.Repeat("x", int(maxMediaErrorResponseBytes)+1),
			call:       ocrCall,
			wantStatus: "500",
		},
		{
			name:       "STT error body",
			status:     http.StatusInternalServerError,
			body:       strings.Repeat("x", int(maxMediaErrorResponseBytes)+1),
			call:       sttCall,
			wantStatus: "500",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tt.status)
				_, _ = w.Write([]byte(tt.body))
			}))
			defer server.Close()

			err := tt.call(server.URL)
			if err == nil || !strings.Contains(err.Error(), "exceeds limit") {
				t.Fatalf("error = %v, want response size limit", err)
			}
			if tt.wantStatus != "" && !strings.Contains(err.Error(), tt.wantStatus) {
				t.Fatalf("error = %v, want status %s", err, tt.wantStatus)
			}
			if len(err.Error()) > int(maxMediaErrorResponseBytes)+256 {
				t.Fatalf("error contains an unbounded response body: %d bytes", len(err.Error()))
			}
		})
	}
}
