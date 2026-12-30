package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/i5heu/MentisEterna/internal/config"
	"github.com/i5heu/MentisEterna/internal/jobs"
	"github.com/i5heu/MentisEterna/internal/llm"
)

// Task-level proof that canceling the framework ctx aborts a real in-flight
// LLM HTTP request (production *llm.EmbeddingClient / *llm.ChatClient against
// a channel-controlled httptest server), not only the step boundaries.

// httpAbortProbe parks each request until the test releases it, then writes
// a canned valid response. While parked it has written nothing, so a task
// that returns before the release must have had its HTTP request aborted by
// the canceled ctx.
type httpAbortProbe struct {
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func newHTTPAbortProbeServer(t *testing.T) (*httptest.Server, *httpAbortProbe) {
	t.Helper()
	p := &httpAbortProbe{
		started: make(chan struct{}, 1),
		release: make(chan struct{}),
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.started <- struct{}{}
		<-p.release
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/embeddings") {
			_, _ = io.WriteString(w, `{"data":[{"embedding":[0.1,0.2,0.3]}]}`)
			return
		}
		_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"canned-title"}}]}`)
	}))
	t.Cleanup(func() {
		p.releaseHandler()
		srv.Close()
	})
	return srv, p
}

func (p *httpAbortProbe) releaseHandler() {
	p.once.Do(func() { close(p.release) })
}

// awaitSignal waits on ch with a watchdog so a regression fails instead of
// hanging the suite. The watchdog is not synchronization: in the passing
// case the signal arrives immediately.
func awaitSignal(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(10 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}

func TestSyncEmbeddingTaskCancelAbortsInFlightHTTPRequest(t *testing.T) {
	config.Reset()
	t.Cleanup(config.Reset)
	s, d := newCancellationTestServer(t)
	if !d.VSSAvailable() {
		t.Skip("sqlite-vec extension not available (vec0 missing)")
	}
	note := helperCreateNote(t, s, "HTTP cancel", "first paragraph\n\nsecond paragraph", nil)

	srv, probe := newHTTPAbortProbeServer(t)
	client := llm.NewEmbeddingClient()
	client.BaseURL = srv.URL
	client.Model = "embed-model"
	client.ExpectedDim = 3 // the probe server returns 3-dimension toy vectors
	s.llm = client

	ctx, cancel := context.WithCancel(context.Background())
	errCh := runTaskAsync(func() (string, error) {
		return s.syncEmbeddingTask(ctx, &jobs.RunContext{DB: d.DB, Payload: []byte(fmt.Sprintf(`{"note_id":%d}`, note.ID))})
	})

	awaitSignal(t, probe.started, "embedding request to reach the server")
	cancel()

	// Why: the handler is still parked and has written no response, so the
	// only way the task can return here is the transport honoring the
	// canceled ctx — the in-flight HTTP request itself was aborted.
	select {
	case err := <-errCh:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("syncEmbeddingTask error = %v, want errors.Is(_, context.Canceled)", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("task still blocked on the parked HTTP handler after cancel — request not aborted")
	}
	probe.releaseHandler()

	// Why: the aborted run must not have written a partial index.
	var chunks int
	if err := d.QueryRow(`SELECT COUNT(*) FROM note_search_chunks WHERE note_id = ?`, note.ID).Scan(&chunks); err != nil {
		t.Fatalf("count chunks: %v", err)
	}
	if chunks != 0 {
		t.Errorf("chunk rows = %d, want 0 (aborted run must not persist an index)", chunks)
	}
}

func TestGenerateTitleTaskCancelAbortsInFlightHTTPRequest(t *testing.T) {
	config.Reset()
	t.Cleanup(config.Reset)
	s, d := newCancellationTestServer(t)
	note := helperCreateNote(t, s, "Original Title", "body", nil)

	srv, probe := newHTTPAbortProbeServer(t)
	s.titleClient = llm.NewChatClient(srv.URL, "title-model")

	ctx, cancel := context.WithCancel(context.Background())
	errCh := runTaskAsync(func() (string, error) {
		return s.generateTitleTask(ctx, &jobs.RunContext{DB: d.DB, Payload: []byte(fmt.Sprintf(`{"note_id":%d,"body":"body"}`, note.ID))})
	})

	awaitSignal(t, probe.started, "chat request to reach the server")
	cancel()

	select {
	case err := <-errCh:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("generateTitleTask error = %v, want errors.Is(_, context.Canceled)", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("task still blocked on the parked HTTP handler after cancel — request not aborted")
	}
	probe.releaseHandler()

	// Why: the aborted run must not have persisted the (never received)
	// title.
	var title string
	if err := d.QueryRow(`SELECT title FROM notes WHERE id = ?`, note.ID).Scan(&title); err != nil {
		t.Fatalf("load title: %v", err)
	}
	if title != "Original Title" {
		t.Errorf("stored title = %q, want %q (aborted run must not persist a title)", title, "Original Title")
	}
}
