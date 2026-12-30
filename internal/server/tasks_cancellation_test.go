package server

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/i5heu/MentisEterna/internal/db"
	"github.com/i5heu/MentisEterna/internal/jobs"
	"github.com/i5heu/MentisEterna/internal/llm"
	"github.com/i5heu/MentisEterna/pkg/notetype"
	"pgregory.net/rapid"
)

// Cancellation/timeout enforcement tests for the job task bridge (tasks.go,
// subtasks.go). Every fake is channel-controlled: the task under test parks
// inside the fake LLM call until the test cancels the run context and then
// releases the fake, so the tests are fully deterministic — no sleeps, no
// timing assumptions.

// cancelTestEmbedder is a channel-controlled llm.Embedder. Each call signals
// called and then blocks until the test closes release; closing release lets
// any further calls through immediately, so a task that keeps working after
// cancellation is caught by callCount instead of deadlocking the test.
type cancelTestEmbedder struct {
	called  chan struct{}
	release chan struct{}
	vec     []float64

	mu    sync.Mutex
	calls int
}

func newCancelTestEmbedder() *cancelTestEmbedder {
	return &cancelTestEmbedder{
		called:  make(chan struct{}, 64),
		release: make(chan struct{}),
		vec:     make([]float64, mockEmbeddingDim),
	}
}

func (e *cancelTestEmbedder) GenerateEmbedding(string) ([]float64, error) {
	e.mu.Lock()
	e.calls++
	e.mu.Unlock()
	e.called <- struct{}{}
	<-e.release
	return e.vec, nil
}

func (e *cancelTestEmbedder) callCount() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.calls
}

// cancelTestGenerator is a channel-controlled llm.Generator (title client).
type cancelTestGenerator struct {
	called  chan struct{}
	release chan struct{}
	title   string

	mu    sync.Mutex
	calls int
}

func newCancelTestGenerator(title string) *cancelTestGenerator {
	return &cancelTestGenerator{
		called:  make(chan struct{}, 64),
		release: make(chan struct{}),
		title:   title,
	}
}

func (g *cancelTestGenerator) GenerateTitle(string) (string, error) {
	g.mu.Lock()
	g.calls++
	g.mu.Unlock()
	g.called <- struct{}{}
	<-g.release
	return g.title, nil
}

func (g *cancelTestGenerator) callCount() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.calls
}

// cancelTestAutoTagger is a channel-controlled llm.AutoTagger.
type cancelTestAutoTagger struct {
	called     chan struct{}
	release    chan struct{}
	suggestion llm.AutoTagSuggestion

	mu    sync.Mutex
	calls int
}

func newCancelTestAutoTagger(suggestion llm.AutoTagSuggestion) *cancelTestAutoTagger {
	return &cancelTestAutoTagger{
		called:     make(chan struct{}, 64),
		release:    make(chan struct{}),
		suggestion: suggestion,
	}
}

func (g *cancelTestAutoTagger) SuggestTags(llm.AutoTagSuggestionInput) (llm.AutoTagSuggestion, error) {
	g.mu.Lock()
	g.calls++
	g.mu.Unlock()
	g.called <- struct{}{}
	<-g.release
	return g.suggestion, nil
}

func (g *cancelTestAutoTagger) callCount() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.calls
}

// cancelTestSubTaskGen is a channel-controlled llm.SubTaskGenerator.
type cancelTestSubTaskGen struct {
	called     chan struct{}
	release    chan struct{}
	suggestion llm.SubTaskSuggestion

	mu    sync.Mutex
	calls int
}

func newCancelTestSubTaskGen(suggestion llm.SubTaskSuggestion) *cancelTestSubTaskGen {
	return &cancelTestSubTaskGen{
		called:     make(chan struct{}, 64),
		release:    make(chan struct{}),
		suggestion: suggestion,
	}
}

func (g *cancelTestSubTaskGen) GenerateSubTasks(llm.SubTaskGenerationInput) (llm.SubTaskSuggestion, error) {
	g.mu.Lock()
	g.calls++
	g.mu.Unlock()
	g.called <- struct{}{}
	<-g.release
	return g.suggestion, nil
}

func (g *cancelTestSubTaskGen) callCount() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.calls
}

// newCancellationTestServer opens an in-memory DB and a Server with NO LLM
// clients wired, so creating test notes enqueues no LLM-backed jobs. Tests
// assign their channel-controlled fakes to the server fields afterwards;
// no background worker can then reach the fakes except the task under test.
func newCancellationTestServer(t *testing.T) (*Server, *db.DB) {
	t.Helper()
	d, err := db.OpenInMemory()
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })
	return New(d, ":0", nil, nil, nil, nil, nil, nil), d
}

// runTaskAsync starts a task in a goroutine and returns a channel that
// receives its error exactly once.
func runTaskAsync(task func() (string, error)) chan error {
	errCh := make(chan error, 1)
	go func() {
		_, err := task()
		errCh <- err
	}()
	return errCh
}

// alreadyCanceledCtx returns a context canceled before the task starts.
func alreadyCanceledCtx() context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return ctx
}

// alreadyExpiredCtx returns a context whose deadline already passed, so
// ctx.Err() is context.DeadlineExceeded without any waiting.
func alreadyExpiredCtx() context.Context {
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Hour))
	// The deadline already passed, so the context is done with
	// DeadlineExceeded; cancel only releases resources and cannot change
	// ctx.Err() afterwards.
	cancel()
	return ctx
}

func TestTasksHonorTerminatedContext(t *testing.T) {
	s, d := newCancellationTestServer(t)
	note := helperCreateNote(t, s, "Terminated", "body", nil)

	// Wire the fakes only after note creation (see newCancellationTestServer).
	embedder := newCancelTestEmbedder()
	titleGen := newCancelTestGenerator("T")
	autoTagger := newCancelTestAutoTagger(llm.AutoTagSuggestion{})
	subtaskGen := newCancelTestSubTaskGen(llm.SubTaskSuggestion{})
	s.llm = embedder
	s.titleClient = titleGen
	s.autoTagger = autoTagger
	s.subtaskGen = subtaskGen

	notePayload := []byte(fmt.Sprintf(`{"note_id":%d}`, note.ID))

	terminations := map[string]struct {
		ctx  context.Context
		want error
	}{
		// Why: user cancel / server shutdown must surface context.Canceled
		// so the jobs worker finalizes the run as canceled, not errored.
		"canceled": {ctx: alreadyCanceledCtx(), want: context.Canceled},
		// Why: watchdog timeout must surface context.DeadlineExceeded so the
		// run is finalized as timed out with the real timeout message.
		"deadline exceeded": {ctx: alreadyExpiredCtx(), want: context.DeadlineExceeded},
	}

	tasks := map[string]struct {
		run       func(ctx context.Context) error
		callCount func() int // fake that must stay untouched; nil = no client involved
	}{
		// Why: a terminated vss_index run must stop before loading or
		// embedding the note document.
		"syncEmbeddingTask": {
			run: func(ctx context.Context) error {
				_, err := s.syncEmbeddingTask(ctx, &jobs.RunContext{DB: d.DB, Payload: notePayload})
				return err
			},
			callCount: embedder.callCount,
		},
		// Why: a terminated generate_title run must not call the title model.
		"generateTitleTask": {
			run: func(ctx context.Context) error {
				_, err := s.generateTitleTask(ctx, &jobs.RunContext{DB: d.DB, Payload: []byte(fmt.Sprintf(`{"note_id":%d,"body":"b"}`, note.ID))})
				return err
			},
			callCount: titleGen.callCount,
		},
		// Why: a terminated generate_auto_tags run must not call the tagger.
		"generateAutoTagsTask": {
			run: func(ctx context.Context) error {
				_, err := s.generateAutoTagsTask(ctx, &jobs.RunContext{DB: d.DB, Payload: notePayload})
				return err
			},
			callCount: autoTagger.callCount,
		},
		// Why: a terminated refresh_all_auto_tags run must not start
		// refreshing even the first note.
		"refreshAllAutoTagsTask": {
			run: func(ctx context.Context) error {
				_, err := s.refreshAllAutoTagsTask(ctx, &jobs.RunContext{DB: d.DB})
				return err
			},
			callCount: autoTagger.callCount,
		},
		// Why: a terminated generate_subtasks run must not call the planner.
		"generateSubTasksTask": {
			run: func(ctx context.Context) error {
				_, err := s.generateSubTasksTask(ctx, &jobs.RunContext{DB: d.DB, Payload: notePayload})
				return err
			},
			callCount: subtaskGen.callCount,
		},
		// Why: a terminated OCR-embedding run must not embed the OCR text.
		"syncOCREmbeddingTask": {
			run: func(ctx context.Context) error {
				_, err := s.syncOCREmbeddingTask(ctx, &jobs.RunContext{DB: d.DB, Payload: []byte(`{"file_id":1}`)})
				return err
			},
			callCount: embedder.callCount,
		},
		// Why: a terminated STT-embedding run must not embed the STT text.
		"syncSTTEmbeddingTask": {
			run: func(ctx context.Context) error {
				_, err := s.syncSTTEmbeddingTask(ctx, &jobs.RunContext{DB: d.DB, Payload: []byte(`{"file_id":1}`)})
				return err
			},
			callCount: embedder.callCount,
		},
		// Why: a terminated upload-janitor run must not start deleting
		// expired upload sessions (CleanupExpiredUploadSessions has no ctx
		// parameter, so the guard is the entry check).
		"cleanupExpiredUploadSessionsTask": {
			run: func(ctx context.Context) error {
				_, err := s.cleanupExpiredUploadSessionsTask(ctx, &jobs.RunContext{DB: d.DB})
				return err
			},
			callCount: nil,
		},
	}

	for taskName, task := range tasks {
		for termName, term := range terminations {
			t.Run(taskName+"/"+termName, func(t *testing.T) {
				if err := task.run(term.ctx); !errors.Is(err, term.want) {
					t.Fatalf("error = %v, want errors.Is(_, %v)", err, term.want)
				}
				if task.callCount != nil {
					// Why: zero client calls proves the terminated run never
					// reached its LLM backend — cancellation is real work
					// prevention, not just a job-row status change.
					if got := task.callCount(); got != 0 {
						t.Errorf("LLM client calls = %d, want 0 for a terminated run", got)
					}
				}
			})
		}
	}
}

func TestSyncEmbeddingTaskCancelMidEmbedding(t *testing.T) {
	s, d := newCancellationTestServer(t)
	if !d.VSSAvailable() {
		t.Skip("sqlite-vec extension not available (vec0 missing)")
	}
	note := helperCreateNote(t, s, "Index me", "first paragraph\n\nsecond paragraph\n\nthird paragraph", nil)

	embedder := newCancelTestEmbedder()
	s.llm = embedder

	ctx, cancel := context.WithCancel(context.Background())
	errCh := runTaskAsync(func() (string, error) {
		return s.syncEmbeddingTask(ctx, &jobs.RunContext{DB: d.DB, Payload: []byte(fmt.Sprintf(`{"note_id":%d}`, note.ID))})
	})

	<-embedder.called // first chunk embedding is in flight
	cancel()
	close(embedder.release)

	if err := <-errCh; !errors.Is(err, context.Canceled) {
		t.Fatalf("syncEmbeddingTask error = %v, want context.Canceled", err)
	}
	// Why: exactly one embedding call proves the run stopped at the
	// cancellation instead of embedding the remaining chunks.
	if got := embedder.callCount(); got != 1 {
		t.Errorf("embedder calls = %d, want 1 (no further chunks after cancel)", got)
	}
	// Why: a canceled run must leave no partial index — zero chunk and
	// vector rows, so search never sees half-indexed content.
	var chunks, vectors int
	if err := d.QueryRow(`SELECT COUNT(*) FROM note_search_chunks WHERE note_id = ?`, note.ID).Scan(&chunks); err != nil {
		t.Fatalf("count chunks: %v", err)
	}
	if err := d.QueryRow(`SELECT COUNT(*) FROM vss_note_search WHERE rowid IN (SELECT id FROM note_search_chunks WHERE note_id = ?)`, note.ID).Scan(&vectors); err != nil {
		t.Fatalf("count vectors: %v", err)
	}
	if chunks != 0 || vectors != 0 {
		t.Errorf("canceled run left a partial index: chunks=%d vectors=%d, want 0/0", chunks, vectors)
	}
}

func TestGenerateTitleTaskCancelMidGeneration(t *testing.T) {
	s, d := newCancellationTestServer(t)
	note := helperCreateNote(t, s, "Original Title", "body", nil)

	gen := newCancelTestGenerator("Generated Title")
	s.titleClient = gen

	ctx, cancel := context.WithCancel(context.Background())
	errCh := runTaskAsync(func() (string, error) {
		return s.generateTitleTask(ctx, &jobs.RunContext{DB: d.DB, Payload: []byte(fmt.Sprintf(`{"note_id":%d,"body":"body"}`, note.ID))})
	})

	<-gen.called // title model is thinking
	cancel()
	close(gen.release)

	if err := <-errCh; !errors.Is(err, context.Canceled) {
		t.Fatalf("generateTitleTask error = %v, want context.Canceled", err)
	}
	if got := gen.callCount(); got != 1 {
		t.Errorf("generator calls = %d, want 1", got)
	}
	// Why: the model result arrived after cancellation and must be
	// discarded — persisting it would overwrite the user's title with a
	// late answer from a dead run.
	var title string
	if err := d.QueryRow(`SELECT title FROM notes WHERE id = ?`, note.ID).Scan(&title); err != nil {
		t.Fatalf("load title: %v", err)
	}
	if title != "Original Title" {
		t.Errorf("stored title = %q, want %q (canceled run must not persist the late result)", title, "Original Title")
	}
}

func TestGenerateAutoTagsTaskCancelMidSuggestion(t *testing.T) {
	s, d := newCancellationTestServer(t)
	note := helperCreateNote(t, s, "Tag me", "body about go", nil)

	tagger := newCancelTestAutoTagger(llm.AutoTagSuggestion{NewTags: []string{"go"}})
	s.autoTagger = tagger

	ctx, cancel := context.WithCancel(context.Background())
	errCh := runTaskAsync(func() (string, error) {
		return s.generateAutoTagsTask(ctx, &jobs.RunContext{DB: d.DB, Payload: []byte(fmt.Sprintf(`{"note_id":%d}`, note.ID))})
	})

	<-tagger.called // tag suggestion is in flight
	cancel()
	close(tagger.release)

	if err := <-errCh; !errors.Is(err, context.Canceled) {
		t.Fatalf("generateAutoTagsTask error = %v, want context.Canceled", err)
	}
	if got := tagger.callCount(); got != 1 {
		t.Errorf("tagger calls = %d, want 1", got)
	}
	// Why: the late suggestion must not be persisted — a canceled run
	// writes no auto_tags_refs rows.
	var refs int
	if err := d.QueryRow(`SELECT COUNT(*) FROM auto_tags_refs WHERE note_id = ?`, note.ID).Scan(&refs); err != nil {
		t.Fatalf("count auto tag refs: %v", err)
	}
	if refs != 0 {
		t.Errorf("auto tag refs = %d, want 0 (canceled run must not persist tags)", refs)
	}
}

func TestRefreshAllAutoTagsTaskCancelMidLoop(t *testing.T) {
	s, d := newCancellationTestServer(t)
	note1 := helperCreateNote(t, s, "First", "body one", nil)
	note2 := helperCreateNote(t, s, "Second", "body two", nil)

	tagger := newCancelTestAutoTagger(llm.AutoTagSuggestion{NewTags: []string{"x"}})
	s.autoTagger = tagger

	ctx, cancel := context.WithCancel(context.Background())
	errCh := runTaskAsync(func() (string, error) {
		return s.refreshAllAutoTagsTask(ctx, &jobs.RunContext{DB: d.DB})
	})

	<-tagger.called // first note's suggestion is in flight
	cancel()
	close(tagger.release)

	if err := <-errCh; !errors.Is(err, context.Canceled) {
		t.Fatalf("refreshAllAutoTagsTask error = %v, want context.Canceled", err)
	}
	// Why: exactly one model call proves the loop stopped between notes
	// instead of refreshing the remaining notes after cancellation.
	if got := tagger.callCount(); got != 1 {
		t.Errorf("tagger calls = %d, want 1 (loop must stop between notes)", got)
	}
	var refs int
	if err := d.QueryRow(`SELECT COUNT(*) FROM auto_tags_refs WHERE note_id IN (?, ?)`, note1.ID, note2.ID).Scan(&refs); err != nil {
		t.Fatalf("count auto tag refs: %v", err)
	}
	if refs != 0 {
		t.Errorf("auto tag refs = %d, want 0 (canceled run must not persist tags)", refs)
	}
}

func TestGenerateSubTasksTaskCancelMidGeneration(t *testing.T) {
	s, d := newCancellationTestServer(t)
	if err := notetype.Registry["task"].InitSchema(d.DB); err != nil {
		t.Fatalf("init task schema: %v", err)
	}
	note := helperCreateNote(t, s, "Task note", "body", nil)
	if _, err := d.Exec(`UPDATE notes SET type = 'task' WHERE id = ?`, note.ID); err != nil {
		t.Fatalf("set note type: %v", err)
	}

	gen := newCancelTestSubTaskGen(llm.SubTaskSuggestion{Subtasks: []llm.SubTaskItem{
		{Label: "Step one"},
		{Label: "Step two"},
	}})
	s.subtaskGen = gen

	ctx, cancel := context.WithCancel(context.Background())
	errCh := runTaskAsync(func() (string, error) {
		return s.generateSubTasksTask(ctx, &jobs.RunContext{DB: d.DB, Payload: []byte(fmt.Sprintf(`{"note_id":%d}`, note.ID))})
	})

	<-gen.called // subtask planner is thinking
	cancel()
	close(gen.release)

	if err := <-errCh; !errors.Is(err, context.Canceled) {
		t.Fatalf("generateSubTasksTask error = %v, want context.Canceled", err)
	}
	if got := gen.callCount(); got != 1 {
		t.Errorf("planner calls = %d, want 1", got)
	}
	// Why: the late plan must not be persisted — a canceled run appends no
	// ct_task_subtasks rows.
	var rows int
	if err := d.QueryRow(`SELECT COUNT(*) FROM ct_task_subtasks WHERE note_id = ?`, note.ID).Scan(&rows); err != nil {
		t.Fatalf("count subtasks: %v", err)
	}
	if rows != 0 {
		t.Errorf("subtask rows = %d, want 0 (canceled run must not persist subtasks)", rows)
	}
}

func TestFileEmbeddingTasksCancelMidEmbedding(t *testing.T) {
	s, d := newCancellationTestServer(t)
	if !d.VSSAvailable() {
		t.Skip("sqlite-vec extension not available (vec0 missing)")
	}
	// FK parent row for files_ocr / files_stt.
	res, err := d.Exec(`INSERT INTO files (storage_key, filename, mime_type, size_bytes, ciphertext_sha256, aes_key, aes_nonce)
		VALUES ('cancel-test-key', 'f.bin', 'application/octet-stream', 1, 'sha', x'00', x'00')`)
	if err != nil {
		t.Fatalf("seed file: %v", err)
	}
	fileID, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("file id: %v", err)
	}

	tests := map[string]struct {
		seedTable  string
		textColumn string
		vecTable   string
		run        func(s *Server, ctx context.Context, rt *jobs.RunContext) (string, error)
	}{
		// Why: an OCR-embedding run canceled mid-call must not write the
		// late vector into vss_files_ocr.
		"ocr": {seedTable: "files_ocr", textColumn: "ocr_text", vecTable: "vss_files_ocr", run: (*Server).syncOCREmbeddingTask},
		// Why: the same enforcement must hold on the STT-embedding path.
		"stt": {seedTable: "files_stt", textColumn: "stt_text", vecTable: "vss_files_stt", run: (*Server).syncSTTEmbeddingTask},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			if _, err := d.Exec(fmt.Sprintf(`INSERT INTO %s (file_id, %s) VALUES (?, 'recognized text')`, tc.seedTable, tc.textColumn), fileID); err != nil {
				t.Fatalf("seed %s: %v", tc.seedTable, err)
			}
			embedder := newCancelTestEmbedder()
			s.llm = embedder

			ctx, cancel := context.WithCancel(context.Background())
			errCh := runTaskAsync(func() (string, error) {
				return tc.run(s, ctx, &jobs.RunContext{DB: d.DB, Payload: []byte(fmt.Sprintf(`{"file_id":%d}`, fileID))})
			})

			<-embedder.called // embedding is in flight
			cancel()
			close(embedder.release)

			if err := <-errCh; !errors.Is(err, context.Canceled) {
				t.Fatalf("task error = %v, want context.Canceled", err)
			}
			if got := embedder.callCount(); got != 1 {
				t.Errorf("embedder calls = %d, want 1", got)
			}
			// Why: the late vector must not be persisted — the vec table
			// stays empty for this file.
			var rows int
			if err := d.QueryRow(fmt.Sprintf(`SELECT COUNT(*) FROM %s WHERE rowid = ?`, tc.vecTable), fileID).Scan(&rows); err != nil {
				t.Fatalf("count %s: %v", tc.vecTable, err)
			}
			if rows != 0 {
				t.Errorf("%s rows = %d, want 0 (canceled run must not persist the vector)", tc.vecTable, rows)
			}
		})
	}
}

func TestTruncateRunes(t *testing.T) {
	tests := map[string]struct {
		in   string
		max  int
		want string
	}{
		// Why: titles within the cap pass through untouched — truncation
		// must not alter short titles.
		"short ASCII unchanged": {in: "hello", max: 60, want: "hello"},
		// Why: a title exactly at the cap is kept whole; an off-by-one
		// would drop the last character of every 60-rune title.
		"exact cap unchanged": {in: strings.Repeat("a", 60), max: 60, want: strings.Repeat("a", 60)},
		// Why: long single-byte titles keep the original cut-at-60 behavior.
		"long ASCII cut at cap": {in: strings.Repeat("a", 100), max: 60, want: strings.Repeat("a", 60)},
		// Why: the old byte-based cut (title[:60]) split this 2-byte é
		// mid-encoding and stored invalid UTF-8 in notes.title; the rune-safe
		// cut keeps the whole character.
		"two-byte rune at cut boundary kept whole": {in: strings.Repeat("a", 59) + "éx", max: 60, want: strings.Repeat("a", 59) + "é"},
		// Why: a 4-byte emoji straddling the old byte cut is kept whole
		// instead of being sliced into invalid bytes.
		"four-byte emoji at cut boundary kept whole": {in: strings.Repeat("a", 59) + "🎉x", max: 60, want: strings.Repeat("a", 59) + "🎉"},
		// Why: CJK text is 3 bytes per rune; byte-based cutting produced
		// mojibake for every non-ASCII title.
		"CJK text cut by runes": {in: strings.Repeat("界", 100), max: 60, want: strings.Repeat("界", 60)},
		// Why: empty input stays empty — no panic on the rune slice.
		"empty input": {in: "", max: 60, want: ""},
		// Why: a zero cap yields an empty string rather than panicking on
		// the slice bound.
		"zero cap": {in: "abc", max: 0, want: ""},
		// Why: a negative cap is clamped to zero instead of panicking on a
		// negative slice bound.
		"negative cap clamped": {in: "abc", max: -5, want: ""},
		// Why: invalid UTF-8 input must never yield invalid UTF-8 output —
		// the byte cut used to propagate broken encodings into the DB.
		"invalid UTF-8 input yields valid output": {in: "ab\xffcd", max: 3, want: "ab�"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			got := truncateRunes(tc.in, tc.max)
			if got != tc.want {
				t.Errorf("truncateRunes(%q, %d) = %q, want %q", tc.in, tc.max, got, tc.want)
			}
			if !utf8.ValidString(got) {
				t.Errorf("truncateRunes(%q, %d) produced invalid UTF-8: %q", tc.in, tc.max, got)
			}
		})
	}
}

func TestTruncateRunesRapidProperties(t *testing.T) {
	// Why: property test over arbitrary inputs — truncation must (a) always
	// emit valid UTF-8, (b) never exceed the cap in runes, (c) return a
	// prefix of the input, and (d) be idempotent. The old byte-based cut
	// violated (a) and (c) for every multi-byte character at the boundary.
	rapid.Check(t, func(rt *rapid.T) {
		in := rapid.String().Draw(rt, "in")
		max := rapid.IntRange(0, 120).Draw(rt, "max")

		got := truncateRunes(in, max)
		if !utf8.ValidString(got) {
			rt.Fatalf("output is not valid UTF-8: input %q max %d -> %q", in, max, got)
		}
		if n := utf8.RuneCountInString(got); n > max {
			rt.Fatalf("rune count %d exceeds cap %d: input %q", n, max, in)
		}
		if !strings.HasPrefix(in, got) {
			rt.Fatalf("output %q is not a prefix of input %q", got, in)
		}
		if again := truncateRunes(got, max); again != got {
			rt.Fatalf("not idempotent: %q -> %q", got, again)
		}
	})
}
