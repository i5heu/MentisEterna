package server

// Regression tests for session revocation terminating websockets (two L10,
// fix 3): logout closes the user's live connections immediately, and the hub
// janitor re-validates open sockets' session tokens periodically.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/i5heu/MentisEterna/internal/db"
)

func TestLogoutClosesUserWebsockets(t *testing.T) {
	s := newTestServer(t)
	token := createTestSession(t, s)
	otherToken, _, err := s.db.CreateSession("admin") // same user, other session
	if err != nil {
		t.Fatalf("create second session: %v", err)
	}
	bobToken, _, err := s.db.CreateSession("bob") // different user
	if err != nil {
		t.Fatalf("create bob session: %v", err)
	}

	httpServer, wsURL := newLiveTestHTTPServer(t, s)

	dial := func(tok string) *websocket.Conn {
		conn, _, err := dialLiveWebSocket(t, wsURL, tok, httpServer.URL)
		if err != nil {
			t.Fatalf("dial: %v", err)
		}
		requireLiveMessageType(t, conn, liveTypeReady)
		return conn
	}
	connA := dial(token)
	defer func() { _ = connA.Close() }()
	connB := dial(otherToken)
	defer func() { _ = connB.Close() }()
	connBob := dial(bobToken)
	defer func() { _ = connBob.Close() }()

	// Log out session A through the production handler.
	r := httptest.NewRequest(http.MethodPost, "/logout", nil)
	r.AddCookie(&http.Cookie{Name: authCookieName, Value: token})
	w := httptest.NewRecorder()
	s.handleLogout(w, r)
	if w.Code != http.StatusNoContent {
		t.Fatalf("logout status = %d, want 204", w.Code)
	}

	// Both of the user's connections are closed (CloseUser targets the
	// username, per the directed fix); the other user's connection lives.
	assertConnClosed(t, connA, "logged-out session")
	assertConnClosed(t, connB, "same user's other session")
	assertConnOpen(t, connBob, "different user")
}

func TestJanitorRevalidationClosesRevokedSessions(t *testing.T) {
	d, err := db.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })

	token, _, err := d.CreateSession("admin")
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	liveToken, _, err := d.CreateSession("admin")
	if err != nil {
		t.Fatalf("create live session: %v", err)
	}

	hub := newLiveHub()
	hub.validateSession = func(tok string) error {
		_, err := d.ValidateSession(tok)
		return err
	}

	newClient := func(tok string) *liveClient {
		c := &liveClient{
			hub:          hub,
			send:         make(chan liveMessage, 16),
			stop:         make(chan struct{}),
			username:     "admin",
			sessionToken: tok,
		}
		hub.register(c)
		return c
	}
	revoked := newClient(token)
	alive := newClient(liveToken)
	noToken := newClient("")

	if err := d.DeleteSession(token); err != nil {
		t.Fatalf("delete session: %v", err)
	}
	hub.revalidateSessions()

	assertClientRemoved(t, hub, revoked, "revoked session")
	assertClientPresent(t, hub, alive, "still-valid session")
	assertClientPresent(t, hub, noToken, "token-less test client")
}

func TestJanitorTickerClosesExpiredSessionSocket(t *testing.T) {
	d, err := db.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })

	token, _, err := d.CreateSession("admin")
	if err != nil {
		t.Fatalf("create session: %v", err)
	}

	hub := newLiveHub()
	hub.validateSession = func(tok string) error {
		_, err := d.ValidateSession(tok)
		return err
	}
	hub.janitorInterval = 20 * time.Millisecond

	c := &liveClient{
		hub:          hub,
		send:         make(chan liveMessage, 16),
		stop:         make(chan struct{}),
		username:     "admin",
		sessionToken: token,
	}
	hub.register(c)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	hub.startJanitor(ctx)

	if err := d.DeleteSession(token); err != nil {
		t.Fatalf("delete session: %v", err)
	}

	deadline := time.Now().Add(3 * time.Second)
	for {
		hub.mu.RLock()
		_, present := hub.clients[c]
		hub.mu.RUnlock()
		if !present {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("janitor ticker never closed the revoked session's connection")
		}
		time.Sleep(10 * time.Millisecond)
	}
	select {
	case <-c.stop:
	default:
		t.Fatal("stop channel not closed for the revoked connection")
	}
}

func TestCloseUserOnlyTargetsUsername(t *testing.T) {
	hub := newLiveHub()
	mk := func(username string) *liveClient {
		c := &liveClient{hub: hub, send: make(chan liveMessage, 16), stop: make(chan struct{}), username: username}
		hub.register(c)
		return c
	}
	alice := mk("alice")
	bob := mk("bob")

	hub.CloseUser("alice")

	assertClientRemoved(t, hub, alice, "alice")
	assertClientPresent(t, hub, bob, "bob")

	// Closing a user with no connections is a no-op.
	hub.CloseUser("ghost")
	assertClientPresent(t, hub, bob, "bob after ghost close")
}

func TestCloseOtherUserSessionsKeepsCurrentToken(t *testing.T) {
	hub := newLiveHub()
	mk := func(tok string) *liveClient {
		c := &liveClient{hub: hub, send: make(chan liveMessage, 16), stop: make(chan struct{}), username: "admin", sessionToken: tok}
		hub.register(c)
		return c
	}
	current := mk("tok-current")
	other := mk("tok-other")

	hub.CloseOtherUserSessions("admin", "tok-current")

	assertClientPresent(t, hub, current, "current session")
	assertClientRemoved(t, hub, other, "other session")
}

// --- helpers ---

func assertConnClosed(t *testing.T, conn *websocket.Conn, what string) {
	t.Helper()
	if err := conn.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatalf("set read deadline: %v", err)
	}
	var msg liveMessage
	if err := conn.ReadJSON(&msg); err == nil {
		t.Fatalf("%s: connection still open (read %+v), want closed", what, msg)
	}
}

func assertConnOpen(t *testing.T, conn *websocket.Conn, what string) {
	t.Helper()
	// A ping must still be answered with a pong.
	if err := conn.WriteJSON(liveMessage{Type: "ping"}); err != nil {
		t.Fatalf("%s: write ping: %v", what, err)
	}
	if err := conn.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatalf("set read deadline: %v", err)
	}
	var msg liveMessage
	if err := conn.ReadJSON(&msg); err != nil {
		t.Fatalf("%s: connection unexpectedly closed: %v", what, err)
	}
	if msg.Type != "pong" {
		t.Fatalf("%s: got %q, want pong", what, msg.Type)
	}
}

func assertClientRemoved(t *testing.T, hub *liveHub, c *liveClient, what string) {
	t.Helper()
	hub.mu.RLock()
	_, present := hub.clients[c]
	hub.mu.RUnlock()
	if present {
		t.Fatalf("%s: client still registered, want removed", what)
	}
	select {
	case <-c.stop:
	default:
		t.Fatalf("%s: stop channel not closed", what)
	}
}

func assertClientPresent(t *testing.T, hub *liveHub, c *liveClient, what string) {
	t.Helper()
	hub.mu.RLock()
	_, present := hub.clients[c]
	hub.mu.RUnlock()
	if !present {
		t.Fatalf("%s: client removed, want still registered", what)
	}
	select {
	case <-c.stop:
		t.Fatalf("%s: stop channel closed unexpectedly", what)
	default:
	}
}
