package media

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
)

func TestCreatePendingInlineHonorsCanceledContext(t *testing.T) {
	svc, store := newTestService(t)
	noteID := covmediaCreateNote(t, svc, "canceled pending upload")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, _, err := svc.CreatePendingInline(ctx, noteID, "pending.bin", "application/octet-stream", strings.NewReader("payload"))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context.Canceled", err)
	}
	var fileCount int
	if err := svc.DB.QueryRow(`SELECT COUNT(*) FROM files`).Scan(&fileCount); err != nil {
		t.Fatalf("count files: %v", err)
	}
	if fileCount != 0 {
		t.Fatalf("file count = %d, want 0 after canceled create", fileCount)
	}
	store.mu.Lock()
	objectCount := len(store.objects)
	store.mu.Unlock()
	if objectCount != 0 {
		t.Fatalf("object count = %d, want 0 after canceled create", objectCount)
	}
}

func TestFileReadsHonorCanceledContext(t *testing.T) {
	cases := map[string]struct {
		run func(context.Context, *Service, io.Writer) error
	}{
		// CanReadFile must not perform a detached ownership/record lookup and
		// then report an ordinary missing file after its caller was canceled.
		"can read": {
			run: func(ctx context.Context, svc *Service, _ io.Writer) error {
				_, err := svc.CanReadFile(ctx, 999999)
				return err
			},
		},
		// ReadFile must likewise stop at the context-aware record load before
		// cache, replica, or plaintext-writer side effects.
		"read file": {
			run: func(ctx context.Context, svc *Service, w io.Writer) error {
				_, err := svc.ReadFile(ctx, 999999, w)
				return err
			},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			svc, _ := newTestService(t)
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			var out bytes.Buffer
			if err := tc.run(ctx, svc, &out); !errors.Is(err, context.Canceled) {
				t.Fatalf("error = %v, want context.Canceled", err)
			}
			if out.Len() != 0 {
				t.Fatalf("writer received %d bytes after cancellation", out.Len())
			}
		})
	}
}
