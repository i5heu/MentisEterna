package notebody_test

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"github.com/i5heu/MentisEterna/internal/db"
	"github.com/i5heu/MentisEterna/internal/notebody"
)

func TestInsertIfLatestRejectsStaleRevision(t *testing.T) {
	d, err := db.OpenInMemory()
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer func() { _ = d.Close() }()
	ctx := context.Background()
	result, err := d.Exec(`INSERT INTO notes (title) VALUES ('guarded')`)
	if err != nil {
		t.Fatalf("insert note: %v", err)
	}
	noteID, err := result.LastInsertId()
	if err != nil {
		t.Fatalf("note id: %v", err)
	}

	if _, _, err := notebody.LoadLatest(ctx, d, noteID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("LoadLatest error = %v, want sql.ErrNoRows", err)
	}
	inserted, err := notebody.InsertIfLatest(ctx, d, noteID, 0, "first")
	if err != nil || !inserted {
		t.Fatalf("first guarded insert = %v, %v; want true, nil", inserted, err)
	}
	lastID, current, err := notebody.LoadLatest(ctx, d, noteID)
	if err != nil {
		t.Fatalf("LoadLatest: %v", err)
	}
	if current != "first" {
		t.Fatalf("current body = %q, want first", current)
	}

	inserted, err = notebody.InsertIfLatest(ctx, d, noteID, 0, "stale")
	if err != nil {
		t.Fatalf("stale guarded insert: %v", err)
	}
	if inserted {
		t.Fatal("stale guarded insert succeeded")
	}
	inserted, err = notebody.InsertIfLatest(ctx, d, noteID, lastID, "second")
	if err != nil || !inserted {
		t.Fatalf("current guarded insert = %v, %v; want true, nil", inserted, err)
	}
	_, current, err = notebody.LoadLatest(ctx, d, noteID)
	if err != nil {
		t.Fatalf("LoadLatest after second insert: %v", err)
	}
	if current != "second" {
		t.Fatalf("current body = %q, want second", current)
	}
}

func TestRewriteLatestWithoutRevisionsIsNoOp(t *testing.T) {
	d, err := db.OpenInMemory()
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer func() { _ = d.Close() }()
	result, err := d.Exec(`INSERT INTO notes (title) VALUES ('empty')`)
	if err != nil {
		t.Fatalf("insert note: %v", err)
	}
	noteID, err := result.LastInsertId()
	if err != nil {
		t.Fatalf("note id: %v", err)
	}

	called := false
	body, changed, err := notebody.RewriteLatest(context.Background(), d, noteID, func(string) (string, bool) {
		called = true
		return "changed", true
	})
	if err != nil {
		t.Fatalf("RewriteLatest: %v", err)
	}
	if called || changed || body != "" {
		t.Fatalf("RewriteLatest = %q, %v, called=%v; want empty no-op", body, changed, called)
	}
}

func TestAppendHonorsCanceledContext(t *testing.T) {
	d, err := db.OpenInMemory()
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer func() { _ = d.Close() }()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := notebody.Append(ctx, d, 1, "text"); !errors.Is(err, context.Canceled) {
		t.Fatalf("Append error = %v, want context.Canceled", err)
	}
}
