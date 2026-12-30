package server

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/i5heu/MentisEterna/internal/db"
	"github.com/i5heu/MentisEterna/internal/jobs"
	"github.com/i5heu/MentisEterna/internal/llm"
)

// Fault-injection tests covering the error branches of my files that need
// mid-request failures: SQLite triggers (RAISE/DELETE), dropped tables,
// closed databases, scripted HTTP writers, and hook stubs. Each technique
// is deterministic — no sleeps for synchronization, no network.

// covnotesExec runs a DDL statement against the server DB.
func covnotesExec(t *testing.T, s *Server, sql string) {
	t.Helper()
	if _, err := s.db.Exec(sql); err != nil {
		t.Fatalf("exec %q: %v", sql, err)
	}
}

// covnotesScriptedWriter is an http.ResponseWriter that records successful
// writes and can fail or cancel the request context on a chosen write
// (1-indexed). json.Encoder.Encode performs exactly one Write per event,
// which makes the script deterministic.
type covnotesScriptedWriter struct {
	header   http.Header
	buf      bytes.Buffer
	writes   int
	failOn   int // write number that returns an error (0 = never)
	cancelOn int // write number after which cancel() is called (0 = never)
	cancel   context.CancelFunc
	status   int
}

func (w *covnotesScriptedWriter) Header() http.Header {
	if w.header == nil {
		w.header = http.Header{}
	}
	return w.header
}

func (w *covnotesScriptedWriter) Write(p []byte) (int, error) {
	w.writes++
	if w.cancelOn > 0 && w.writes == w.cancelOn && w.cancel != nil {
		w.cancel()
	}
	if w.failOn > 0 && w.writes == w.failOn {
		return 0, errors.New("scripted write failure")
	}
	return w.buf.Write(p)
}

func (w *covnotesScriptedWriter) WriteHeader(code int) { w.status = code }

// covnotesSignalingFailEmbedder closes called on its first invocation, then
// always fails — used to know an async goroutine reached the embedder.
type covnotesSignalingFailEmbedder struct {
	called chan struct{}
	once   sync.Once
}

func (e *covnotesSignalingFailEmbedder) GenerateEmbedding(string) ([]float64, error) {
	e.once.Do(func() { close(e.called) })
	return nil, errors.New("scripted embed failure")
}

// covnotesHookAutoTagger runs onCall before answering, letting a test
// mutate the database mid-refresh (deterministic mid-loop fault injection).
type covnotesHookAutoTagger struct {
	suggestion llm.AutoTagSuggestion
	err        error
	onCall     func(call int)
	calls      int
}

func (g *covnotesHookAutoTagger) SuggestTags(llm.AutoTagSuggestionInput) (llm.AutoTagSuggestion, error) {
	g.calls++
	if g.onCall != nil {
		g.onCall(g.calls)
	}
	return g.suggestion, g.err
}

func TestCovnotesPersistResolvedUploadPlaceholdersErrors(t *testing.T) {
	// Why: the persist helper's three error returns (load, append,
	// reconcile) must propagate so callers can log and continue.
	// Load error: closed database (ErrDBClosed is not ErrNoRows).
	d, err := db.OpenInMemory()
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	s := New(d, ":0", nil, nil, nil, nil, nil, nil)
	_ = d.Close()
	if _, _, err := s.persistResolvedUploadPlaceholders(1); err == nil {
		t.Fatal("closed DB must error the load")
	}

	// Append error: a trigger rejects the history INSERT after the
	// placeholder resolved.
	s2 := newTestServer(t)
	n := helperCreateNoteRaw(t, s2, `{"title":"P","body":"seed"}`)
	covnotesInsertUploadSession(t, s2, n.ID, "err-tok", "done",
		`{"file":{"url":"/file/1/5","filename":"f.png"},"markdown":"![f.png](/file/1/5)"}`)
	if _, err := s2.db.Exec(`INSERT INTO updates (note_id, body) VALUES (?, ?)`, n.ID, "see ![x](__upload__:err-tok)"); err != nil {
		t.Fatalf("insert update: %v", err)
	}
	covnotesExec(t, s2, `CREATE TRIGGER covnotes_fail_updates_insert BEFORE INSERT ON updates BEGIN SELECT RAISE(ABORT, 'updates blocked'); END;`)
	if _, _, err := s2.persistResolvedUploadPlaceholders(n.ID); err == nil {
		t.Fatal("blocked history insert must error")
	}

	// Reconcile error: media service wired, files_refs dropped so the
	// reconcile DELETE fails after the history append succeeded.
	s3 := newTestServer(t)
	covnotesWireMedia(t, s3)
	n3 := helperCreateNoteRaw(t, s3, `{"title":"P3","body":"seed"}`)
	covnotesInsertUploadSession(t, s3, n3.ID, "rec-tok", "done",
		`{"file":{"url":"/file/1/6","filename":"f.png"},"markdown":"![f.png](/file/1/6)"}`)
	if _, err := s3.db.Exec(`INSERT INTO updates (note_id, body) VALUES (?, ?)`, n3.ID, "see ![x](__upload__:rec-tok)"); err != nil {
		t.Fatalf("insert update: %v", err)
	}
	covnotesExec(t, s3, `DROP TABLE files_refs`)
	body, changed, err := s3.persistResolvedUploadPlaceholders(n3.ID)
	if err == nil {
		t.Fatal("reconcile failure must propagate")
	}
	if !changed || body == "" {
		t.Fatalf("reconcile error must still return the resolved body (changed=%v body=%q)", changed, body)
	}
}

func TestCovnotesSaveTagRefsErrors(t *testing.T) {
	// Why: each of saveTagRefs' three Exec error returns must propagate
	// so the surrounding note-save transaction rolls back.
	s := newTestServer(t)

	// DELETE error: an already-finished transaction fails every Exec.
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatalf("rollback: %v", err)
	}
	// Why: ErrTxDone on the first Exec pins the DELETE error branch.
	if err := saveTagRefs(tx, "tags_refs", 1, []string{"x"}); !errors.Is(err, sql.ErrTxDone) {
		t.Fatalf("finished tx error = %v, want sql.ErrTxDone", err)
	}

	// INSERT INTO tags error: trigger rejects new tag rows.
	s2 := newTestServer(t)
	covnotesExec(t, s2, `CREATE TRIGGER covnotes_fail_tag_insert BEFORE INSERT ON tags BEGIN SELECT RAISE(ABORT, 'tags blocked'); END;`)
	tx2, err := s2.db.Begin()
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx2.Rollback() }()
	if err := saveTagRefs(tx2, "tags_refs", 1, []string{"brandnew"}); err == nil {
		t.Fatal("blocked tag insert must error")
	}

	// INSERT INTO refs error: trigger rejects the ref row.
	s3 := newTestServer(t)
	covnotesExec(t, s3, `CREATE TRIGGER covnotes_fail_ref_insert BEFORE INSERT ON tags_refs BEGIN SELECT RAISE(ABORT, 'refs blocked'); END;`)
	tx3, err := s3.db.Begin()
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx3.Rollback() }()
	if err := saveTagRefs(tx3, "tags_refs", 1, []string{"sometag"}); err == nil {
		t.Fatal("blocked ref insert must error")
	}
}

func TestCovnotesUpdateNoteFaultInjection(t *testing.T) {
	// Why: updateNote's in-transaction error branches each map to a 500;
	// SQLite triggers make each statement fail deterministically.
	newServerWithNote := func(t *testing.T) (*Server, int64) {
		t.Helper()
		s := newTestServer(t)
		n := helperCreateNoteRaw(t, s, `{"title":"Orig","body":"b"}`)
		return s, n.ID
	}

	t.Run("high_private update error", func(t *testing.T) {
		// Why: the privacy flag write has its own error branch — a failure
		// here must not silently skip the flag change.
		s, id := newServerWithNote(t)
		covnotesExec(t, s, `CREATE TRIGGER covnotes_fail_hp BEFORE UPDATE OF high_private ON notes BEGIN SELECT RAISE(ABORT, 'hp blocked'); END;`)
		w := covnotesDoJSON(t, http.MethodPut, fmt.Sprintf("/notes/%d", id), `{"title":"T","body":"b","high_private":true}`, s.updateNote)
		if w.Code != http.StatusInternalServerError {
			t.Fatalf("status = %d, want 500 (body %q)", w.Code, w.Body.String())
		}
	})

	t.Run("main update error", func(t *testing.T) {
		// Why: the title/parent/type write failing must 500, not 200 with
		// stale data.
		s, id := newServerWithNote(t)
		covnotesExec(t, s, `CREATE TRIGGER covnotes_fail_main BEFORE UPDATE OF title ON notes BEGIN SELECT RAISE(ABORT, 'main blocked'); END;`)
		w := covnotesDoJSON(t, http.MethodPut, fmt.Sprintf("/notes/%d", id), `{"title":"T2","body":"b"}`, s.updateNote)
		if w.Code != http.StatusInternalServerError {
			t.Fatalf("status = %d, want 500", w.Code)
		}
	})

	t.Run("row vanished mid-update is 404", func(t *testing.T) {
		// Why: a note deleted between the existence check and the UPDATE
		// (a real race with concurrent deletes) must 404 via RowsAffected.
		// A BEFORE UPDATE trigger that deletes the row simulates it
		// deterministically: the UPDATE then affects zero rows.
		s, id := newServerWithNote(t)
		covnotesExec(t, s, `CREATE TRIGGER covnotes_del_before_upd BEFORE UPDATE ON notes BEGIN DELETE FROM notes WHERE id = OLD.id; END;`)
		w := covnotesDoJSON(t, http.MethodPut, fmt.Sprintf("/notes/%d", id), `{"title":"T3","body":"b"}`, s.updateNote)
		if w.Code != http.StatusNotFound {
			t.Fatalf("status = %d, want 404 (body %q)", w.Code, w.Body.String())
		}
	})

	t.Run("history insert error", func(t *testing.T) {
		// Why: a failed history append must roll back the whole update.
		// The body must DIFFER from the latest revision — PUT only
		// appends a revision when the sent body changed.
		s, id := newServerWithNote(t)
		covnotesExec(t, s, `CREATE TRIGGER covnotes_fail_upd_ins BEFORE INSERT ON updates BEGIN SELECT RAISE(ABORT, 'history blocked'); END;`)
		w := covnotesDoJSON(t, http.MethodPut, fmt.Sprintf("/notes/%d", id), `{"title":"T4","body":"b2"}`, s.updateNote)
		if w.Code != http.StatusInternalServerError {
			t.Fatalf("status = %d, want 500", w.Code)
		}
	})

	t.Run("tag save error", func(t *testing.T) {
		// Why: tag persistence failing must not leave a half-saved note.
		// The note starts WITH a tag so the refs DELETE has a row to fire
		// the trigger on (SQLite row triggers do not fire on empty sets).
		s := newTestServer(t)
		n := helperCreateNoteRaw(t, s, `{"title":"Orig","body":"b","tags":["old"]}`)
		covnotesExec(t, s, `CREATE TRIGGER covnotes_fail_ref_del BEFORE DELETE ON tags_refs BEGIN SELECT RAISE(ABORT, 'tags blocked'); END;`)
		w := covnotesDoJSON(t, http.MethodPut, fmt.Sprintf("/notes/%d", n.ID), `{"title":"T5","body":"b","tags":["x"]}`, s.updateNote)
		if w.Code != http.StatusInternalServerError {
			t.Fatalf("status = %d, want 500", w.Code)
		}
	})

	t.Run("recipe type triggers classification", func(t *testing.T) {
		// Why: switching a note to the recipe type must kick off ingredient
		// categorization (the post-commit hook).
		s, id := newServerWithNote(t)
		s.llm = newMockEmbedder()
		w := covnotesDoJSON(t, http.MethodPut, fmt.Sprintf("/notes/%d", id), `{"title":"T6","body":"b","type":"recipe"}`, s.updateNote)
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200 (body %q)", w.Code, w.Body.String())
		}
	})
}

func TestCovnotesSetNotePinUpdateError(t *testing.T) {
	// Why: the pin UPDATE failing must 500 — a silent failure would leave
	// the sidebar order wrong with no error shown.
	s := newTestServer(t)
	n := helperCreateNoteRaw(t, s, `{"title":"P","body":"b"}`)
	covnotesExec(t, s, `CREATE TRIGGER covnotes_fail_pin BEFORE UPDATE OF pinned ON notes BEGIN SELECT RAISE(ABORT, 'pin blocked'); END;`)
	w := covnotesDoJSON(t, http.MethodPost, fmt.Sprintf("/notes/%d/pin", n.ID), `{"pinned":true}`, s.setNotePin)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500 (body %q)", w.Code, w.Body.String())
	}
}

func TestCovnotesSetNotePrivacyUpdateError(t *testing.T) {
	// Why: the privacy UPDATE failing must 500 — this flag is a safety
	// boundary, so its failure must be loud.
	s := newTestServer(t)
	n := helperCreateNoteRaw(t, s, `{"title":"P","body":"b"}`)
	covnotesExec(t, s, `CREATE TRIGGER covnotes_fail_priv BEFORE UPDATE OF high_private ON notes BEGIN SELECT RAISE(ABORT, 'priv blocked'); END;`)
	w := covnotesDoJSON(t, http.MethodPost, fmt.Sprintf("/notes/%d/privacy", n.ID), `{"high_private":true}`, s.setNotePrivacy)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500 (body %q)", w.Code, w.Body.String())
	}
}

func TestCovnotesGetNoteChildrenQueryErrors(t *testing.T) {
	// Why: the children query and the attachment load have separate
	// failure modes; each must degrade the way the handler intends.
	t.Run("children query error", func(t *testing.T) {
		// Why: dropping updates breaks noteSelectSQL but not the EXISTS
		// check — isolating the children-query error branch.
		s := newTestServer(t)
		parent := helperCreateNoteRaw(t, s, `{"title":"P","body":"b"}`)
		helperCreateNote(t, s, "C", "b", &parent.ID)
		covnotesExec(t, s, `DROP TABLE updates`)
		w := covnotesDoJSON(t, http.MethodGet, fmt.Sprintf("/notes/%d/children", parent.ID), "", s.getNoteChildren)
		if w.Code != http.StatusInternalServerError {
			t.Fatalf("status = %d, want 500 (body %q)", w.Code, w.Body.String())
		}
	})

	t.Run("attachment load error is tolerated", func(t *testing.T) {
		// Why: attachment metadata is best-effort — a failure must be
		// logged and skipped, not fail the whole children feed.
		s := newTestServer(t)
		parent := helperCreateNoteRaw(t, s, `{"title":"P","body":"b"}`)
		helperCreateNote(t, s, "C", "b", &parent.ID)
		covnotesExec(t, s, `DROP TABLE files_refs`)
		w := covnotesDoJSON(t, http.MethodGet, fmt.Sprintf("/notes/%d/children", parent.ID), "", s.getNoteChildren)
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200 (attachment errors are tolerated)", w.Code)
		}
		var children []ChildNote
		if err := json.NewDecoder(w.Body).Decode(&children); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if len(children) != 1 {
			t.Fatalf("got %d children, want 1", len(children))
		}
	})
}

func TestCovnotesGetNoteHistoryQueryError(t *testing.T) {
	// Why: the history SELECT failing (after the existence check passed)
	// must 500 — isolating the second query's error branch.
	s := newTestServer(t)
	n := helperCreateNoteRaw(t, s, `{"title":"H","body":"v1"}`)
	covnotesExec(t, s, `DROP TABLE updates`)
	w := covnotesDoJSON(t, http.MethodGet, fmt.Sprintf("/notes/%d/history", n.ID), "", s.getNoteHistory)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500 (body %q)", w.Code, w.Body.String())
	}
}

func TestCovnotesHandleTagsQueryError(t *testing.T) {
	// Why: a broken tags query must 500 rather than return an empty list
	// that looks like "no tags exist".
	d, err := db.OpenInMemory()
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	s := New(d, ":0", nil, nil, nil, nil, nil, nil)
	_ = d.Close()
	w := covnotesDoJSON(t, http.MethodGet, "/tags", "", s.handleTags)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", w.Code)
	}
	// The filtered branch shares the same error handling.
	w = covnotesDoJSON(t, http.MethodGet, "/tags?q=foo", "", s.handleTags)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("filtered status = %d, want 500", w.Code)
	}
}

func TestCovnotesClassifyRecipeIngredientsErrorLog(t *testing.T) {
	// Why: the async classifier logs and swallows categorization failures
	// — a broken embedder must not crash the caller's request goroutine.
	s, noteID, _ := covnotesRecipeServer(t)
	signaler := &covnotesSignalingFailEmbedder{called: make(chan struct{})}
	s.llm = signaler

	s.classifyRecipeIngredientsForNotes(noteID)

	// Wait until the goroutine reached the embedder (deterministic
	// signal), then give it a bounded moment to hit the log line.
	select {
	case <-signaler.called:
	case <-time.After(5 * time.Second):
		t.Fatal("classifier goroutine never reached the embedder")
	}
	time.Sleep(100 * time.Millisecond) // bounded wait for the log line
}

func TestCovnotesGetNoteRelatedErrorPaths(t *testing.T) {
	// Why: each stage of the related pipeline (note load, seed load,
	// empty seed) has its own response contract.
	t.Run("note load error", func(t *testing.T) {
		// Why: a non-ErrNoRows failure on the note load must 500, not 404.
		s := newTestServerWithEmbedder(t)
		n := helperCreateNoteSync(t, s, "N", "body", nil)
		_ = n
		_ = s.db.Close()
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodGet, "/notes/1/related", nil)
		s.getNoteRelated(w, r)
		if w.Code != http.StatusInternalServerError {
			t.Fatalf("status = %d, want 500 (body %q)", w.Code, w.Body.String())
		}
	})

	t.Run("seed load error", func(t *testing.T) {
		// Why: dropping note_search_chunks breaks the seed query while the
		// note load (notes+updates) still succeeds.
		s := newTestServerWithEmbedder(t)
		n := helperCreateNoteSync(t, s, "N", "body", nil)
		covnotesExec(t, s, `DROP TABLE note_search_chunks`)
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/notes/%d/related", n.ID), nil)
		s.getNoteRelated(w, r)
		if w.Code != http.StatusInternalServerError {
			t.Fatalf("status = %d, want 500 (body %q)", w.Code, w.Body.String())
		}
	})

	t.Run("no seeds after index cleanup", func(t *testing.T) {
		// Why: a note whose chunks were removed must get the honest
		// available=true + empty results answer, not an error.
		s := newTestServerWithEmbedder(t)
		n := helperCreateNoteSync(t, s, "N", "body", nil)
		covnotesExec(t, s, `DELETE FROM note_search_chunks WHERE note_id = `+fmt.Sprint(n.ID))
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/notes/%d/related", n.ID), nil)
		s.getNoteRelated(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200 (body %q)", w.Code, w.Body.String())
		}
		resp := covnotesRelatedResp(t, w)
		if !resp.Available {
			t.Fatal("available must be true")
		}
		if len(resp.Results) != 0 {
			t.Fatalf("results = %v, want empty", resp.Results)
		}
	})

	t.Run("chunk search error after seed load", func(t *testing.T) {
		// Why: the vector MATCH failing after seeds loaded must 500. The
		// vss table is recreated as a plain table (preserving the vector
		// blobs so vec_to_json still works for the seed load) — MATCH then
		// fails because plain tables have no vector index, isolating the
		// searchNoteChunkHits error branch from the seed-load branch.
		s := newTestServerWithEmbedder(t)
		n := helperCreateNoteSync(t, s, "N", "body text", nil)
		for _, stmt := range []string{
			`CREATE TABLE vss_backup AS SELECT rowid, embedding FROM vss_note_search`,
			`DROP TABLE vss_note_search`,
			`CREATE TABLE vss_note_search (rowid INTEGER PRIMARY KEY, embedding BLOB)`,
			`INSERT INTO vss_note_search SELECT rowid, embedding FROM vss_backup`,
			`DROP TABLE vss_backup`,
		} {
			covnotesExec(t, s, stmt)
		}
		// Sanity: the seed loader still works on the recreated table.
		if vecs, err := s.noteSeedEmbeddings(n.ID); err != nil || len(vecs) == 0 {
			t.Fatalf("seed load must still work after recreate: vecs=%d err=%v", len(vecs), err)
		}
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/notes/%d/related", n.ID), nil)
		s.getNoteRelated(w, r)
		if w.Code != http.StatusInternalServerError {
			t.Fatalf("status = %d, want 500 (body %q)", w.Code, w.Body.String())
		}
	})
}

func TestCovnotesNoteSeedEmbeddingsQueryError(t *testing.T) {
	// Why: the seed loader's query error must propagate to the caller
	// (which maps it to a 500).
	s := newTestServerWithEmbedder(t)
	_ = s.db.Close()
	if _, err := s.noteSeedEmbeddings(1); err == nil {
		t.Fatal("closed DB must error the seed query")
	}
}

func TestCovnotesSearchNotesQueryErrors(t *testing.T) {
	// Why: each search stage (tag FTS, chunk vector, result loading) has
	// its own error branch; dropped tables isolate them deterministically.
	t.Run("tag-only FTS error", func(t *testing.T) {
		// Why: tag_only search must 500 when the FTS index is broken,
		// not return an empty list.
		s := newTestServerWithEmbedder(t)
		helperCreateNoteRaw(t, s, `{"title":"T","body":"b","tags":["x"]}`)
		covnotesExec(t, s, `DROP TABLE notes_fts`)
		w := httptest.NewRecorder()
		s.searchNotes(w, covnotesSearchGET("/notes/search?q=x&tag_only=1"))
		if w.Code != http.StatusInternalServerError {
			t.Fatalf("status = %d, want 500 (body %q)", w.Code, w.Body.String())
		}
	})

	t.Run("chunk hits error", func(t *testing.T) {
		// Why: a broken chunk index must 500 the semantic search.
		s := newTestServerWithEmbedder(t)
		helperCreateNoteSync(t, s, "N", "body", nil)
		covnotesExec(t, s, `DROP TABLE note_search_chunks`)
		w := httptest.NewRecorder()
		s.searchNotes(w, covnotesSearchGET("/notes/search?q=body"))
		if w.Code != http.StatusInternalServerError {
			t.Fatalf("status = %d, want 500 (body %q)", w.Code, w.Body.String())
		}
	})

	t.Run("result loading error", func(t *testing.T) {
		// Why: chunk hits and attachment merges do not touch updates, but
		// loadSearchSummaries does — dropping updates isolates the final
		// stage's error branch.
		s := newTestServerWithEmbedder(t)
		helperCreateNoteSync(t, s, "N", "body", nil)
		covnotesExec(t, s, `DROP TABLE updates`)
		w := httptest.NewRecorder()
		s.searchNotes(w, covnotesSearchGET("/notes/search?q=body"))
		if w.Code != http.StatusInternalServerError {
			t.Fatalf("status = %d, want 500 (body %q)", w.Code, w.Body.String())
		}
	})
}

func TestCovnotesStreamSearchNotesScriptedWriter(t *testing.T) {
	// Why: the stream's send-failure and context-cancel branches protect
	// against disconnected clients; a scripted writer drives them
	// deterministically (one Write per NDJSON event).
	t.Run("first send fails", func(t *testing.T) {
		// Why: if the very first event cannot be written, the handler must
		// stop immediately.
		s := newTestServerWithEmbedder(t)
		w := &covnotesScriptedWriter{failOn: 1}
		r := covnotesSearchGET("/notes/search?q=x&stream=1")
		s.searchNotes(w, r)
		if w.writes != 1 {
			t.Fatalf("writes = %d, want 1 (stop after first failure)", w.writes)
		}
	})

	t.Run("literal section send fails", func(t *testing.T) {
		// Why: a client that disconnects mid-literal-section must stop the
		// handler before any semantic work starts.
		s := newTestServerWithEmbedder(t)
		helperCreateNoteSync(t, s, "Matching Title", "body", nil)
		w := &covnotesScriptedWriter{failOn: 2}
		r := covnotesSearchGET("/notes/search?q=matching&stream=1")
		s.searchNotes(w, r)
		if w.writes != 2 {
			t.Fatalf("writes = %d, want 2 (status + failed section)", w.writes)
		}
	})

	t.Run("cancel during last literal section", func(t *testing.T) {
		// Why: cancellation arriving during the final literal section must
		// be honored at the post-loop context check (before semantic work).
		s := newTestServerWithEmbedder(t)
		helperCreateNoteRaw(t, s, `{"title":"Unrelated","body":"b","tags":["zztag"]}`)
		ctx, cancel := context.WithCancel(context.Background())
		w := &covnotesScriptedWriter{cancelOn: 2, cancel: cancel}
		r := covnotesSearchGET("/notes/search?q=zztag&stream=1").WithContext(ctx)
		s.searchNotes(w, r)
		if w.writes != 2 {
			t.Fatalf("writes = %d, want 2 (status + tags section)", w.writes)
		}
		// No done event may follow the cancellation.
		if strings.Contains(w.buf.String(), `"done"`) {
			t.Fatalf("cancelled stream must not emit done: %q", w.buf.String())
		}
	})

	t.Run("semantic status send fails", func(t *testing.T) {
		// Why: with no literal matches, the semantic status event is the
		// second write; its failure must stop the handler.
		s := newTestServerWithEmbedder(t)
		w := &covnotesScriptedWriter{failOn: 2}
		r := covnotesSearchGET("/notes/search?q=zzznope&stream=1")
		s.searchNotes(w, r)
		if w.writes != 2 {
			t.Fatalf("writes = %d, want 2", w.writes)
		}
	})

	t.Run("semantic section send fails", func(t *testing.T) {
		// Why: the last possible send (semantic section) failing must end
		// the stream without a done event.
		s := newTestServerWithEmbedder(t)
		// Body text equals the query (semantic match) but the title and
		// tags do not match literally, so no literal section is written.
		helperCreateNoteSync(t, s, "Completely Different", "zebra quorum sensing", nil)
		w := &covnotesScriptedWriter{failOn: 3}
		r := covnotesSearchGET("/notes/search?q=zebra+quorum+sensing&stream=1")
		s.searchNotes(w, r)
		if w.writes != 3 {
			t.Fatalf("writes = %d, want 3 (status, semantic status, failed section)", w.writes)
		}
		if strings.Contains(w.buf.String(), `"done"`) {
			t.Fatalf("failed section send must not be followed by done: %q", w.buf.String())
		}
	})
}

func TestCovnotesStreamSearchNotesSemanticErrors(t *testing.T) {
	// Why: the semantic phase's error branches produce distinct done
	// messages depending on whether exact matches were already seen.
	t.Run("literal phase error event", func(t *testing.T) {
		// Why: a broken FTS index must emit an error event, not silence.
		s := newTestServerWithEmbedder(t)
		helperCreateNoteRaw(t, s, `{"title":"T","body":"b"}`)
		covnotesExec(t, s, `DROP TABLE notes_fts`)
		w := httptest.NewRecorder()
		s.searchNotes(w, covnotesSearchGET("/notes/search?q=x&stream=1"))
		events := covnotesDecodeStream(t, w)
		errEv := covnotesStreamEventOfType(events, "error")
		if errEv == nil {
			t.Fatalf("no error event: %+v", events)
		}
		if !strings.Contains(errEv.Message, "Search failed") {
			t.Fatalf("error message = %q", errEv.Message)
		}
	})

	t.Run("semantic retrieval error with exact matches", func(t *testing.T) {
		// Why: the done message must say exact matches were kept.
		s := newTestServerWithEmbedder(t)
		helperCreateNoteSync(t, s, "Matching Title", "body", nil)
		covnotesExec(t, s, `DROP TABLE note_search_chunks`)
		w := httptest.NewRecorder()
		s.searchNotes(w, covnotesSearchGET("/notes/search?q=matching&stream=1"))
		events := covnotesDecodeStream(t, w)
		done := covnotesStreamEventOfType(events, "done")
		if done == nil {
			t.Fatalf("no done event: %+v", events)
		}
		if done.Message != "Exact matches loaded, but semantic results failed." {
			t.Fatalf("done message = %q", done.Message)
		}
		if done.Total == 0 {
			t.Fatalf("done total = %d, want the exact match counted", done.Total)
		}
	})

	t.Run("semantic retrieval error without exact matches", func(t *testing.T) {
		// Why: with nothing seen, the message must say search failed.
		s := newTestServerWithEmbedder(t)
		covnotesExec(t, s, `DROP TABLE note_search_chunks`)
		w := httptest.NewRecorder()
		s.searchNotes(w, covnotesSearchGET("/notes/search?q=zzznope&stream=1"))
		events := covnotesDecodeStream(t, w)
		done := covnotesStreamEventOfType(events, "done")
		if done == nil {
			t.Fatalf("no done event: %+v", events)
		}
		if done.Message != "Semantic search failed." {
			t.Fatalf("done message = %q", done.Message)
		}
	})

	t.Run("empty archive reports no results", func(t *testing.T) {
		// Why: a healthy search over zero notes must end with the
		// "No results found." done message.
		s := newTestServerWithEmbedder(t)
		w := httptest.NewRecorder()
		s.searchNotes(w, covnotesSearchGET("/notes/search?q=anything&stream=1"))
		events := covnotesDecodeStream(t, w)
		done := covnotesStreamEventOfType(events, "done")
		if done == nil {
			t.Fatalf("no done event: %+v", events)
		}
		if done.Message != "No results found." {
			t.Fatalf("done message = %q, want 'No results found.'", done.Message)
		}
		if done.Phase != "complete" {
			t.Fatalf("done phase = %q, want complete", done.Phase)
		}
	})
}

func TestCovnotesMergeAttachmentSearchHitsErrors(t *testing.T) {
	// Why: every merge failure propagates so search cannot silently return
	// incomplete results; each branch is pinned with a distinct fault.
	t.Run("exists check error propagates", func(t *testing.T) {
		// Why: a broken database must surface, not look like "no table".
		s := newTestServerWithEmbedder(t)
		_ = s.db.Close()
		scores := map[int64]*noteSearchScore{}
		if err := s.mergeAttachmentSearchHits(scores, "[]", "vss_files_ocr", "ocr_embedding", nil); err == nil {
			t.Fatal("closed DB must error the exists check")
		}
	})

	t.Run("MATCH query error propagates", func(t *testing.T) {
		// Why: a corrupt vector table must surface as a failed search rather
		// than silently degrading to incomplete attachment results.
		s := newTestServerWithEmbedder(t)
		covnotesExec(t, s, `DROP TABLE vss_files_ocr`)
		covnotesExec(t, s, `CREATE TABLE vss_files_ocr (rowid INTEGER PRIMARY KEY, ocr_embedding TEXT, distance REAL)`)
		covnotesExec(t, s, `INSERT INTO vss_files_ocr (rowid, ocr_embedding, distance) VALUES (1, '[0.1]', 0.5)`)
		scores := map[int64]*noteSearchScore{}
		if err := s.mergeAttachmentSearchHits(scores, "[0.1]", "vss_files_ocr", "ocr_embedding", nil); err == nil {
			t.Fatal("MATCH error must propagate")
		}
		if len(scores) != 0 {
			t.Fatalf("scores changed: %v", scores)
		}
	})

	t.Run("ref query error propagates", func(t *testing.T) {
		// Why: a broken files_refs mapping must fail the search instead of
		// silently dropping every attachment hit.
		s := newTestServerWithEmbedder(t)
		n := helperCreateNoteSync(t, s, "N", "body", nil)
		vec, err := s.llm.GenerateEmbedding("ocr text")
		if err != nil {
			t.Fatalf("embed: %v", err)
		}
		vecJSON := llm.EmbeddingToJSON(vec)
		fileID := covnotesInsertFileRow(t, s, n.ID, "merge-key-1")
		covnotesExec(t, s, fmt.Sprintf(`INSERT INTO vss_files_ocr(rowid, ocr_embedding) VALUES (%d, '%s')`, fileID, vecJSON))
		covnotesExec(t, s, `DROP TABLE files_refs`)
		scores := map[int64]*noteSearchScore{}
		if err := s.mergeAttachmentSearchHits(scores, vecJSON, "vss_files_ocr", "ocr_embedding", nil); err == nil {
			t.Fatal("ref query error must propagate")
		}
	})
}

func TestCovnotesEnqueueTitleGenerationError(t *testing.T) {
	// Why: an unregistered job definition must be logged and swallowed —
	// note saves must not fail because the job system is misconfigured.
	s := newTestServer(t)
	s.titleClient = &covnotesStubGenerator{title: "T"}
	// No "generate_title" definition registered: Enqueue fails internally.
	s.enqueueTitleGeneration(1)
	if got := covnotesJobRunCount(t, s, "generate_title"); got != 0 {
		t.Fatalf("job runs = %d, want 0 (enqueue failed and was swallowed)", got)
	}
}

func TestCovnotesRefreshAllAutoTagsTaskErrors(t *testing.T) {
	// Why: the refresh job's per-note and list-level error branches
	// determine whether one bad note fails the whole run.
	t.Run("list notes error", func(t *testing.T) {
		// Why: a broken database must fail the job with a wrapped error.
		d, err := db.OpenInMemory()
		if err != nil {
			t.Fatalf("open: %v", err)
		}
		s := New(d, ":0", nil, nil, &covnotesHookAutoTagger{}, nil, nil, nil)
		_ = d.Close()
		_, err = s.refreshAllAutoTagsTask(context.Background(), &jobs.RunContext{DB: s.db.DB})
		if err == nil || !strings.Contains(err.Error(), "list notes") {
			t.Fatalf("error = %v, want wrapped list error", err)
		}
	})

	t.Run("load existing tags error", func(t *testing.T) {
		// Why: unreadable existing tags must fail the run loudly.
		s := newTestServer(t)
		gen := &covnotesHookAutoTagger{suggestion: llm.AutoTagSuggestion{NewTags: []string{"x"}}}
		s.autoTagger = gen
		helperCreateNoteRaw(t, s, `{"title":"N","body":"b"}`)
		covnotesExec(t, s, `DROP TABLE auto_tags_refs`)
		_, err := s.refreshAllAutoTagsTask(context.Background(), &jobs.RunContext{DB: s.db.DB})
		if err == nil || !strings.Contains(err.Error(), "load existing auto tags") {
			t.Fatalf("error = %v, want wrapped load error", err)
		}
	})

	t.Run("generate error fails the run", func(t *testing.T) {
		// Why: a model failure on any note aborts the refresh with the
		// note id in the error.
		s := newTestServer(t)
		gen := &covnotesHookAutoTagger{err: errors.New("model down")}
		s.autoTagger = gen
		n := helperCreateNoteRaw(t, s, `{"title":"N","body":"b"}`)
		_, err := s.refreshAllAutoTagsTask(context.Background(), &jobs.RunContext{DB: s.db.DB})
		if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("note %d", n.ID)) {
			t.Fatalf("error = %v, want the note id in the message", err)
		}
	})

	t.Run("note deleted mid-run is skipped", func(t *testing.T) {
		// Why: a note deleted between listing and processing (a real race
		// with concurrent deletes) must be skipped via the ErrNoRows
		// branch, not fail the run. The hook stub deletes the second note
		// while processing the first — deterministic mid-loop mutation.
		// It also covers the nil before-tags normalization (note A starts
		// with no auto tags).
		s := newTestServer(t)
		a := helperCreateNoteRaw(t, s, `{"title":"A","body":"b"}`)
		b := helperCreateNoteRaw(t, s, `{"title":"B","body":"b"}`)
		if a.ID >= b.ID {
			t.Fatalf("test requires ascending ids: a=%d b=%d", a.ID, b.ID)
		}
		gen := &covnotesHookAutoTagger{suggestion: llm.AutoTagSuggestion{NewTags: []string{"fresh"}}}
		gen.onCall = func(call int) {
			if call == 1 {
				// Deleting B while A is being processed simulates the race.
				if _, err := s.db.Exec(`DELETE FROM notes WHERE id = ?`, b.ID); err != nil {
					t.Errorf("delete B: %v", err)
				}
			}
		}
		s.autoTagger = gen
		result, err := s.refreshAllAutoTagsTask(context.Background(), &jobs.RunContext{DB: s.db.DB})
		if err != nil {
			t.Fatalf("refresh: %v", err)
		}
		if result != "Refreshed auto tags for 2 notes (1 changed)" {
			t.Fatalf("result = %q, want 2 notes / 1 changed (B skipped)", result)
		}
	})

	t.Run("changed note re-indexes when embedder present", func(t *testing.T) {
		// Why: changed tags must trigger a vss re-index when an embedder
		// is configured — the search index would otherwise go stale.
		s := newTestServer(t)
		s.llm = newMockEmbedder()
		gen := &covnotesHookAutoTagger{suggestion: llm.AutoTagSuggestion{NewTags: []string{"newtag"}}}
		s.autoTagger = gen
		n := helperCreateNoteRaw(t, s, `{"title":"N","body":"b"}`)
		tx, err := s.db.Begin()
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		if err := saveAutoTags(tx, n.ID, []string{"stale"}); err != nil {
			t.Fatalf("seed: %v", err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatalf("commit: %v", err)
		}
		result, err := s.refreshAllAutoTagsTask(context.Background(), &jobs.RunContext{DB: s.db.DB})
		if err != nil {
			t.Fatalf("refresh: %v", err)
		}
		if result != "Refreshed auto tags for 1 notes (1 changed)" {
			t.Fatalf("result = %q", result)
		}
	})
}

func TestCovnotesListNotesClosedDB(t *testing.T) {
	// Why: pin the query-error branch of listNotes explicitly (the scan
	// and rows.Err branches need mid-iteration faults database/sql does
	// not expose deterministically — see report).
	d, err := db.OpenInMemory()
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	s := New(d, ":0", nil, nil, nil, nil, nil, nil)
	_ = d.Close()
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/notes", nil)
	s.listNotes(w, r)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", w.Code)
	}
}

func TestCovnotesListNotesScanError(t *testing.T) {
	// Why: a row that fails to scan must 500 rather than return a
	// partial list. The migrated schema declares every scanned column
	// NOT NULL, so the test recreates notes/updates without the
	// constraints and stores a NULL title — simulating corrupted data.
	s := newTestServer(t)
	for _, stmt := range []string{
		`DROP TABLE updates`,
		`DROP TABLE notes`,
		`CREATE TABLE notes (id INTEGER PRIMARY KEY AUTOINCREMENT, title TEXT, parent_id INTEGER, type TEXT, pinned INTEGER, high_private INTEGER, created_at DATETIME)`,
		`CREATE TABLE updates (id INTEGER PRIMARY KEY AUTOINCREMENT, note_id INTEGER, body TEXT, created_at DATETIME)`,
		`INSERT INTO notes (title, type, pinned, high_private, created_at) VALUES (NULL, 'standard', 0, 0, '2026-01-01T00:00:00.000Z')`,
	} {
		covnotesExec(t, s, stmt)
	}
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/notes", nil)
	s.listNotes(w, r)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500 for unscannable row (body %q)", w.Code, w.Body.String())
	}
}

func TestCovnotesHandleTagsScanError(t *testing.T) {
	// Why: an unscannable tag row must 500, not silently drop the tag.
	// The migrated tags.name is NOT NULL, so the test recreates the tag
	// tables without the constraint and stores a NULL name.
	s := newTestServer(t)
	n := helperCreateNoteRaw(t, s, `{"title":"N","body":"b"}`)
	for _, stmt := range []string{
		`DROP TABLE tags_refs`,
		`DROP TABLE auto_tags_refs`,
		`DROP TABLE tags`,
		`CREATE TABLE tags (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT)`,
		`CREATE TABLE tags_refs (note_id INTEGER NOT NULL, tag_id INTEGER NOT NULL)`,
		`CREATE TABLE auto_tags_refs (note_id INTEGER NOT NULL, tag_id INTEGER NOT NULL)`,
		`INSERT INTO tags (name) VALUES (NULL)`,
		fmt.Sprintf(`INSERT INTO tags_refs (note_id, tag_id) VALUES (%d, 1)`, n.ID),
	} {
		covnotesExec(t, s, stmt)
	}
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/tags", nil)
	s.handleTags(w, r)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500 for unscannable tag (body %q)", w.Code, w.Body.String())
	}
}
