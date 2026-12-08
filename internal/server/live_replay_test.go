package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/i5heu/MentisEterna/pkg/notetype/mastodon"
)

// TestLiveReadyCarriesCurrentSeq pins the reconnect-contract half of the
// ready frame: a client that has seen events compares ready.seq with its own
// last seen seq and decides whether to ask for an exact replay.
func TestLiveReadyCarriesCurrentSeq(t *testing.T) {
	s := newTestServer(t)
	token := createTestSession(t, s)
	_, wsURL := newLiveTestHTTPServer(t, s)

	conn, _, err := dialLiveWebSocket(t, wsURL, token, "")
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	ready := requireLiveMessageType(t, conn, liveTypeReady)
	if ready.Seq != 0 {
		t.Fatalf("fresh server ready.seq = %d, want 0", ready.Seq)
	}
	_ = conn.Close()

	s.notifyNotesChanged("updated", 1)
	s.notifyNotesChanged("updated", 2)

	conn2, _, err := dialLiveWebSocket(t, wsURL, token, "")
	if err != nil {
		t.Fatalf("re-dial: %v", err)
	}
	defer func() { _ = conn2.Close() }()
	ready2 := requireLiveMessageType(t, conn2, liveTypeReady)
	if ready2.Seq != 2 {
		t.Fatalf("ready.seq after two events = %d, want 2", ready2.Seq)
	}
}

// TestReplayRequestReplaysMissedEvents drives the full reconnect catch-up
// contract: the client reports its last seen seq and receives exactly the
// events it missed — in seq order, with no duplicates of what it already
// saw.
func TestReplayRequestReplaysMissedEvents(t *testing.T) {
	s := newTestServer(t)
	token := createTestSession(t, s)
	_, wsURL := newLiveTestHTTPServer(t, s)

	conn, _, err := dialLiveWebSocket(t, wsURL, token, "")
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	requireLiveMessageType(t, conn, liveTypeReady)

	s.notifyNotesChanged("created", 1) // seq 1
	s.notifyNotesChanged("updated", 2)  // seq 2
	seen1 := requireLiveMessageType(t, conn, liveTypeNotesChange)
	seen2 := requireLiveMessageType(t, conn, liveTypeNotesChange)
	if seen1.Seq != 1 || seen2.Seq != 2 {
		t.Fatalf("live events seq = %d,%d, want 1,2", seen1.Seq, seen2.Seq)
	}
	_ = conn.Close()

	// Events 3 and 4 happen while the client is gone.
	s.notifyNotesChanged("pin_changed", 1)    // seq 3
	s.notifyNotesChanged("privacy_changed", 2) // seq 4

	conn2, _, err := dialLiveWebSocket(t, wsURL, token, "")
	if err != nil {
		t.Fatalf("re-dial: %v", err)
	}
	defer func() { _ = conn2.Close() }()
	ready := requireLiveMessageType(t, conn2, liveTypeReady)
	if ready.Seq != 4 {
		t.Fatalf("ready.seq = %d, want 4", ready.Seq)
	}

	if err := conn2.WriteJSON(liveMessage{Type: liveTypeReplayRequest, LastSeq: 2}); err != nil {
		t.Fatalf("write replay_request: %v", err)
	}
	replayed3 := requireLiveMessageType(t, conn2, liveTypeNotesChange)
	replayed4 := requireLiveMessageType(t, conn2, liveTypeNotesChange)
	if replayed3.Seq != 3 || replayed3.Reason != "pin_changed" {
		t.Fatalf("replayed event 3 = seq %d reason %q, want seq 3 pin_changed", replayed3.Seq, replayed3.Reason)
	}
	if replayed4.Seq != 4 || replayed4.Reason != "privacy_changed" {
		t.Fatalf("replayed event 4 = seq %d reason %q, want seq 4 privacy_changed", replayed4.Seq, replayed4.Reason)
	}
}

// TestReplayRequestGapSendsResync pins the fallback: when the log no longer
// reaches back to the client's last seen seq (or the client claims a seq
// from the future), the server answers with live.resync carrying the
// current seq so the client can refetch everything and resume from there.
func TestReplayRequestGapSendsResync(t *testing.T) {
	s := newTestServer(t)
	token := createTestSession(t, s)
	_, wsURL := newLiveTestHTTPServer(t, s)

	// Shrink the log so the four published events evict the first two.
	s.liveHub.logMaxEvents = 2
	s.notifyNotesChanged("updated", 1)
	s.notifyNotesChanged("updated", 2)
	s.notifyNotesChanged("updated", 3)
	s.notifyNotesChanged("updated", 4)

	conn, _, err := dialLiveWebSocket(t, wsURL, token, "")
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer func() { _ = conn.Close() }()
	requireLiveMessageType(t, conn, liveTypeReady)

	if err := conn.WriteJSON(liveMessage{Type: liveTypeReplayRequest, LastSeq: 1}); err != nil {
		t.Fatalf("write replay_request: %v", err)
	}
	resync := requireLiveMessageType(t, conn, liveTypeResync)
	if resync.Seq != 4 {
		t.Fatalf("resync.seq = %d, want 4", resync.Seq)
	}

	// A client claiming a seq from the future gets the same recovery.
	if err := conn.WriteJSON(liveMessage{Type: liveTypeReplayRequest, LastSeq: 99}); err != nil {
		t.Fatalf("write replay_request: %v", err)
	}
	requireLiveMessageType(t, conn, liveTypeResync)
}

// TestReplayRequestCoversWholeLog pins that last_seq 0 replays the entire
// retained log (the honest interpretation of "I have seen nothing"), and
// that a client exactly in sync gets nothing at all.
func TestReplayRequestCoversWholeLog(t *testing.T) {
	s := newTestServer(t)
	token := createTestSession(t, s)
	_, wsURL := newLiveTestHTTPServer(t, s)

	conn, _, err := dialLiveWebSocket(t, wsURL, token, "")
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	requireLiveMessageType(t, conn, liveTypeReady)

	s.notifyNotesChanged("created", 1)
	s.notifyNotesChanged("updated", 2)
	requireLiveMessageType(t, conn, liveTypeNotesChange)
	requireLiveMessageType(t, conn, liveTypeNotesChange)

	if err := conn.WriteJSON(liveMessage{Type: liveTypeReplayRequest, LastSeq: 0}); err != nil {
		t.Fatalf("write replay_request: %v", err)
	}
	first := requireLiveMessageType(t, conn, liveTypeNotesChange)
	second := requireLiveMessageType(t, conn, liveTypeNotesChange)
	if first.Seq != 1 || second.Seq != 2 {
		t.Fatalf("whole-log replay seq = %d,%d, want 1,2", first.Seq, second.Seq)
	}

	// In sync (the client has seen everything): the replay delivers nothing
	// and no control frame follows — assert via a short-read timeout.
	if err := conn.WriteJSON(liveMessage{Type: liveTypeReplayRequest, LastSeq: 2}); err != nil {
		t.Fatalf("write replay_request: %v", err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
	var extra liveMessage
	if err := conn.ReadJSON(&extra); err == nil {
		t.Fatalf("in-sync replay delivered %q, want nothing", extra.Type)
	}
	_ = conn.Close()
}

// TestReplayLogExcludesEphemeralFrames pins that only state-change events
// are sequenced and retained: device traffic and edit presence are ephemeral
// by design (the device queue has its own persisted redelivery; presence is
// only meaningful live) and must never appear in a replay.
func TestReplayLogExcludesEphemeralFrames(t *testing.T) {
	s := newTestServer(t)
	token := createTestSession(t, s)
	_, wsURL := newLiveTestHTTPServer(t, s)

	connA, _, err := dialLiveWebSocket(t, wsURL, token, "")
	if err != nil {
		t.Fatalf("dial A: %v", err)
	}
	defer func() { _ = connA.Close() }()
	requireLiveMessageType(t, connA, liveTypeReady)

	connB, _, err := dialLiveWebSocket(t, wsURL, token, "")
	if err != nil {
		t.Fatalf("dial B: %v", err)
	}
	defer func() { _ = connB.Close() }()
	requireLiveMessageType(t, connB, liveTypeReady)

	// edit presence + device traffic between the two connections.
	if err := connA.WriteJSON(liveMessage{Type: liveTypeEditSync, NoteID: 7, Editing: boolPtr(true), DeviceID: "devA"}); err != nil {
		t.Fatalf("write edit.sync: %v", err)
	}
	editMsg := requireLiveMessageType(t, connB, liveTypeEditSync)
	if editMsg.Seq != 0 {
		t.Fatalf("edit.sync carried seq %d, want 0 (ephemeral)", editMsg.Seq)
	}

	if err := connA.WriteJSON(liveMessage{Type: liveTypeDeviceHello, DeviceID: "devA"}); err != nil {
		t.Fatalf("write device.hello: %v", err)
	}
	online := requireLiveMessageType(t, connB, liveTypeDeviceOnline)
	if online.Seq != 0 {
		t.Fatalf("device.online carried seq %d, want 0 (ephemeral)", online.Seq)
	}

	// One state-change event, then a replay of everything: exactly that one
	// event comes back.
	s.notifyNotesChanged("updated", 7)
	requireLiveMessageType(t, connB, liveTypeNotesChange)

	if err := connB.WriteJSON(liveMessage{Type: liveTypeReplayRequest, LastSeq: 0}); err != nil {
		t.Fatalf("write replay_request: %v", err)
	}
	replayed := requireLiveMessageType(t, connB, liveTypeNotesChange)
	if replayed.Seq != 1 || replayed.NoteIDs[0] != 7 {
		t.Fatalf("replay returned %+v, want the single notes.changed seq 1 note 7", replayed)
	}
}

// TestReplaySeqStrictlyMonotonicConcurrent hammers concurrent publishers
// and asserts every client observes strictly seq-ordered events — publish
// order and delivery order may not diverge.
func TestReplaySeqStrictlyMonotonicConcurrent(t *testing.T) {
	s := newTestServer(t)
	token := createTestSession(t, s)
	_, wsURL := newLiveTestHTTPServer(t, s)

	conn, _, err := dialLiveWebSocket(t, wsURL, token, "")
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer func() { _ = conn.Close() }()
	requireLiveMessageType(t, conn, liveTypeReady)

	// 4 publishers x 16 events = 64 total — exactly the per-client send
	// buffer capacity, so the (slow-starting) write loop can never fall far
	// enough behind to trigger the hub's wedged-client eviction; the test
	// asserts ordering, not backpressure.
	const publishers = 4
	const perPublisher = 16
	done := make(chan struct{})
	for p := 0; p < publishers; p++ {
		go func() {
			for i := 0; i < perPublisher; i++ {
				s.notifyNotesChanged("updated", 1)
			}
			done <- struct{}{}
		}()
	}
	for p := 0; p < publishers; p++ {
		<-done
	}

	last := int64(0)
	for i := 0; i < publishers*perPublisher; i++ {
		msg := requireLiveMessageType(t, conn, liveTypeNotesChange)
		if msg.Seq <= last {
			t.Fatalf("event seq %d arrived after %d (order violation)", msg.Seq, last)
		}
		last = msg.Seq
	}
	if last != int64(publishers*perPublisher) {
		t.Fatalf("last seq = %d, want %d", last, publishers*perPublisher)
	}
}

// TestMastodonOAuthCallbackSuccessBroadcastsNoteChange pins the event-driven
// OAuth completion: the callback broadcasts notes.changed (reason
// oauth_completed) so the original tab refreshes itself over the live event
// stream instead of polling.
func TestMastodonOAuthCallbackSuccessBroadcastsNoteChange(t *testing.T) {
	// The SSRF dial guard refuses httptest listeners on 127.0.0.1; the mock
	// instance below lives on one.
	mastodon.SetAllowPrivateHostsForTest(true)
	defer mastodon.SetAllowPrivateHostsForTest(false)

	s := newTestServer(t)
	token := createTestSession(t, s)
	noteID, state := mastodonOAuthMockInstanceFixture(t, s)

	_, wsURL := newLiveTestHTTPServer(t, s)
	conn, _, err := dialLiveWebSocket(t, wsURL, token, "")
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer func() { _ = conn.Close() }()
	requireLiveMessageType(t, conn, liveTypeReady)

	r := httptest.NewRequest(http.MethodGet, "/oauth/mastodon/callback?code=code-ok&state="+state, nil)
	r.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	s.handleMastodonOAuthCallback(w, r)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Logged in as") {
		t.Fatalf("callback: status %d body %q", w.Code, w.Body.String())
	}

	evt := requireLiveMessageType(t, conn, liveTypeNotesChange)
	if evt.Reason != "oauth_completed" || len(evt.NoteIDs) != 1 || evt.NoteIDs[0] != noteID {
		t.Fatalf("notes.changed = reason %q ids %v, want oauth_completed [%d]", evt.Reason, evt.NoteIDs, noteID)
	}
}

// mastodonOAuthMockInstanceFixture inserts a mastodon note plus a pending
// OAuth state whose instance points at a local mock instance that accepts the
// code exchange and verifies credentials.
func mastodonOAuthMockInstanceFixture(t *testing.T, s *Server) (noteID int64, state string) {
	t.Helper()
	if err := (&mastodon.Plugin{}).InitSchema(s.db.DB); err != nil {
		t.Fatalf("mastodon schema: %v", err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/oauth/token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"tok-mock","token_type":"Bearer","scope":"read"}`))
	})
	mux.HandleFunc("/api/v1/accounts/verify_credentials", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"1","username":"alice","acct":"alice@example.org","display_name":"Alice","url":"https://example.org/@alice","avatar":"https://example.org/a.png"}`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	res, err := s.db.Exec(`INSERT INTO notes (title, type) VALUES ('Masto Mock', 'mastodon')`)
	if err != nil {
		t.Fatalf("insert note: %v", err)
	}
	noteID, err = res.LastInsertId()
	if err != nil {
		t.Fatalf("note id: %v", err)
	}
	state = "state-mock"
	_, err = s.db.Exec(`
		INSERT INTO ct_mastodon_oauth (note_id, instance, client_id, client_secret, redirect_uri, state, created_at)
		VALUES (?, ?, 'cid', 'csec', ?, ?, ?)`,
		noteID, srv.URL, srv.URL+"/oauth/mastodon/callback", state, time.Now().UTC().Format("2006-01-02T15:04:05.000Z"))
	if err != nil {
		t.Fatalf("insert oauth row: %v", err)
	}
	return noteID, state
}

func boolPtr(b bool) *bool { return &b }
