package mastodon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/i5heu/MentisEterna/internal/jobs"
	"github.com/i5heu/MentisEterna/pkg/notetype"
)

// TestCovmasPostStatusValidationEdges pins the action's input validation
// beyond the existing error test: the rune cap boundary, every legal
// visibility, the instance-failure mapping to a 400, and the nil-database
// guard. Failure mode prevented: a validation gap letting an over-long or
// mis-visibility'd toot reach the instance, or a 500 where the caller
// supplied bad input.
func TestCovmasPostStatusValidationEdges(t *testing.T) {
	d := newTestDB(t)
	mock := newMockMastodon(t)
	noteID := createNote(t, d, "Masto")
	saveConfig(t, d, noteID, fmt.Sprintf(`{"instance":%q,"poll_minutes":15}`, mock.instance))
	setStoredToken(t, d, noteID, "tok-1")
	p := &Plugin{}
	ctx := context.Background()

	// Over the 5000-rune cap: rejected before any API call.
	_, err := p.HandleAction(ctx, d, 0, noteID, "post_status",
		json.RawMessage(fmt.Sprintf(`{"status":%q}`, strings.Repeat("x", maxStatusRunes+1))))
	var bad *notetype.BadRequestError
	if !errors.As(err, &bad) {
		t.Fatalf("over-long status must be a BadRequestError, got %v", err)
	}

	// Exactly at the cap: accepted (boundary value).
	if _, err := p.HandleAction(ctx, d, 0, noteID, "post_status",
		json.RawMessage(fmt.Sprintf(`{"status":%q}`, strings.Repeat("y", maxStatusRunes)))); err != nil {
		t.Fatalf("status at the cap must post, got %v", err)
	}

	// Every legal visibility passes through to the instance.
	for _, vis := range []string{VisibilityPublic, VisibilityUnlisted, VisibilityPrivate, VisibilityDirect} {
		if _, err := p.HandleAction(ctx, d, 0, noteID, "post_status",
			json.RawMessage(fmt.Sprintf(`{"status":"hi","visibility":%q}`, vis))); err != nil {
			t.Errorf("visibility %q must be accepted, got %v", vis, err)
		}
	}
	posts, _ := mock.snapshot()
	if len(posts) != 1+len([]string{VisibilityPublic, VisibilityUnlisted, VisibilityPrivate, VisibilityDirect}) {
		t.Fatalf("mock received %d posts", len(posts))
	}

	// Instance failure maps to a caller-visible 400, not a 500.
	errSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = fmt.Fprint(w, `{"error":"boom"}`)
	}))
	defer errSrv.Close()
	failNote := createNote(t, d, "Failing")
	saveConfig(t, d, failNote, fmt.Sprintf(`{"instance":%q}`, errSrv.URL))
	setStoredToken(t, d, failNote, "tok")
	if _, err := p.HandleAction(ctx, d, 0, failNote, "post_status", json.RawMessage(`{"status":"hi"}`)); err != nil {
		var bad *notetype.BadRequestError
		if !errors.As(err, &bad) {
			t.Fatalf("instance failure must map to BadRequestError, got %T: %v", err, err)
		}
	} else {
		t.Fatal("instance failure must fail the action")
	}

	// Nil database: graceful 400, never a panic (harness dry-run path).
	if _, err := p.HandleAction(ctx, nil, 0, noteID, "post_status", json.RawMessage(`{"status":"hi"}`)); err != nil {
		var bad *notetype.BadRequestError
		if !errors.As(err, &bad) {
			t.Fatalf("nil db must be a BadRequestError, got %T: %v", err, err)
		}
	} else {
		t.Fatal("nil db must fail")
	}

	// Instance configured but NO token (login not completed): refused.
	noTok := createNote(t, d, "NoToken")
	saveConfig(t, d, noTok, fmt.Sprintf(`{"instance":%q}`, mock.instance))
	if _, err := p.HandleAction(ctx, d, 0, noTok, "post_status", json.RawMessage(`{"status":"hi"}`)); err != nil {
		var bad *notetype.BadRequestError
		if !errors.As(err, &bad) {
			t.Fatalf("missing token must be a BadRequestError, got %T: %v", err, err)
		}
	} else {
		t.Fatal("missing token must fail")
	}
}

// TestCovmasTestConnectionEdges pins the test_connection contract: provider
// failures are reported IN-BAND (TestResult{OK:false} with a nil action
// error — the settings panel renders the error text), success caches the
// account for the view, and the guards reject nil-db/unconfigured calls.
func TestCovmasTestConnectionEdges(t *testing.T) {
	d := newTestDB(t)
	p := &Plugin{}
	ctx := context.Background()

	// Nil db and unconfigured note are caller errors.
	if _, err := p.HandleAction(ctx, nil, 0, 1, "test_connection", nil); err == nil {
		t.Error("nil db must fail test_connection")
	}
	fresh := createNote(t, d, "Fresh")
	if _, err := p.HandleAction(ctx, d, 0, fresh, "test_connection", nil); err == nil {
		t.Error("unconfigured note must fail test_connection")
	}

	// Provider rejects the token: in-band failure, nil action error.
	unauthorized := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = fmt.Fprint(w, `{"error":"invalid token"}`)
	}))
	defer unauthorized.Close()
	badNote := createNote(t, d, "BadToken")
	saveConfig(t, d, badNote, fmt.Sprintf(`{"instance":%q}`, unauthorized.URL))
	setStoredToken(t, d, badNote, "tok-bad")
	resAny, err := p.HandleAction(ctx, d, 0, badNote, "test_connection", nil)
	if err != nil {
		t.Fatalf("provider failure must be in-band, got action error %v", err)
	}
	res := resAny.(TestResult)
	if res.OK {
		t.Error("OK must be false against a 401 instance")
	}
	if res.Error == "" {
		t.Error("the in-band error text must be set")
	}
	if res.Instance != unauthorized.URL {
		t.Errorf("instance = %q", res.Instance)
	}

	// Success caches the account JSON for the view (no live call needed).
	mock := newMockMastodon(t)
	okNote := createNote(t, d, "OkToken")
	saveConfig(t, d, okNote, fmt.Sprintf(`{"instance":%q}`, mock.instance))
	setStoredToken(t, d, okNote, "tok-1")
	resAny, err = p.HandleAction(ctx, d, 0, okNote, "test_connection", nil)
	if err != nil {
		t.Fatalf("test_connection: %v", err)
	}
	res = resAny.(TestResult)
	if !res.OK || res.Acct != "alice@example.org" || res.DisplayName == "" || res.URL == "" {
		t.Errorf("success result incomplete: %+v", res)
	}
	var cached string
	if err := d.QueryRow(`SELECT account_json FROM ct_mastodon_config WHERE note_id = ?`, okNote).Scan(&cached); err != nil {
		t.Fatalf("read cached account: %v", err)
	}
	if !strings.Contains(cached, "alice@example.org") {
		t.Errorf("account not cached for the view: %q", cached)
	}
}

// TestCovmasRefreshNotificationsEdges pins the refresh action: unconfigured
// notes and instance failures are 400s, notifications with empty ids are
// skipped (never persisted), and last_refresh is stamped for the cron
// throttle.
func TestCovmasRefreshNotificationsEdges(t *testing.T) {
	d := newTestDB(t)
	p := &Plugin{}
	ctx := context.Background()

	fresh := createNote(t, d, "Fresh")
	if _, err := p.HandleAction(ctx, d, 0, fresh, "refresh_notifications", nil); err == nil {
		t.Error("unconfigured note must fail refresh_notifications")
	}

	// Instance failure maps to a 400.
	errSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer errSrv.Close()
	failNote := createNote(t, d, "Failing")
	saveConfig(t, d, failNote, fmt.Sprintf(`{"instance":%q}`, errSrv.URL))
	setStoredToken(t, d, failNote, "tok")
	if _, err := p.HandleAction(ctx, d, 0, failNote, "refresh_notifications", nil); err == nil {
		t.Error("instance failure must fail refresh_notifications")
	} else {
		var bad *notetype.BadRequestError
		if !errors.As(err, &bad) {
			t.Fatalf("instance failure must be a BadRequestError, got %T", err)
		}
	}

	// Empty-id notifications are skipped; last_refresh is stamped.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, `[
			{"id":"","type":"mention","created_at":"2026-06-01T11:00:00.000Z","account":{"acct":"ghost@example.org"}},
			{"id":"n1","type":"follow","created_at":"2026-06-01T10:00:00.000Z","account":{"acct":"bob@example.org"}}
		]`)
	}))
	defer srv.Close()
	noteID := createNote(t, d, "Masto")
	saveConfig(t, d, noteID, fmt.Sprintf(`{"instance":%q,"poll_minutes":15}`, srv.URL))
	setStoredToken(t, d, noteID, "tok")
	resAny, err := p.HandleAction(ctx, d, 0, noteID, "refresh_notifications", nil)
	if err != nil {
		t.Fatalf("refresh_notifications: %v", err)
	}
	res := resAny.(RefreshResult)
	if res.NewCount != 1 || res.Total != 1 {
		t.Errorf("result = %+v, want 1 new / 1 total (empty id skipped)", res)
	}
	row, ok, err := loadConfigRow(d, noteID)
	if err != nil || !ok {
		t.Fatalf("loadConfigRow: %v ok=%v", err, ok)
	}
	if row.LastRefresh == "" {
		t.Error("last_refresh must be stamped for the cron throttle")
	}
}

// TestCovmasClearTokenEdges pins the Disconnect action: nil db is a 400 and
// the result payload tells the frontend the token is gone.
func TestCovmasClearTokenEdges(t *testing.T) {
	d := newTestDB(t)
	p := &Plugin{}
	ctx := context.Background()

	if _, err := p.HandleAction(ctx, nil, 0, 1, "clear_token", nil); err == nil {
		t.Error("nil db must fail clear_token")
	} else {
		var bad *notetype.BadRequestError
		if !errors.As(err, &bad) {
			t.Fatalf("nil db must be a BadRequestError, got %T", err)
		}
	}

	noteID := createNote(t, d, "Masto")
	saveConfig(t, d, noteID, `{"instance":"https://mastodon.social"}`)
	setStoredToken(t, d, noteID, "tok")
	resAny, err := p.HandleAction(ctx, d, 0, noteID, "clear_token", nil)
	if err != nil {
		t.Fatalf("clear_token: %v", err)
	}
	m, ok := resAny.(map[string]any)
	if !ok || m["cleared"] != true || m["access_token_set"] != false {
		t.Errorf("result = %#v, want cleared=true access_token_set=false", resAny)
	}
}

// TestCovmasStartOAuthMalformedParams pins the params-decode guard of the
// start_oauth action (malformed JSON is a 400, not a 500).
func TestCovmasStartOAuthMalformedParams(t *testing.T) {
	d := newTestDB(t)
	noteID := createNote(t, d, "Masto")
	_, err := (&Plugin{}).HandleAction(context.Background(), d, 0, noteID, "start_oauth", json.RawMessage(`{oops`))
	var bad *notetype.BadRequestError
	if !errors.As(err, &bad) {
		t.Fatalf("malformed params must be a BadRequestError, got %T: %v", err, err)
	}
}

// TestCovmasTrimNotificationsCap pins the retention cap: beyond the newest
// 100 rows per note the oldest are trimmed, and the newest survive (ordered
// by created_at, then notification id).
func TestCovmasTrimNotificationsCap(t *testing.T) {
	d := newTestDB(t)
	noteID := createNote(t, d, "Masto")

	// Plant 105 rows with strictly increasing timestamps.
	for i := 0; i < 105; i++ {
		if _, err := d.Exec(`INSERT INTO ct_mastodon_notifications
			(note_id, notification_id, type, created_at) VALUES (?, ?, 'mention', ?)`,
			noteID, fmt.Sprintf("n%03d", i), fmt.Sprintf("2026-06-01T10:%02d:%02d.000Z", i/60, i%60)); err != nil {
			t.Fatalf("insert %d: %v", i, err)
		}
	}
	if err := trimNotifications(d, noteID); err != nil {
		t.Fatalf("trimNotifications: %v", err)
	}
	total, err := countNotifications(d, noteID)
	if err != nil {
		t.Fatalf("count: %v", err)
	}
	if total != notificationsCap {
		t.Fatalf("trimmed to %d rows, want the cap %d", total, notificationsCap)
	}
	// The newest row survives; the oldest is gone.
	var newest, oldest string
	if err := d.QueryRow(`SELECT notification_id FROM ct_mastodon_notifications WHERE note_id = ? ORDER BY created_at DESC, notification_id DESC LIMIT 1`, noteID).Scan(&newest); err != nil {
		t.Fatalf("newest: %v", err)
	}
	if err := d.QueryRow(`SELECT notification_id FROM ct_mastodon_notifications WHERE note_id = ? ORDER BY created_at ASC, notification_id ASC LIMIT 1`, noteID).Scan(&oldest); err != nil {
		t.Fatalf("oldest: %v", err)
	}
	if newest != "n104" {
		t.Errorf("newest kept = %q, want n104", newest)
	}
	if oldest != "n005" {
		t.Errorf("oldest kept = %q, want n005 (the 5 oldest trimmed)", oldest)
	}
}

// TestCovmasPollDueBoundaries pins the throttle arithmetic around the
// interval boundary (the existing test only covers the always-due cases).
func TestCovmasPollDueBoundaries(t *testing.T) {
	now := time.Now().UTC()
	stamp := func(d time.Duration) string { return now.Add(d).Format("2006-01-02T15:04:05.000Z") }
	cases := map[string]struct {
		last string
		mins int
		want bool
	}{
		// Just stamped: not due.
		"fresh stamp": {last: stamp(0), mins: 15, want: false},
		// Inside the interval: not due.
		"inside interval": {last: stamp(-14 * time.Minute), mins: 15, want: false},
		// Past the interval: due.
		"past interval": {last: stamp(-16 * time.Minute), mins: 15, want: true},
		// A one-minute poll throttles harder.
		"one minute poll fresh": {last: stamp(-30 * time.Second), mins: 1, want: false},
		"one minute poll due":   {last: stamp(-2 * time.Minute), mins: 1, want: true},
	}
	for name, tc := range cases {
		tc := tc
		t.Run(name, func(t *testing.T) {
			if got := pollDue(tc.last, tc.mins); got != tc.want {
				t.Fatalf("pollDue(%q, %d) = %v, want %v", tc.last, tc.mins, got, tc.want)
			}
		})
	}
}

// TestCovmasTrimForJSON pins the response bounding helper: over-long strings
// are capped with an ellipsis, short ones are trimmed, and the exact
// boundary is left untouched.
func TestCovmasTrimForJSON(t *testing.T) {
	if got := trimForJSON("  hello  ", 10); got != "hello" {
		t.Errorf("short string = %q, want trimmed", got)
	}
	if got := trimForJSON(strings.Repeat("a", 10), 10); got != strings.Repeat("a", 10) {
		t.Errorf("exact-boundary string must be untouched, got %q", got)
	}
	got := trimForJSON(strings.Repeat("b", 11), 10)
	if got != strings.Repeat("b", 10)+"…" {
		t.Errorf("over-long string = %q, want 10 runes + ellipsis", got)
	}
	// Multi-byte runes count as runes, not bytes.
	got = trimForJSON(strings.Repeat("ä", 11), 10)
	if got != strings.Repeat("ä", 10)+"…" {
		t.Errorf("rune-aware cap broken: %q", got)
	}
}

// TestCovmasRefreshDueNotesEdges pins the cron body's edge cases: nil db and
// malformed payloads fail, the note_id filter without force still respects
// the throttle, non-positive poll_minutes fall back to the default, one
// unreachable instance never aborts the others, and an unknown note id is a
// no-op.
func TestCovmasRefreshDueNotesEdges(t *testing.T) {
	ctx := context.Background()

	if _, err := refreshDueNotes(ctx, nil, nil); err == nil {
		t.Error("nil db must fail")
	}
	d := newTestDB(t)
	if _, err := refreshDueNotes(ctx, d, []byte(`{oops`)); err == nil {
		t.Error("malformed payload must fail")
	}

	mock := newMockMastodon(t)

	// A note throttled by a fresh last_refresh: the note_id filter without
	// force must NOT refresh it.
	fresh := createNote(t, d, "fresh")
	saveConfig(t, d, fresh, fmt.Sprintf(`{"instance":%q,"poll_minutes":15}`, mock.instance))
	setStoredToken(t, d, fresh, "tok")
	if _, err := d.Exec(`UPDATE ct_mastodon_config SET last_refresh = ? WHERE note_id = ?`, nowUTC(), fresh); err != nil {
		t.Fatalf("stamp: %v", err)
	}
	n, err := refreshDueNotes(ctx, d, marshalNoErr(t, map[string]any{"note_id": fresh}))
	if err != nil || n != 0 {
		t.Fatalf("throttled note_id filter = (%d, %v), want (0, nil)", n, err)
	}

	// poll_minutes <= 0 (legacy row) falls back to the 15-minute default
	// and an empty last_refresh is due.
	legacy := createNote(t, d, "legacy")
	if _, err := d.Exec(`INSERT INTO ct_mastodon_config (note_id, instance, access_token, poll_minutes) VALUES (?, ?, 'tok', 0)`, legacy, mock.instance); err != nil {
		t.Fatalf("plant legacy row: %v", err)
	}
	n, err = refreshDueNotes(ctx, d, marshalNoErr(t, map[string]any{"note_id": legacy, "force": true}))
	if err != nil || n != 1 {
		t.Fatalf("legacy row refresh = (%d, %v), want (1, nil)", n, err)
	}

	// One unreachable instance must not abort the others.
	dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	deadURL := dead.URL
	dead.Close() // connection refused from now on
	deadNote := createNote(t, d, "dead")
	saveConfig(t, d, deadNote, fmt.Sprintf(`{"instance":%q,"poll_minutes":15}`, deadURL))
	setStoredToken(t, d, deadNote, "tok")
	liveNote := createNote(t, d, "live")
	saveConfig(t, d, liveNote, fmt.Sprintf(`{"instance":%q,"poll_minutes":15}`, mock.instance))
	setStoredToken(t, d, liveNote, "tok")

	n, err = refreshDueNotes(ctx, d, nil)
	if err != nil {
		t.Fatalf("refreshDueNotes: %v", err)
	}
	// dead fails, live + legacy (stamped by the forced run above — fresh
	// now) ... only notes whose throttle elapsed count; assert the live
	// note was refreshed and the dead one did not abort the run.
	if n < 1 {
		t.Fatalf("refreshed %d notes, want at least the live one", n)
	}
	total, err := countNotifications(d, liveNote)
	if err != nil || total != 2 {
		t.Fatalf("live note has %d notifications (err %v), want 2", total, err)
	}
	total, err = countNotifications(d, deadNote)
	if err != nil || total != 0 {
		t.Fatalf("dead note must have 0 notifications (err %v), got %d", err, total)
	}

	// Unknown note id: no-op, no error.
	n, err = refreshDueNotes(ctx, d, marshalNoErr(t, map[string]any{"note_id": 999999, "force": true}))
	if err != nil || n != 0 {
		t.Fatalf("unknown note_id = (%d, %v), want (0, nil)", n, err)
	}
}

// TestCovmasCronJobContract pins the cron definition and its task closure:
// one 15-minute job whose task reports a human-readable summary and
// propagates payload errors.
func TestCovmasCronJobContract(t *testing.T) {
	jobsList := (&Plugin{}).CronJobs()
	if len(jobsList) != 1 {
		t.Fatalf("want exactly 1 cron job, got %d", len(jobsList))
	}
	job := jobsList[0]
	if job.Name != "refresh_notifications" || job.Schedule != "@every 15m" || job.Timeout != 2*time.Minute || job.Task == nil {
		t.Fatalf("cron contract broken: %+v", job)
	}

	d := newTestDB(t)
	// No notes: a zero-summary, no error.
	res, err := job.Task(context.Background(), &jobs.RunContext{DB: d})
	if err != nil {
		t.Fatalf("task: %v", err)
	}
	if res != "refreshed notifications for 0 mastodon notes" {
		t.Errorf("task result = %q", res)
	}

	// A due configured note refreshes through the task.
	mock := newMockMastodon(t)
	noteID := createNote(t, d, "Masto")
	saveConfig(t, d, noteID, fmt.Sprintf(`{"instance":%q,"poll_minutes":15}`, mock.instance))
	setStoredToken(t, d, noteID, "tok")
	res, err = job.Task(context.Background(), &jobs.RunContext{DB: d})
	if err != nil {
		t.Fatalf("task: %v", err)
	}
	if res != "refreshed notifications for 1 mastodon notes" {
		t.Errorf("task result = %q", res)
	}

	// A malformed payload propagates as a task error (the scheduler logs
	// it; the run must not silently succeed).
	if _, err := job.Task(context.Background(), &jobs.RunContext{DB: d, Payload: []byte(`{oops`)}); err == nil {
		t.Error("malformed payload must fail the task")
	}
}

// TestCovmasFlattenNotificationEdges pins the flattener's fallback rules:
// an empty display name falls back to the username, a missing status leaves
// the status fields empty, and id/type are capped.
func TestCovmasFlattenNotificationEdges(t *testing.T) {
	n := flattenNotification(rawNotification{
		ID:        strings.Repeat("i", 600),
		Type:      "mention",
		CreatedAt: "2026-06-01T10:00:00.000Z",
		Account: Account{
			Acct:     "bob@example.org",
			Username: "bob",
			// DisplayName deliberately empty → username fallback.
		},
		Status: nil,
	}, "2026-06-01T10:05:00.000Z")
	if n.DisplayName != "bob" {
		t.Errorf("display name = %q, want the username fallback", n.DisplayName)
	}
	if n.StatusText != "" || n.StatusURL != "" {
		t.Errorf("status-less notification must have empty status fields, got %+v", n)
	}
	if len([]rune(n.ID)) > maxNameLength+1 {
		t.Errorf("id not capped: %d runes", len([]rune(n.ID)))
	}
	if n.FetchedAt != "2026-06-01T10:05:00.000Z" {
		t.Errorf("fetched_at = %q", n.FetchedAt)
	}
}

// TestCovmasClosedDBErrorPaths pins that database failures inside the
// action/persistence helpers propagate as errors (a silent success would
// make the UI claim a disconnect or trim happened when nothing did).
func TestCovmasClosedDBErrorPaths(t *testing.T) {
	ctx := context.Background()
	d := newTestDB(t)
	noteID := createNote(t, d, "Masto")
	saveConfig(t, d, noteID, `{"instance":"https://mastodon.social"}`)
	setStoredToken(t, d, noteID, "tok")
	if err := d.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	if _, err := (&Plugin{}).HandleAction(ctx, d, 0, noteID, "clear_token", nil); err == nil {
		t.Error("clear_token on a closed db must error")
	}
	if err := trimNotifications(d, noteID); err == nil {
		t.Error("trimNotifications on a closed db must error")
	}
	if _, err := countNotifications(d, noteID); err == nil {
		t.Error("countNotifications on a closed db must error")
	}
	// syncNotifications fails at the fetch (no instance reachable through
	// a closed db is irrelevant — the fetch itself fails first against an
	// unreachable instance).
	dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	deadURL := dead.URL
	dead.Close()
	row := configRow{NoteID: noteID, Instance: deadURL, Token: "tok"}
	if _, err := syncNotifications(ctx, d, row); err == nil {
		t.Error("syncNotifications against an unreachable instance must error")
	}
}
