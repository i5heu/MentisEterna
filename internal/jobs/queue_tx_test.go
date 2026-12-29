package jobs

import (
	"context"
	"database/sql"
	"testing"
	"time"
)

func TestEnqueueTxRollsBackWithCallerTransaction(t *testing.T) {
	d := openTestDB(t)
	m := newTestManager(t, d)
	if err := m.RegisterAdHoc("test", []CronJob{{Name: "tx", Task: func(context.Context, *RunContext) (string, error) { return "ok", nil }}}); err != nil {
		t.Fatalf("register job: %v", err)
	}

	tx, err := d.Begin()
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	if _, err := m.EnqueueTx(context.Background(), tx, "test", "tx", []byte(`{"n":1}`)); err != nil {
		t.Fatalf("enqueue in transaction: %v", err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatalf("rollback: %v", err)
	}
	assertTxJobRunCount(t, d, 0)
}

func TestEnqueueTxAnnouncesOnlyAfterCommit(t *testing.T) {
	d := openTestDB(t)
	m := newTestManager(t, d)
	if err := m.RegisterAdHoc("test", []CronJob{{Name: "tx", Task: func(context.Context, *RunContext) (string, error) { return "ok", nil }}}); err != nil {
		t.Fatalf("register job: %v", err)
	}
	events := make(chan RunEvent, 2)
	m.SetObserver(func(event RunEvent) { events <- event })

	tx, err := d.Begin()
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	receipt, err := m.EnqueueTx(context.Background(), tx, "test", "tx", []byte(`{"n":1}`))
	if err != nil {
		t.Fatalf("enqueue in transaction: %v", err)
	}
	select {
	case event := <-events:
		t.Fatalf("event emitted before commit: %#v", event)
	default:
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit: %v", err)
	}
	assertTxJobRunCount(t, d, 1)
	select {
	case event := <-events:
		t.Fatalf("event emitted by commit alone: %#v", event)
	default:
	}

	m.AnnounceEnqueued(receipt)
	select {
	case event := <-events:
		if event.Type != "enqueued" || event.RunID != receipt.RunID || event.PluginID != "test" || event.JobName != "tx" {
			t.Fatalf("announced event = %#v", event)
		}
	case <-time.After(time.Second):
		t.Fatal("announced event was not delivered")
	}
}

func TestEnqueueTxKeepsActiveRunDeduplication(t *testing.T) {
	d := openTestDB(t)
	m := newTestManager(t, d)
	if err := m.RegisterAdHoc("test", []CronJob{{Name: "tx", Task: func(context.Context, *RunContext) (string, error) { return "ok", nil }}}); err != nil {
		t.Fatalf("register job: %v", err)
	}
	payload := []byte(`{"same":true}`)
	first, err := m.Enqueue("test", "tx", payload)
	if err != nil {
		t.Fatalf("first enqueue: %v", err)
	}

	tx, err := d.Begin()
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	receipt, err := m.EnqueueTx(context.Background(), tx, "test", "tx", payload)
	if err != nil {
		t.Fatalf("transactional duplicate enqueue: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit: %v", err)
	}
	if !receipt.Duplicate || receipt.RunID != first {
		t.Fatalf("duplicate receipt = %#v, first run %d", receipt, first)
	}
	assertTxJobRunCount(t, d, 1)
}

func assertTxJobRunCount(t *testing.T, d interface {
	QueryRow(string, ...any) *sql.Row
}, want int) {
	t.Helper()
	var got int
	if err := d.QueryRow(`SELECT COUNT(*) FROM job_runs`).Scan(&got); err != nil {
		t.Fatalf("count job runs: %v", err)
	}
	if got != want {
		t.Fatalf("job runs = %d, want %d", got, want)
	}
}
