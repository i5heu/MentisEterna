package searchindex

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
)

// Cancellation tests for the ctx-aware variants (LoadDocumentContext,
// ReplaceNoteIndexContext). All synchronization is channel-based: the
// blocking embedder parks the indexer mid-call until the test releases it,
// so no test relies on sleeps or timing.

// blockingEmbedder is a channel-controlled llm.Embedder: every call reports
// the text on called and then blocks until the test closes release. Closing
// release lets any further calls through immediately, so a buggy indexer
// that keeps embedding after cancellation is observed via callCount instead
// of deadlocking the test.
type blockingEmbedder struct {
	called  chan string
	release chan struct{}
	vec     []float64

	mu    sync.Mutex
	calls int
}

func newBlockingEmbedder() *blockingEmbedder {
	return &blockingEmbedder{
		called:  make(chan string, 64),
		release: make(chan struct{}),
		vec:     make([]float64, mockEmbeddingDim),
	}
}

func (b *blockingEmbedder) GenerateEmbedding(text string) ([]float64, error) {
	b.mu.Lock()
	b.calls++
	b.mu.Unlock()
	b.called <- text
	<-b.release
	return b.vec, nil
}

func (b *blockingEmbedder) callCount() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.calls
}

// canceledContext returns an already-canceled context.
func canceledContext() context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return ctx
}

// expiredContext returns a context whose deadline already passed, so
// ctx.Err() is context.DeadlineExceeded without any waiting.
func expiredContext() context.Context {
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Hour))
	// The deadline already passed, so the context is done with
	// DeadlineExceeded; cancel only releases resources and cannot change
	// ctx.Err() afterwards.
	cancel()
	return ctx
}

func TestLoadDocumentContextTerminated(t *testing.T) {
	d := openTestDB(t)
	id := insertNote(t, d, "Doc", nil)

	tests := map[string]struct {
		ctx  context.Context
		want error
	}{
		// Why: a run canceled before loading must stop at the first read
		// instead of loading a document the canceled run will never index.
		"canceled": {ctx: canceledContext(), want: context.Canceled},
		// Why: an expired deadline must surface context.DeadlineExceeded so
		// the jobs watchdog can apply its timeout handling.
		"deadline exceeded": {ctx: expiredContext(), want: context.DeadlineExceeded},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			if _, err := LoadDocumentContext(tc.ctx, d.DB, id); !errors.Is(err, tc.want) {
				t.Fatalf("LoadDocumentContext error = %v, want errors.Is(_, %v)", err, tc.want)
			}
		})
	}
}

func TestReplaceNoteIndexContextTerminated(t *testing.T) {
	// These tests assert on the vec0-backed tables created by the db
	// migrations; without the extension those tables do not exist.
	d := openTestDB(t)
	if !d.VSSAvailable() {
		t.Skip("sqlite-vec extension not available (vec0 missing)")
	}
	id := insertNote(t, d, "PreTerminated", nil)
	insertUpdate(t, d, id, "body paragraph", "")
	doc, err := LoadDocument(d.DB, id)
	if err != nil {
		t.Fatalf("LoadDocument: %v", err)
	}

	tests := map[string]struct {
		ctx  context.Context
		want error
	}{
		// Why: a canceled run must not embed a single chunk or write a
		// single row — side effects of a dead run corrupt the index.
		"canceled": {ctx: canceledContext(), want: context.Canceled},
		// Why: a timed-out run must report context.DeadlineExceeded and
		// likewise perform no embedding or writes.
		"deadline exceeded": {ctx: expiredContext(), want: context.DeadlineExceeded},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			embedder := &mockEmbedder{}
			if _, err := ReplaceNoteIndexContext(tc.ctx, d.DB, embedder, doc); !errors.Is(err, tc.want) {
				t.Fatalf("ReplaceNoteIndexContext error = %v, want errors.Is(_, %v)", err, tc.want)
			}
			if got := embedder.recordedCalls(); len(got) != 0 {
				t.Errorf("embedder calls = %q, want none for a terminated run", got)
			}
			if got := readChunks(t, d, id); len(got) != 0 {
				t.Errorf("chunk rows = %+v, want none for a terminated run", got)
			}
			if got := vectorRowCount(t, d, id); got != 0 {
				t.Errorf("vector rows = %d, want 0 for a terminated run", got)
			}
		})
	}
}

func TestReplaceNoteIndexContextCancelMidEmbedding(t *testing.T) {
	d := openTestDB(t)
	if !d.VSSAvailable() {
		t.Skip("sqlite-vec extension not available (vec0 missing)")
	}

	tests := map[string]struct {
		seedExisting bool
	}{
		// Why: a run canceled mid-embedding on a never-indexed note must
		// leave zero chunk/vector rows — a partial index would return
		// incomplete search results as if they were complete.
		"fresh note writes no partial index": {seedExisting: false},
		// Why: a canceled re-index must not destroy the previous index: the
		// delete+insert happens only inside the final transaction, which a
		// canceled run never reaches.
		"existing index survives canceled reindex": {seedExisting: true},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			id := insertNote(t, d, "CancelTarget", nil)
			insertUpdate(t, d, id, "first paragraph\n\nsecond paragraph\n\nthird paragraph", "")
			doc, err := LoadDocument(d.DB, id)
			if err != nil {
				t.Fatalf("LoadDocument: %v", err)
			}
			if tc.seedExisting {
				if _, err := ReplaceNoteIndex(d.DB, &mockEmbedder{}, doc); err != nil {
					t.Fatalf("seed ReplaceNoteIndex: %v", err)
				}
			}
			beforeChunks := readChunks(t, d, id)
			beforeVectors := vectorRowCount(t, d, id)

			embedder := newBlockingEmbedder()
			ctx, cancel := context.WithCancel(context.Background())
			errCh := make(chan error, 1)
			go func() {
				_, err := ReplaceNoteIndexContext(ctx, d.DB, embedder, doc)
				errCh <- err
			}()

			<-embedder.called // first chunk embedding is in flight
			cancel()
			close(embedder.release)

			if err := <-errCh; !errors.Is(err, context.Canceled) {
				t.Fatalf("ReplaceNoteIndexContext error = %v, want context.Canceled", err)
			}
			// Why: exactly one embedding call proves the run stopped at the
			// cancellation instead of embedding the remaining chunks.
			if got := embedder.callCount(); got != 1 {
				t.Errorf("embedder calls = %d, want 1 (no further chunks after cancel)", got)
			}
			if got := readChunks(t, d, id); !cmp.Equal(got, beforeChunks) {
				t.Errorf("chunk rows changed by canceled run (-want +got):\n%s", cmp.Diff(beforeChunks, got))
			}
			if got := vectorRowCount(t, d, id); got != beforeVectors {
				t.Errorf("vector rows = %d, want %d (unchanged by canceled run)", got, beforeVectors)
			}
		})
	}
}
