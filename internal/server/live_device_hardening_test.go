package server

// Regression tests for the device-channel hardening residuals:
//   - fix 10: presence frames drop on a full buffer instead of evicting the
//     slow client, and device.hello is rate-limited per connection
//     (device-frontend #17 residual)
//   - fix 11: re-hello evicts the previous device id's drain lock
//     (device-frontend #2 residual)
//   - fix 12: cross-user device-id claims are refused at the hello layer
//     (device-frontend #5 residual)
//   - fix 13: edit frames from a registered connection claiming a different
//     device id are not relayed (device-frontend #16 residual)

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/i5heu/MentisEterna/internal/db"
)

func TestPresenceFramesDropOnFullBuffer(t *testing.T) {
	for _, msgType := range []string{liveTypeDeviceOnline, liveTypeDeviceOffline} {
		t.Run(msgType, func(t *testing.T) {
			hub := newLiveHub()
			c := &liveClient{hub: hub, send: make(chan liveMessage, 1), stop: make(chan struct{}), username: "alice"}
			hub.register(c)
			c.send <- liveMessage{Type: "filler"} // full buffer

			hub.deliver(c, liveMessage{Type: msgType, DeviceID: "devX"})

			hub.mu.RLock()
			_, stillRegistered := hub.clients[c]
			hub.mu.RUnlock()
			if !stillRegistered {
				t.Fatalf("presence %s overflow evicted the client", msgType)
			}
			select {
			case <-c.stop:
				t.Fatalf("presence %s overflow closed the stop channel", msgType)
			default:
			}
			if got := len(c.send); got != 1 {
				t.Fatalf("buffer holds %d messages, want the 1 filler (overflow dropped)", got)
			}
		})
	}
}

func TestDeviceMsgFramesAreNotEphemeral(t *testing.T) {
	// Data frames must keep the wedged-client eviction semantics — they carry
	// payloads and must not be silently dropped.
	if isEphemeralLiveType(liveTypeDeviceMsg) {
		t.Fatal("device.msg must not be classified ephemeral")
	}
	if isEphemeralLiveType(liveTypeDeviceAck) {
		t.Fatal("device.ack must not be classified ephemeral")
	}
}

func TestAllowDeviceHelloBucket(t *testing.T) {
	c := &liveClient{}
	for i := 0; i < int(deviceHelloBurst); i++ {
		if !c.allowDeviceHello() {
			t.Fatalf("hello %d within burst refused", i+1)
		}
	}
	if c.allowDeviceHello() {
		t.Fatal("hello beyond burst allowed (no time elapsed, bucket must be empty)")
	}
}

func TestRegisterDeviceRehelloEvictsOldDrainLock(t *testing.T) {
	hub := newLiveHub()
	c := &liveClient{hub: hub, send: make(chan liveMessage, 64), stop: make(chan struct{}), username: "alice"}
	hub.register(c)

	hub.deviceDrainLock("devA") // pin an entry, as a drain would
	if err := hub.registerDevice(c, "devA"); err != nil {
		t.Fatalf("registerDevice devA: %v", err)
	}
	hub.drainMu.Lock()
	_, hasA := hub.drainLocks["devA"]
	hub.drainMu.Unlock()
	if !hasA {
		t.Fatal("test setup: drainLocks[devA] missing before re-hello")
	}

	if err := hub.registerDevice(c, "devB"); err != nil {
		t.Fatalf("registerDevice devB: %v", err)
	}

	hub.drainMu.Lock()
	_, hasA = hub.drainLocks["devA"]
	hub.drainMu.Unlock()
	if hasA {
		t.Fatal("re-hello left drainLocks[devA] behind (leak)")
	}
	hub.mu.RLock()
	_, devicesHasA := hub.devices["devA"]
	devB := hub.devices["devB"]
	hub.mu.RUnlock()
	if devicesHasA {
		t.Fatal("re-hello left devices[devA] behind")
	}
	if devB != c {
		t.Fatal("devices[devB] does not point at the connection")
	}
}

func TestRegisterDeviceRefusesCrossUserClaim(t *testing.T) {
	d, err := db.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })

	hub := newLiveHub()
	hub.attachDeviceQueue(newDeviceQueue(d.DB, deviceQueueConfig{}))

	mk := func(username string) *liveClient {
		c := &liveClient{hub: hub, send: make(chan liveMessage, 64), stop: make(chan struct{}), username: username}
		hub.register(c)
		return c
	}
	alice := mk("alice")
	bob := mk("bob")

	if err := hub.registerDevice(alice, "dev1"); err != nil {
		t.Fatalf("alice hello: %v", err)
	}
	if err := hub.registerDevice(bob, "dev1"); !errors.Is(err, ErrDeviceRegistryConflict) {
		t.Fatalf("bob claiming alice's device id: err = %v, want ErrDeviceRegistryConflict", err)
	}
	// The registry still attributes the id to alice, and bob's connection was
	// not registered.
	owner, err := hub.queue.ownerOf("dev1")
	if err != nil || owner != "alice" {
		t.Fatalf("ownerOf(dev1) = %q, %v; want alice", owner, err)
	}
	if bob.deviceID != "" {
		t.Fatalf("refused connection registered device id %q", bob.deviceID)
	}
	hub.mu.RLock()
	dev := hub.devices["dev1"]
	hub.mu.RUnlock()
	if dev != alice {
		t.Fatal("refused claim replaced the live registry entry")
	}

	// Same-user re-hello still works and refreshes the registry row.
	if err := hub.registerDevice(alice, "dev1"); err != nil {
		t.Fatalf("alice re-hello: %v", err)
	}
	owner, err = hub.queue.ownerOf("dev1")
	if err != nil || owner != "alice" {
		t.Fatalf("ownerOf after re-hello = %q, %v; want alice", owner, err)
	}
}

func TestEditFramesBoundToRegisteredDeviceID(t *testing.T) {
	s := newTestServer(t)
	tokenA := createTestSession(t, s)
	tokenB, _, err := s.db.CreateSession("admin")
	if err != nil {
		t.Fatalf("create second session: %v", err)
	}

	httpServer, wsURL := newLiveTestHTTPServer(t, s)

	connA, _, err := dialLiveWebSocket(t, wsURL, tokenA, httpServer.URL)
	if err != nil {
		t.Fatalf("dial A: %v", err)
	}
	defer func() { _ = connA.Close() }()
	connB, _, err := dialLiveWebSocket(t, wsURL, tokenB, httpServer.URL)
	if err != nil {
		t.Fatalf("dial B: %v", err)
	}
	defer func() { _ = connB.Close() }()
	requireLiveMessageType(t, connA, liveTypeReady)
	requireLiveMessageType(t, connB, liveTypeReady)

	// A announces devA; B learns about it via the presence broadcast.
	if err := connA.WriteJSON(liveMessage{Type: liveTypeDeviceHello, DeviceID: "devA"}); err != nil {
		t.Fatalf("hello: %v", err)
	}
	requireLiveMessageType(t, connB, liveTypeDeviceOnline)

	editing := true
	// NOTE on ordering: a gorilla connection's read error is sticky, so all
	// positive reads happen before the negative (expect-timeout) asserts.

	// A claims its registered id: the frame relays.
	if err := connA.WriteJSON(liveMessage{Type: liveTypeEditSync, NoteID: 7, Editing: &editing, DeviceID: "devA"}); err != nil {
		t.Fatalf("send matching edit.sync: %v", err)
	}
	msg := requireLiveMessageType(t, connB, liveTypeEditSync)
	if msg.DeviceID != "devA" || msg.NoteID != 7 {
		t.Fatalf("relayed edit.sync = %+v, want device devA note 7", msg)
	}

	// Same rule for edit.body.
	if err := connA.WriteJSON(liveMessage{Type: liveTypeEditBody, NoteID: 7, Body: "hello", DeviceID: "devA"}); err != nil {
		t.Fatalf("send matching edit.body: %v", err)
	}
	msg = requireLiveMessageType(t, connB, liveTypeEditBody)
	if msg.Body != "hello" || msg.DeviceID != "devA" {
		t.Fatalf("relayed edit.body = %+v, want body hello device devA", msg)
	}

	// A claims a DIFFERENT device id: the frames must not be relayed.
	if err := connA.WriteJSON(liveMessage{Type: liveTypeEditSync, NoteID: 7, Editing: &editing, DeviceID: "devB"}); err != nil {
		t.Fatalf("send mismatched edit.sync: %v", err)
	}
	assertNoLiveMessage(t, connB, "mismatched device id edit.sync")
	if err := connA.WriteJSON(liveMessage{Type: liveTypeEditBody, NoteID: 7, Body: "x", DeviceID: "devB"}); err != nil {
		t.Fatalf("send mismatched edit.body: %v", err)
	}
	assertNoLiveMessage(t, connB, "mismatched device id edit.body")
}

func TestHelloRateLimitDropsFloodWithoutDisconnect(t *testing.T) {
	// Unit-level: the bucket refuses beyond the burst; the read loop drops
	// silently (never disconnects) — pinned here at the bucket level plus a
	// live flood through a real connection.
	s := newTestServer(t)
	token := createTestSession(t, s)
	httpServer, wsURL := newLiveTestHTTPServer(t, s)

	conn, _, err := dialLiveWebSocket(t, wsURL, token, httpServer.URL)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer func() { _ = conn.Close() }()
	requireLiveMessageType(t, conn, liveTypeReady)

	// Flood hellos far beyond the burst; the connection must stay usable.
	for i := 0; i < int(deviceHelloBurst)+30; i++ {
		if err := conn.WriteJSON(liveMessage{Type: liveTypeDeviceHello, DeviceID: "devFlood"}); err != nil {
			t.Fatalf("hello %d: write failed (connection dropped?): %v", i+1, err)
		}
	}
	// The connection still answers pings.
	if err := conn.WriteJSON(liveMessage{Type: "ping"}); err != nil {
		t.Fatalf("ping after flood: %v", err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	deadline := time.Now().Add(3 * time.Second)
	for {
		var msg liveMessage
		if err := conn.ReadJSON(&msg); err != nil {
			t.Fatalf("connection died during hello flood: %v", err)
		}
		if msg.Type == "pong" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no pong after hello flood")
		}
	}
}
