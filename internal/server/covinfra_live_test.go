package server

// Coverage tests for live.go (hub internals: janitor, notify, device.msg
// routing, drains, delivery primitives, writeLoop) and live_device_queue.go
// (queue store unit tests + GET /devices). Existing live*_test.go files
// cover the websocket-level behavior; these target the internal branches.

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/i5heu/MentisEterna/internal/db"
	"github.com/i5heu/MentisEterna/internal/jobs"
)

// covinfraHubClient builds a test-constructed live client registered with the
// hub. Buffer must be large enough that deliveries never block the test.
func covinfraHubClient(h *liveHub, username, deviceID string, buf int) *liveClient {
	c := &liveClient{
		hub:      h,
		send:     make(chan liveMessage, buf),
		stop:     make(chan struct{}),
		username: username,
		deviceID: deviceID,
	}
	h.register(c)
	if deviceID != "" {
		h.mu.Lock()
		h.devices[deviceID] = c
		h.mu.Unlock()
	}
	return c
}

// covinfraReadSend reads one message from a test client's send channel with a
// deadline (no sleeps — the channel is the synchronization).
func covinfraReadSend(t *testing.T, c *liveClient, what string) liveMessage {
	t.Helper()
	select {
	case m := <-c.send:
		return m
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
		return liveMessage{}
	}
}

// covinfraAssertSendEmpty asserts no message is pending on the client.
func covinfraAssertSendEmpty(t *testing.T, c *liveClient, what string) {
	t.Helper()
	select {
	case m := <-c.send:
		t.Fatalf("unexpected message on %s: %+v", what, m)
	default:
	}
}

// covinfraNewQueue builds a deviceQueue on a fresh in-memory DB.
func covinfraNewQueue(t *testing.T, cfg deviceQueueConfig) (*deviceQueue, *db.DB) {
	t.Helper()
	d, err := db.OpenInMemory()
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })
	return newDeviceQueue(d.DB, cfg), d
}

// covinfraInsertQueueRow inserts a device_queue row with explicit expiry.
func covinfraInsertQueueRow(t *testing.T, d *db.DB, username, to, from, data string, expiresAt time.Time) int64 {
	t.Helper()
	now := time.Now().UTC()
	res, err := d.Exec(`INSERT INTO device_queue
		(username, to_device_id, from_device_id, channel, client_msg_id, data, created_at, expires_at)
		VALUES (?, ?, ?, 'teleport', '', ?, ?, ?)`,
		username, to, from, data,
		now.Format(deviceQueueTimeLayout), expiresAt.UTC().Format(deviceQueueTimeLayout))
	if err != nil {
		t.Fatalf("insert queue row: %v", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("queue row id: %v", err)
	}
	return id
}

// covinfraWSDial dials a real websocket echo sink that pushes every received
// message into the returned channel. Needed for branches that call
// conn.Close()/WriteMessage on the client connection (nil conns panic).
func covinfraWSDial(t *testing.T) (*websocket.Conn, chan liveMessage) {
	t.Helper()
	received := make(chan liveMessage, 16)
	up := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = c.Close() }()
		for {
			var m liveMessage
			if err := c.ReadJSON(&m); err != nil {
				return
			}
			received <- m
		}
	}))
	t.Cleanup(srv.Close)
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn, received
}

// --- startJanitor ---

// TestCovinfraStartJanitor covers the nil guards and the initial-sweep +
// shutdown behavior of the queue janitor.
func TestCovinfraStartJanitor(t *testing.T) {
	t.Run("nil hub is a no-op", func(t *testing.T) {
		var h *liveHub
		h.startJanitor(context.Background()) // must not panic
	})
	t.Run("nil queue is a no-op", func(t *testing.T) {
		newLiveHub().startJanitor(context.Background())
	})
	t.Run("initial sweep removes expired rows and ctx cancel stops it", func(t *testing.T) {
		q, d := covinfraNewQueue(t, deviceQueueConfig{TTL: time.Minute})
		covinfraInsertQueueRow(t, d, "alice", "devB", "devA", "stale", time.Now().UTC().Add(-time.Hour))
		covinfraInsertQueueRow(t, d, "alice", "devB", "devA", "fresh", time.Now().UTC().Add(time.Hour))

		hub := newLiveHub()
		hub.attachDeviceQueue(q)
		ctx, cancel := context.WithCancel(context.Background())
		hub.startJanitor(ctx)

		// The initial sweep runs synchronously inside the spawned goroutine;
		// poll with a deadline until the expired row is gone. Count RAW rows:
		// pendingAfter already filters expired rows, so it cannot prove the
		// sweep deleted anything.
		deadline := time.Now().Add(3 * time.Second)
		for {
			var n int
			if err := d.QueryRow(`SELECT COUNT(*) FROM device_queue`).Scan(&n); err != nil {
				t.Fatalf("count rows: %v", err)
			}
			if n == 1 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("janitor never swept the expired row (rows present: %d)", n)
			}
			time.Sleep(5 * time.Millisecond)
		}
		cancel()
	})
}

// --- notifyJobEvent ---

// TestCovinfraNotifyJobEvent covers the nil guards and the progress vs
// lifecycle type mapping.
func TestCovinfraNotifyJobEvent(t *testing.T) {
	t.Run("nil server", func(t *testing.T) {
		var s *Server
		s.notifyJobEvent(jobs.RunEvent{Type: "done", RunID: 1}) // must not panic
	})
	t.Run("nil hub", func(t *testing.T) {
		s := &Server{}
		s.notifyJobEvent(jobs.RunEvent{Type: "done", RunID: 1}) // must not panic
	})
	t.Run("lifecycle and progress types", func(t *testing.T) {
		s := newTestServer(t)
		c := covinfraHubClient(s.liveHub, "admin", "", 16)

		s.notifyJobEvent(jobs.RunEvent{Type: "done", RunID: 7, Status: jobs.StatusDone})
		m := covinfraReadSend(t, c, "jobs.changed")
		if m.Type != liveTypeJobsChange {
			t.Fatalf("type = %q, want %q", m.Type, liveTypeJobsChange)
		}
		if m.Job == nil || m.Job.RunID != 7 {
			t.Fatalf("job payload = %+v, want run 7", m.Job)
		}
		if m.Seq == 0 {
			t.Fatal("seq not stamped on jobs.changed")
		}

		s.notifyJobEvent(jobs.RunEvent{Type: "progress", RunID: 7})
		m = covinfraReadSend(t, c, "jobs.progress")
		if m.Type != liveTypeJobsProgress {
			t.Fatalf("type = %q, want %q", m.Type, liveTypeJobsProgress)
		}
	})
}

// --- handleDeviceMsg guards and legacy routing ---

// TestCovinfraHandleDeviceMsgGuards covers the malformed/self/legacy branches
// of handleDeviceMsg on a hub WITHOUT a queue (direct-only relay).
func TestCovinfraHandleDeviceMsgGuards(t *testing.T) {
	hub := newLiveHub()
	from := covinfraHubClient(hub, "alice", "devA", 16)
	to := covinfraHubClient(hub, "alice", "devB", 16)
	bob := covinfraHubClient(hub, "bob", "devBob", 16)

	cases := map[string]struct {
		from *liveClient
		msg  liveMessage
		// wantDeliveredTo, when non-nil, must receive the relayed frame.
		wantDeliveredTo *liveClient
	}{
		"empty target ignored": {
			// Failure mode prevented: a malformed frame must not reach
			// anyone or panic the read loop.
			from: from, msg: liveMessage{ToDeviceID: "", Channel: "teleport", Data: "x"},
		},
		"unannounced sender ignored": {
			from: covinfraHubClient(hub, "alice", "", 16),
			msg:  liveMessage{ToDeviceID: "devB", Channel: "teleport", Data: "x"},
		},
		"self-addressed ignored": {
			from: from, msg: liveMessage{ToDeviceID: "devA", Channel: "teleport", Data: "x"},
		},
		"unknown target silently dropped": {
			from: from, msg: liveMessage{ToDeviceID: "ghost", Channel: "teleport", Data: "x"},
		},
		"cross-user target silently dropped": {
			// Failure mode prevented: the legacy relay must not leak frames
			// across accounts.
			from: from, msg: liveMessage{ToDeviceID: "devBob", Channel: "teleport", Data: "x"},
		},
		"legacy direct relay delivers": {
			from: from, msg: liveMessage{ToDeviceID: "devB", Channel: "teleport", Data: "payload"},
			wantDeliveredTo: to,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			hub.handleDeviceMsg(tc.from, tc.msg)
			if tc.wantDeliveredTo != nil {
				m := covinfraReadSend(t, tc.wantDeliveredTo, "relayed device.msg")
				if m.Type != liveTypeDeviceMsg || m.FromDeviceID != "devA" || m.Data != "payload" {
					t.Fatalf("relayed message = %+v", m)
				}
				return
			}
			covinfraAssertSendEmpty(t, to, "devB")
			covinfraAssertSendEmpty(t, bob, "devBob")
			covinfraAssertSendEmpty(t, from, "devA (no status in legacy mode)")
		})
	}
}

// --- handleDeviceMsg with a queue: refusals ---

// TestCovinfraHandleDeviceMsgQueueRefusals covers the queued-channel
// authorization and cap refusals.
func TestCovinfraHandleDeviceMsgQueueRefusals(t *testing.T) {
	newHub := func(t *testing.T, cfg deviceQueueConfig) (*liveHub, *db.DB) {
		q, d := covinfraNewQueue(t, cfg)
		hub := newLiveHub()
		hub.attachDeviceQueue(q)
		return hub, d
	}

	t.Run("unknown target refused", func(t *testing.T) {
		hub, _ := newHub(t, deviceQueueConfig{TTL: time.Minute})
		from := covinfraHubClient(hub, "alice", "devA", 16)
		hub.handleDeviceMsg(from, liveMessage{ToDeviceID: "ghost", Channel: liveDeviceChannelTeleport, Data: "x", ClientMsgID: "c1"})
		m := covinfraReadSend(t, from, "refused status")
		if m.Type != liveTypeDeviceStatus || m.Status != liveDeviceStatusRefused || m.ClientMsgID != "c1" {
			t.Fatalf("status = %+v, want refused for c1", m)
		}
		if m.ErrMsg != "unknown device" {
			t.Fatalf("err = %q, want 'unknown device'", m.ErrMsg)
		}
	})
	t.Run("cross-user target shares the unknown-device refusal", func(t *testing.T) {
		// Failure mode prevented: the refusal must not reveal that the
		// device exists under another account (no device-id oracle).
		hub, _ := newHub(t, deviceQueueConfig{TTL: time.Minute})
		if err := hub.queue.registerSeen("bob", "devBob"); err != nil {
			t.Fatalf("registerSeen: %v", err)
		}
		from := covinfraHubClient(hub, "alice", "devA", 16)
		hub.handleDeviceMsg(from, liveMessage{ToDeviceID: "devBob", Channel: liveDeviceChannelTeleport, Data: "x", ClientMsgID: "c2"})
		m := covinfraReadSend(t, from, "refused status")
		if m.Status != liveDeviceStatusRefused || m.ErrMsg != "unknown device" {
			t.Fatalf("status = %+v, want the shared unknown-device refusal", m)
		}
	})
	t.Run("queue full refused", func(t *testing.T) {
		hub, _ := newHub(t, deviceQueueConfig{TTL: time.Minute, MaxMessages: 1, MaxBytes: 1 << 20})
		if err := hub.queue.registerSeen("alice", "devB"); err != nil {
			t.Fatalf("registerSeen: %v", err)
		}
		if _, err := hub.queue.enqueue("alice", "devA", "devB", liveDeviceChannelTeleport, "", "fill"); err != nil {
			t.Fatalf("seed enqueue: %v", err)
		}
		from := covinfraHubClient(hub, "alice", "devA", 16)
		hub.handleDeviceMsg(from, liveMessage{ToDeviceID: "devB", Channel: liveDeviceChannelTeleport, Data: "x", ClientMsgID: "c3"})
		m := covinfraReadSend(t, from, "refused status")
		if m.Status != liveDeviceStatusRefused || !strings.Contains(m.ErrMsg, "queue is full") {
			t.Fatalf("status = %+v, want queue-full refusal", m)
		}
	})
	t.Run("registry lookup failure refused as unavailable", func(t *testing.T) {
		// Failure mode prevented: a transient DB error must produce an
		// honest refusal, not a silently dropped message.
		hub, d := newHub(t, deviceQueueConfig{TTL: time.Minute})
		from := covinfraHubClient(hub, "alice", "devA", 16)
		if err := d.Close(); err != nil {
			t.Fatalf("close: %v", err)
		}
		hub.handleDeviceMsg(from, liveMessage{ToDeviceID: "devB", Channel: liveDeviceChannelTeleport, Data: "x", ClientMsgID: "c4"})
		m := covinfraReadSend(t, from, "refused status")
		if m.Status != liveDeviceStatusRefused || m.ErrMsg != "queue unavailable" {
			t.Fatalf("status = %+v, want queue-unavailable refusal", m)
		}
	})
	t.Run("pairing channel delivered live when target online", func(t *testing.T) {
		// The direct-only channel must still deliver when the target is
		// online (only the offline case is a refusal).
		hub, _ := newHub(t, deviceQueueConfig{TTL: time.Minute})
		from := covinfraHubClient(hub, "alice", "devA", 16)
		to := covinfraHubClient(hub, "alice", "devB", 16)
		hub.handleDeviceMsg(from, liveMessage{ToDeviceID: "devB", Channel: "pairing", Data: "pair-frame", ClientMsgID: "c5"})
		m := covinfraReadSend(t, to, "pairing frame")
		if m.Type != liveTypeDeviceMsg || m.Data != "pair-frame" {
			t.Fatalf("delivered = %+v", m)
		}
		st := covinfraReadSend(t, from, "delivered status")
		if st.Status != liveDeviceStatusDelivered || st.ClientMsgID != "c5" {
			t.Fatalf("status = %+v, want delivered for c5", st)
		}
		// Pairing frames are never persisted.
		rows, err := hub.queue.pendingAfter("alice", "devB", 0, 10)
		if err != nil {
			t.Fatalf("pendingAfter: %v", err)
		}
		if len(rows) != 0 {
			t.Fatalf("pairing frame was persisted: %+v", rows)
		}
	})
	t.Run("pairing channel refused when target offline", func(t *testing.T) {
		hub, _ := newHub(t, deviceQueueConfig{TTL: time.Minute})
		from := covinfraHubClient(hub, "alice", "devA", 16)
		hub.handleDeviceMsg(from, liveMessage{ToDeviceID: "devB", Channel: "pairing", Data: "x", ClientMsgID: "c6"})
		m := covinfraReadSend(t, from, "refused status")
		if m.Status != liveDeviceStatusRefused || !strings.Contains(m.ErrMsg, "live only") {
			t.Fatalf("status = %+v, want live-only refusal", m)
		}
	})
}

// --- drainDevice ---

// TestCovinfraDrainDeviceBranches covers the drain loop's exit branches and
// the sender status fallbacks.
func TestCovinfraDrainDeviceBranches(t *testing.T) {
	t.Run("nil queue is a no-op", func(t *testing.T) {
		newLiveHub().drainDevice("alice", "devB", 1, nil, "") // must not panic
	})
	t.Run("offline target leaves rows pending and reports queued", func(t *testing.T) {
		q, _ := covinfraNewQueue(t, deviceQueueConfig{TTL: time.Minute})
		hub := newLiveHub()
		hub.attachDeviceQueue(q)
		if err := q.registerSeen("alice", "devB"); err != nil {
			t.Fatalf("registerSeen: %v", err)
		}
		queueID, err := q.enqueue("alice", "devA", "devB", liveDeviceChannelTeleport, "cmid-1", "payload")
		if err != nil {
			t.Fatalf("enqueue: %v", err)
		}
		from := covinfraHubClient(hub, "alice", "devA", 16)

		hub.drainDevice("alice", "devB", queueID, from, "cmid-1")

		st := covinfraReadSend(t, from, "queued status")
		if st.Status != liveDeviceStatusQueued || st.QueueID != queueID || st.ClientMsgID != "cmid-1" {
			t.Fatalf("status = %+v, want queued for row %d", st, queueID)
		}
		rows, err := q.pendingAfter("alice", "devB", 0, 10)
		if err != nil {
			t.Fatalf("pendingAfter: %v", err)
		}
		if len(rows) != 1 {
			t.Fatalf("rows = %d, want the row to stay pending", len(rows))
		}
	})
	t.Run("evicted target stops the drain", func(t *testing.T) {
		// Failure mode prevented: a device registry entry whose connection
		// was evicted must stop the drain instead of overflowing a dead
		// client's buffer.
		q, _ := covinfraNewQueue(t, deviceQueueConfig{TTL: time.Minute})
		hub := newLiveHub()
		hub.attachDeviceQueue(q)
		queueID, err := q.enqueue("alice", "devA", "devB", liveDeviceChannelTeleport, "", "payload")
		if err != nil {
			t.Fatalf("enqueue: %v", err)
		}
		// In the device registry but NOT in hub.clients (evicted).
		ghost := &liveClient{hub: hub, send: make(chan liveMessage, 16), stop: make(chan struct{}), username: "alice", deviceID: "devB"}
		hub.mu.Lock()
		hub.devices["devB"] = ghost
		hub.mu.Unlock()

		hub.drainDevice("alice", "devB", 0, nil, "")

		covinfraAssertSendEmpty(t, ghost, "evicted target")
		rows, err := q.pendingAfter("alice", "devB", 0, 10)
		if err != nil {
			t.Fatalf("pendingAfter: %v", err)
		}
		if len(rows) != 1 || rows[0].ID != queueID {
			t.Fatalf("rows = %+v, want the row to stay pending", rows)
		}
	})
	t.Run("successful drain delivers and notifies sender", func(t *testing.T) {
		q, _ := covinfraNewQueue(t, deviceQueueConfig{TTL: time.Minute})
		hub := newLiveHub()
		hub.attachDeviceQueue(q)
		from := covinfraHubClient(hub, "alice", "devA", 16)
		to := covinfraHubClient(hub, "alice", "devB", 16)
		queueID, err := q.enqueue("alice", "devA", "devB", liveDeviceChannelTeleport, "cmid-9", "payload")
		if err != nil {
			t.Fatalf("enqueue: %v", err)
		}

		hub.drainDevice("alice", "devB", queueID, from, "cmid-9")

		m := covinfraReadSend(t, to, "delivered device.msg")
		if m.Type != liveTypeDeviceMsg || m.QueueID != queueID || m.Data != "payload" || m.FromDeviceID != "devA" {
			t.Fatalf("delivered = %+v", m)
		}
		if to.queueWatermark != queueID {
			t.Fatalf("watermark = %d, want %d", to.queueWatermark, queueID)
		}
		// The sender learns its row was delivered (notifyRowDelivered).
		st := covinfraReadSend(t, from, "delivered status")
		if st.Status != liveDeviceStatusDelivered || st.QueueID != queueID || st.ClientMsgID != "cmid-9" {
			t.Fatalf("status = %+v, want delivered for row %d", st, queueID)
		}
		// Trigger row was delivered: no fallback "queued" status follows.
		covinfraAssertSendEmpty(t, from, "no second status")
	})
	t.Run("drain survives a DB error", func(t *testing.T) {
		q, d := covinfraNewQueue(t, deviceQueueConfig{TTL: time.Minute})
		hub := newLiveHub()
		hub.attachDeviceQueue(q)
		covinfraHubClient(hub, "alice", "devB", 16)
		if err := d.Close(); err != nil {
			t.Fatalf("close: %v", err)
		}
		hub.drainDevice("alice", "devB", 0, nil, "") // logs and breaks; must not panic
	})
}

// --- notifyRowDelivered / sendStatus ---

// TestCovinfraNotifyRowDeliveredG Guards covers the no-op branches of
// notifyRowDelivered and sendStatus.
func TestCovinfraNotifyRowDeliveredGuards(t *testing.T) {
	hub := newLiveHub()
	from := covinfraHubClient(hub, "alice", "devA", 16)

	// Empty FromDeviceID: nothing to report, no panic.
	hub.notifyRowDelivered("alice", deviceQueuedMsg{ID: 1, ToDeviceID: "devB"})
	covinfraAssertSendEmpty(t, from, "devA")

	// Sender offline: nothing to report.
	hub.notifyRowDelivered("alice", deviceQueuedMsg{ID: 1, FromDeviceID: "devGone", ToDeviceID: "devB"})
	covinfraAssertSendEmpty(t, from, "devA")

	// sendStatus with a nil client is a no-op.
	hub.sendStatus(nil, liveDeviceStatusDelivered, 1, "c", "devB", "")

	// sendStatus carries every field through.
	hub.sendStatus(from, liveDeviceStatusRefused, 42, "cmid", "devB", "boom")
	m := covinfraReadSend(t, from, "status frame")
	if m.Type != liveTypeDeviceStatus || m.Status != liveDeviceStatusRefused ||
		m.QueueID != 42 || m.ClientMsgID != "cmid" || m.ToDeviceID != "devB" || m.ErrMsg != "boom" {
		t.Fatalf("status frame = %+v", m)
	}
}

// --- deliverQueued / deliver ---

// TestCovinfraDeliverQueued covers the backpressure primitive's branches.
func TestCovinfraDeliverQueued(t *testing.T) {
	t.Run("unregistered client refuses", func(t *testing.T) {
		hub := newLiveHub()
		c := &liveClient{hub: hub, send: make(chan liveMessage, 1)}
		if hub.deliverQueued(c, liveMessage{Type: "x"}) {
			t.Fatal("deliverQueued to unregistered client = true, want false")
		}
	})
	t.Run("nil stop channel degrades to non-blocking", func(t *testing.T) {
		hub := newLiveHub()
		c := &liveClient{hub: hub, send: make(chan liveMessage, 1)} // stop == nil
		hub.register(c)
		if !hub.deliverQueued(c, liveMessage{Type: "x"}) {
			t.Fatal("deliverQueued with buffer space = false, want true")
		}
		// Buffer now full: the non-blocking attempt must refuse.
		if hub.deliverQueued(c, liveMessage{Type: "y"}) {
			t.Fatal("deliverQueued with full buffer = true, want false")
		}
	})
	t.Run("closed stop channel aborts a blocked send", func(t *testing.T) {
		// Failure mode prevented: a drain blocked on a torn-down
		// connection must abort instead of hanging forever. The buffer is
		// filled first so the send case is NOT ready — otherwise select
		// would choose randomly between the two ready cases.
		hub := newLiveHub()
		c := &liveClient{hub: hub, send: make(chan liveMessage, 1), stop: make(chan struct{})}
		hub.register(c)
		c.send <- liveMessage{Type: "filler"} // full buffer: send blocks
		close(c.stop)
		if hub.deliverQueued(c, liveMessage{Type: "x"}) {
			t.Fatal("deliverQueued on stopped client = true, want false")
		}
	})
	t.Run("open stop channel delivers", func(t *testing.T) {
		hub := newLiveHub()
		c := &liveClient{hub: hub, send: make(chan liveMessage, 1), stop: make(chan struct{})}
		hub.register(c)
		if !hub.deliverQueued(c, liveMessage{Type: "x"}) {
			t.Fatal("deliverQueued = false, want true")
		}
	})
}

// TestCovinfraDeliver covers the delivery primitive: unregistered clients are
// skipped, and a wedged client (full buffer) is evicted under the hub lock.
func TestCovinfraDeliver(t *testing.T) {
	t.Run("unregistered client skipped", func(t *testing.T) {
		hub := newLiveHub()
		c := &liveClient{hub: hub, send: make(chan liveMessage, 1)}
		hub.deliver(c, liveMessage{Type: "x"}) // must not panic on nil conn
		covinfraAssertSendEmpty(t, c, "unregistered client")
	})
	t.Run("wedged client is evicted", func(t *testing.T) {
		// Failure mode prevented: a client whose write loop stopped
		// draining must be evicted (and its conn closed), not block the
		// broadcaster forever.
		hub := newLiveHub()
		conn, _ := covinfraWSDial(t)
		c := &liveClient{hub: hub, conn: conn, send: make(chan liveMessage, 1), stop: make(chan struct{}), username: "alice"}
		hub.register(c)
		c.send <- liveMessage{Type: "filler"} // fill the buffer

		hub.deliver(c, liveMessage{Type: "overflow"})

		hub.mu.RLock()
		_, stillRegistered := hub.clients[c]
		hub.mu.RUnlock()
		if stillRegistered {
			t.Fatal("wedged client still registered after eviction")
		}
		select {
		case <-c.stop:
		default:
			t.Fatal("stop channel not closed on eviction")
		}
	})
}

// --- writeLoop ---

// TestCovinfraWriteLoop covers the write loop's timestamp filling, stop
// handling, and write-error exit against a real websocket connection.
func TestCovinfraWriteLoop(t *testing.T) {
	t.Run("pong and timestamp filling then stop", func(t *testing.T) {
		hub := newLiveHub()
		conn, received := covinfraWSDial(t)
		c := &liveClient{hub: hub, conn: conn, send: make(chan liveMessage, 16), stop: make(chan struct{})}
		hub.register(c)
		done := make(chan struct{})
		go func() { c.writeLoop(); close(done) }()

		// Pong: the loop fills server timestamps.
		clientSent := float64(123.5)
		c.send <- liveMessage{Type: "pong", ClientSentAtMS: &clientSent}
		select {
		case m := <-received:
			if m.Type != "pong" || m.ServerSentAtUS == 0 || m.Timestamp == "" {
				t.Fatalf("pong frame = %+v, want server timestamps filled", m)
			}
			if m.ClientSentAtMS == nil || *m.ClientSentAtMS != clientSent {
				t.Fatalf("pong echo = %+v, want client_sent_at_ms preserved", m)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for pong frame")
		}

		// Regular message: timestamp filled when absent.
		c.send <- liveMessage{Type: liveTypeNotesChange, Reason: "updated"}
		select {
		case m := <-received:
			if m.Timestamp == "" {
				t.Fatal("regular frame missing timestamp")
			}
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for regular frame")
		}

		// Stop: the loop writes a close frame and returns.
		close(c.stop)
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Fatal("writeLoop did not return after stop")
		}
	})
	t.Run("write error returns the loop", func(t *testing.T) {
		hub := newLiveHub()
		conn, _ := covinfraWSDial(t)
		c := &liveClient{hub: hub, conn: conn, send: make(chan liveMessage, 16), stop: make(chan struct{})}
		hub.register(c)
		done := make(chan struct{})
		go func() { c.writeLoop(); close(done) }()

		// Kill the transport; the next write must fail and end the loop.
		if err := conn.Close(); err != nil {
			t.Fatalf("close conn: %v", err)
		}
		c.send <- liveMessage{Type: "x"}
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Fatal("writeLoop did not return after write error")
		}
	})
}

// --- deviceQueue store: registerSeen ---

// TestCovinfraRegisterSeen covers the registry upsert's validation, takeover
// semantics, and error wrap.
func TestCovinfraRegisterSeen(t *testing.T) {
	t.Run("empty args rejected", func(t *testing.T) {
		q, _ := covinfraNewQueue(t, deviceQueueConfig{})
		if err := q.registerSeen("", "dev"); err == nil {
			t.Fatal("empty username accepted")
		}
		if err := q.registerSeen("alice", ""); err == nil {
			t.Fatal("empty device id accepted")
		}
	})
	t.Run("upsert and takeover", func(t *testing.T) {
		q, _ := covinfraNewQueue(t, deviceQueueConfig{})
		if err := q.registerSeen("alice", "dev1"); err != nil {
			t.Fatalf("registerSeen: %v", err)
		}
		owner, err := q.ownerOf("dev1")
		if err != nil || owner != "alice" {
			t.Fatalf("ownerOf = %q, %v; want alice", owner, err)
		}
		// A device re-announcing under a new username takes over the id.
		if err := q.registerSeen("bob", "dev1"); err != nil {
			t.Fatalf("re-register: %v", err)
		}
		owner, err = q.ownerOf("dev1")
		if err != nil || owner != "bob" {
			t.Fatalf("ownerOf after takeover = %q, %v; want bob", owner, err)
		}
		// Unknown device owns nothing.
		owner, err = q.ownerOf("ghost")
		if err != nil || owner != "" {
			t.Fatalf("ownerOf(ghost) = %q, %v; want empty", owner, err)
		}
	})
	t.Run("db error wraps", func(t *testing.T) {
		q, d := covinfraNewQueue(t, deviceQueueConfig{})
		if err := d.Close(); err != nil {
			t.Fatalf("close: %v", err)
		}
		if err := q.registerSeen("alice", "dev1"); err == nil {
			t.Fatal("expected error on closed DB")
		}
		if _, err := q.ownerOf("dev1"); err == nil {
			t.Fatal("expected ownerOf error on closed DB")
		}
	})
}

// --- deviceQueue store: enqueue ---

// TestCovinfraQueueEnqueue covers the cap enforcement, the sweep-before-count
// behavior, and the unavailable wrap.
func TestCovinfraQueueEnqueue(t *testing.T) {
	t.Run("message cap", func(t *testing.T) {
		q, _ := covinfraNewQueue(t, deviceQueueConfig{TTL: time.Minute, MaxMessages: 2, MaxBytes: 1 << 20})
		for i := 0; i < 2; i++ {
			if _, err := q.enqueue("alice", "devA", "devB", "teleport", "", "x"); err != nil {
				t.Fatalf("enqueue %d: %v", i, err)
			}
		}
		// Failure mode prevented: exceeding the per-device cap must refuse
		// with ErrDeviceQueueFull so the sender gets an honest status.
		if _, err := q.enqueue("alice", "devA", "devB", "teleport", "", "x"); !errors.Is(err, ErrDeviceQueueFull) {
			t.Fatalf("err = %v, want ErrDeviceQueueFull", err)
		}
		// The cap is per target device: another device still has room.
		if _, err := q.enqueue("alice", "devA", "devC", "teleport", "", "x"); err != nil {
			t.Fatalf("enqueue to other device: %v", err)
		}
	})
	t.Run("byte cap", func(t *testing.T) {
		q, _ := covinfraNewQueue(t, deviceQueueConfig{TTL: time.Minute, MaxMessages: 100, MaxBytes: 10})
		if _, err := q.enqueue("alice", "devA", "devB", "teleport", "", "12345678901"); !errors.Is(err, ErrDeviceQueueFull) {
			t.Fatalf("err = %v, want ErrDeviceQueueFull for oversized payload", err)
		}
	})
	t.Run("expired rows are swept before counting", func(t *testing.T) {
		// Failure mode prevented: expired rows must not count against the
		// cap, or a device that never reconnects would block its own queue
		// forever.
		q, d := covinfraNewQueue(t, deviceQueueConfig{TTL: time.Minute, MaxMessages: 1, MaxBytes: 1 << 20})
		covinfraInsertQueueRow(t, d, "alice", "devB", "devA", "stale", time.Now().UTC().Add(-time.Hour))
		if _, err := q.enqueue("alice", "devA", "devB", "teleport", "", "fresh"); err != nil {
			t.Fatalf("enqueue with expired row present: %v", err)
		}
	})
	t.Run("db error wraps unavailable", func(t *testing.T) {
		q, d := covinfraNewQueue(t, deviceQueueConfig{TTL: time.Minute})
		if err := d.Close(); err != nil {
			t.Fatalf("close: %v", err)
		}
		if _, err := q.enqueue("alice", "devA", "devB", "teleport", "", "x"); !errors.Is(err, ErrDeviceQueueUnavailable) {
			t.Fatalf("err = %v, want ErrDeviceQueueUnavailable", err)
		}
	})
}

// --- deviceQueue store: pendingAfter ---

// TestCovinfraPendingAfter covers the watermark filtering, limit default,
// expiry exclusion, and FIFO ordering.
func TestCovinfraPendingAfter(t *testing.T) {
	q, d := covinfraNewQueue(t, deviceQueueConfig{TTL: time.Minute})
	id1, err := q.enqueue("alice", "devA", "devB", "teleport", "c1", "one")
	if err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	id2, err := q.enqueue("alice", "devA", "devB", "teleport", "c2", "two")
	if err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	id3, err := q.enqueue("alice", "devA", "devB", "teleport", "c3", "three")
	if err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	covinfraInsertQueueRow(t, d, "alice", "devB", "devA", "expired", time.Now().UTC().Add(-time.Hour))

	t.Run("fifo order and fields", func(t *testing.T) {
		rows, err := q.pendingAfter("alice", "devB", 0, 10)
		if err != nil {
			t.Fatalf("pendingAfter: %v", err)
		}
		if len(rows) != 3 {
			t.Fatalf("rows = %d, want 3 (expired excluded)", len(rows))
		}
		if rows[0].ID != id1 || rows[1].ID != id2 || rows[2].ID != id3 {
			t.Fatalf("order = %d,%d,%d — not FIFO", rows[0].ID, rows[1].ID, rows[2].ID)
		}
		if rows[0].ClientMsgID != "c1" || rows[0].Data != "one" || rows[0].FromDeviceID != "devA" || rows[0].Channel != "teleport" {
			t.Fatalf("row fields = %+v", rows[0])
		}
	})
	t.Run("watermark excludes delivered rows", func(t *testing.T) {
		// Failure mode prevented: re-sending rows at or below the
		// connection's watermark would duplicate deliveries within one
		// connection.
		rows, err := q.pendingAfter("alice", "devB", id1, 10)
		if err != nil {
			t.Fatalf("pendingAfter: %v", err)
		}
		if len(rows) != 2 || rows[0].ID != id2 {
			t.Fatalf("rows = %+v, want rows after %d", rows, id1)
		}
	})
	t.Run("non-positive limit defaults to one", func(t *testing.T) {
		rows, err := q.pendingAfter("alice", "devB", 0, 0)
		if err != nil {
			t.Fatalf("pendingAfter: %v", err)
		}
		if len(rows) != 1 {
			t.Fatalf("rows = %d, want 1 for limit 0", len(rows))
		}
	})
	t.Run("other user or device sees nothing", func(t *testing.T) {
		rows, err := q.pendingAfter("bob", "devB", 0, 10)
		if err != nil || len(rows) != 0 {
			t.Fatalf("cross-user rows = %+v, %v", rows, err)
		}
		rows, err = q.pendingAfter("alice", "devC", 0, 10)
		if err != nil || len(rows) != 0 {
			t.Fatalf("other-device rows = %+v, %v", rows, err)
		}
	})
	t.Run("db error wraps unavailable", func(t *testing.T) {
		q2, d2 := covinfraNewQueue(t, deviceQueueConfig{TTL: time.Minute})
		if err := d2.Close(); err != nil {
			t.Fatalf("close: %v", err)
		}
		if _, err := q2.pendingAfter("alice", "devB", 0, 10); !errors.Is(err, ErrDeviceQueueUnavailable) {
			t.Fatalf("err = %v, want ErrDeviceQueueUnavailable", err)
		}
	})
}

// --- deviceQueue store: ack ---

// TestCovinfraQueueAck covers the guard no-ops, the ownership guard, and
// the error wrap.
func TestCovinfraQueueAck(t *testing.T) {
	t.Run("invalid args are no-ops", func(t *testing.T) {
		q, _ := covinfraNewQueue(t, deviceQueueConfig{TTL: time.Minute})
		if err := q.ack("alice", "devB", 0); err != nil {
			t.Fatalf("ack(0): %v", err)
		}
		if err := q.ack("", "devB", 1); err != nil {
			t.Fatalf("ack(empty user): %v", err)
		}
		if err := q.ack("alice", "", 1); err != nil {
			t.Fatalf("ack(empty device): %v", err)
		}
	})
	t.Run("ack retires only the owner's row", func(t *testing.T) {
		// Failure mode prevented: a connection must not retire messages
		// addressed to someone else.
		q, _ := covinfraNewQueue(t, deviceQueueConfig{TTL: time.Minute})
		id, err := q.enqueue("alice", "devA", "devB", "teleport", "", "x")
		if err != nil {
			t.Fatalf("enqueue: %v", err)
		}
		if err := q.ack("bob", "devB", id); err != nil {
			t.Fatalf("cross-user ack: %v", err)
		}
		if n := q.pendingCountFor("alice", "devB"); n != 1 {
			t.Fatalf("row retired by cross-user ack — count = %d", n)
		}
		if err := q.ack("alice", "devOther", id); err != nil {
			t.Fatalf("wrong-device ack: %v", err)
		}
		if n := q.pendingCountFor("alice", "devB"); n != 1 {
			t.Fatalf("row retired by wrong-device ack — count = %d", n)
		}
		if err := q.ack("alice", "devB", id); err != nil {
			t.Fatalf("ack: %v", err)
		}
		if n := q.pendingCountFor("alice", "devB"); n != 0 {
			t.Fatalf("row not retired — count = %d", n)
		}
		// Duplicate ack of an unknown id is not an error.
		if err := q.ack("alice", "devB", id); err != nil {
			t.Fatalf("duplicate ack: %v", err)
		}
	})
	t.Run("db error wraps unavailable", func(t *testing.T) {
		q, d := covinfraNewQueue(t, deviceQueueConfig{TTL: time.Minute})
		if err := d.Close(); err != nil {
			t.Fatalf("close: %v", err)
		}
		if err := q.ack("alice", "devB", 1); !errors.Is(err, ErrDeviceQueueUnavailable) {
			t.Fatalf("err = %v, want ErrDeviceQueueUnavailable", err)
		}
	})
}

// --- deviceQueue store: sweep / stats / list ---

// TestCovinfraQueueSweepAndStats covers sweepExpired, pendingStatsFor, and
// pendingCountFor semantics.
func TestCovinfraQueueSweepAndStats(t *testing.T) {
	t.Run("sweep removes only expired", func(t *testing.T) {
		q, d := covinfraNewQueue(t, deviceQueueConfig{TTL: time.Minute})
		covinfraInsertQueueRow(t, d, "alice", "devB", "devA", "stale", time.Now().UTC().Add(-time.Hour))
		freshID, err := q.enqueue("alice", "devA", "devB", "teleport", "", "fresh")
		if err != nil {
			t.Fatalf("enqueue: %v", err)
		}
		if err := q.sweepExpired(); err != nil {
			t.Fatalf("sweep: %v", err)
		}
		rows, err := q.pendingAfter("alice", "devB", 0, 10)
		if err != nil {
			t.Fatalf("pendingAfter: %v", err)
		}
		if len(rows) != 1 || rows[0].ID != freshID {
			t.Fatalf("rows after sweep = %+v, want only the fresh row", rows)
		}
	})
	t.Run("sweep db error wraps", func(t *testing.T) {
		q, d := covinfraNewQueue(t, deviceQueueConfig{TTL: time.Minute})
		if err := d.Close(); err != nil {
			t.Fatalf("close: %v", err)
		}
		if err := q.sweepExpired(); !errors.Is(err, ErrDeviceQueueUnavailable) {
			t.Fatalf("err = %v, want ErrDeviceQueueUnavailable", err)
		}
	})
	t.Run("stats per device with byte counts", func(t *testing.T) {
		q, d := covinfraNewQueue(t, deviceQueueConfig{TTL: time.Minute})
		if _, err := q.enqueue("alice", "devA", "devB", "teleport", "", "aa"); err != nil {
			t.Fatalf("enqueue: %v", err)
		}
		if _, err := q.enqueue("alice", "devA", "devB", "teleport", "", "bbb"); err != nil {
			t.Fatalf("enqueue: %v", err)
		}
		if _, err := q.enqueue("alice", "devA", "devC", "teleport", "", "cccc"); err != nil {
			t.Fatalf("enqueue: %v", err)
		}
		covinfraInsertQueueRow(t, d, "alice", "devB", "devA", "expired", time.Now().UTC().Add(-time.Hour))

		stats, err := q.pendingStatsFor("alice")
		if err != nil {
			t.Fatalf("pendingStatsFor: %v", err)
		}
		if len(stats) != 2 {
			t.Fatalf("stats = %+v, want 2 devices", stats)
		}
		if stats["devB"].Messages != 2 || stats["devB"].Bytes != 5 {
			t.Fatalf("devB stats = %+v, want 2 messages / 5 bytes", stats["devB"])
		}
		if stats["devC"].Messages != 1 || stats["devC"].Bytes != 4 {
			t.Fatalf("devC stats = %+v, want 1 message / 4 bytes", stats["devC"])
		}
		// Other user sees nothing.
		other, err := q.pendingStatsFor("bob")
		if err != nil || len(other) != 0 {
			t.Fatalf("bob stats = %+v, %v", other, err)
		}
		if n := q.pendingCountFor("alice", "devB"); n != 2 {
			t.Fatalf("pendingCountFor = %d, want 2", n)
		}
	})
	t.Run("stats db error wraps", func(t *testing.T) {
		q, d := covinfraNewQueue(t, deviceQueueConfig{TTL: time.Minute})
		if err := d.Close(); err != nil {
			t.Fatalf("close: %v", err)
		}
		if _, err := q.pendingStatsFor("alice"); !errors.Is(err, ErrDeviceQueueUnavailable) {
			t.Fatalf("err = %v, want ErrDeviceQueueUnavailable", err)
		}
	})
}

// TestCovinfraListDevices covers the registry listing: ordering, queue
// footprint layering, and the error wrap.
func TestCovinfraListDevices(t *testing.T) {
	t.Run("empty registry", func(t *testing.T) {
		q, _ := covinfraNewQueue(t, deviceQueueConfig{TTL: time.Minute})
		entries, err := q.listDevices("alice")
		if err != nil {
			t.Fatalf("listDevices: %v", err)
		}
		if len(entries) != 0 {
			t.Fatalf("entries = %+v, want none", entries)
		}
	})
	t.Run("newest first with queue footprint", func(t *testing.T) {
		q, d := covinfraNewQueue(t, deviceQueueConfig{TTL: time.Minute})
		if err := q.registerSeen("alice", "devOld"); err != nil {
			t.Fatalf("registerSeen: %v", err)
		}
		if err := q.registerSeen("alice", "devNew"); err != nil {
			t.Fatalf("registerSeen: %v", err)
		}
		// Force a deterministic ordering (same-millisecond registers tie).
		if _, err := d.Exec(`UPDATE device_registry SET last_seen_at = ? WHERE device_id = 'devOld'`,
			time.Now().UTC().Add(-time.Hour).Format(deviceQueueTimeLayout)); err != nil {
			t.Fatalf("age devOld: %v", err)
		}
		if _, err := q.enqueue("alice", "devA", "devOld", "teleport", "", "payload"); err != nil {
			t.Fatalf("enqueue: %v", err)
		}

		entries, err := q.listDevices("alice")
		if err != nil {
			t.Fatalf("listDevices: %v", err)
		}
		if len(entries) != 2 {
			t.Fatalf("entries = %+v, want 2", entries)
		}
		if entries[0].DeviceID != "devNew" || entries[1].DeviceID != "devOld" {
			t.Fatalf("order = %s, %s — want newest first", entries[0].DeviceID, entries[1].DeviceID)
		}
		if entries[1].Queued != 1 || entries[1].QueuedBytes != int64(len("payload")) {
			t.Fatalf("devOld footprint = %+v, want 1 message / %d bytes", entries[1], len("payload"))
		}
		if entries[0].Queued != 0 {
			t.Fatalf("devNew footprint = %+v, want 0", entries[0])
		}
		// Other user's registry is separate.
		other, err := q.listDevices("bob")
		if err != nil || len(other) != 0 {
			t.Fatalf("bob entries = %+v, %v", other, err)
		}
	})
	t.Run("db error wraps", func(t *testing.T) {
		q, d := covinfraNewQueue(t, deviceQueueConfig{TTL: time.Minute})
		if err := d.Close(); err != nil {
			t.Fatalf("close: %v", err)
		}
		if _, err := q.listDevices("alice"); !errors.Is(err, ErrDeviceQueueUnavailable) {
			t.Fatalf("err = %v, want ErrDeviceQueueUnavailable", err)
		}
	})
}

// --- handleDevices ---

// TestCovinfraHandleDevices covers the endpoint's auth, availability, and
// error branches (the happy path over real websockets lives in
// live_device_queue_test.go).
func TestCovinfraHandleDevices(t *testing.T) {
	t.Run("wrong method", func(t *testing.T) {
		s := newTestServer(t)
		w := httptest.NewRecorder()
		s.handleDevices(w, httptest.NewRequest(http.MethodPost, "/devices", nil))
		if w.Code != http.StatusMethodNotAllowed {
			t.Fatalf("status = %d, want 405", w.Code)
		}
	})
	t.Run("no session is unauthorized", func(t *testing.T) {
		s := newTestServer(t)
		w := httptest.NewRecorder()
		s.handleDevices(w, httptest.NewRequest(http.MethodGet, "/devices", nil))
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("status = %d, want 401", w.Code)
		}
	})
	t.Run("session store failure is a 500", func(t *testing.T) {
		// Failure mode prevented: a DB error during session validation must
		// not masquerade as a 401 (which would log the user out silently).
		s := newTestServer(t)
		token := createTestSession(t, s)
		if err := s.db.Close(); err != nil {
			t.Fatalf("close: %v", err)
		}
		req := httptest.NewRequest(http.MethodGet, "/devices", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		s.handleDevices(w, req)
		if w.Code != http.StatusInternalServerError {
			t.Fatalf("status = %d, want 500 (body %s)", w.Code, w.Body.String())
		}
	})
	t.Run("nil hub is unavailable", func(t *testing.T) {
		s := newTestServer(t)
		token := createTestSession(t, s)
		s.liveHub = nil
		req := httptest.NewRequest(http.MethodGet, "/devices", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		s.handleDevices(w, req)
		if w.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503", w.Code)
		}
	})
	t.Run("nil queue is unavailable", func(t *testing.T) {
		s := newTestServer(t)
		token := createTestSession(t, s)
		s.liveHub.queue = nil
		req := httptest.NewRequest(http.MethodGet, "/devices", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		s.handleDevices(w, req)
		if w.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503", w.Code)
		}
	})
	t.Run("presence and queue footprint layered", func(t *testing.T) {
		s := newTestServer(t)
		token := createTestSession(t, s)
		if err := s.liveHub.queue.registerSeen("admin", "devOnline"); err != nil {
			t.Fatalf("registerSeen: %v", err)
		}
		if err := s.liveHub.queue.registerSeen("admin", "devOffline"); err != nil {
			t.Fatalf("registerSeen: %v", err)
		}
		if _, err := s.liveHub.queue.enqueue("admin", "devX", "devOffline", "teleport", "", "payload"); err != nil {
			t.Fatalf("enqueue: %v", err)
		}
		// devOnline has a live connection; devOffline does not.
		covinfraHubClient(s.liveHub, "admin", "devOnline", 16)

		req := httptest.NewRequest(http.MethodGet, "/devices", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		s.handleDevices(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200 (body %s)", w.Code, w.Body.String())
		}
		body := w.Body.String()
		if !strings.Contains(body, `"device_id":"devOnline"`) || !strings.Contains(body, `"online":true`) {
			t.Fatalf("devOnline must be listed online: %s", body)
		}
		if !strings.Contains(body, `"device_id":"devOffline"`) || !strings.Contains(body, `"queued":1`) {
			t.Fatalf("devOffline must be listed with 1 queued: %s", body)
		}
	})
	t.Run("queue store failure is a 500", func(t *testing.T) {
		// The session DB stays open; only the queue's DB is closed, so the
		// listDevices failure path is exercised specifically.
		s := newTestServer(t)
		token := createTestSession(t, s)
		broken, err := db.OpenInMemory()
		if err != nil {
			t.Fatalf("open broken db: %v", err)
		}
		if err := broken.Close(); err != nil {
			t.Fatalf("close broken db: %v", err)
		}
		s.liveHub.attachDeviceQueue(newDeviceQueue(broken.DB, deviceQueueConfig{TTL: time.Minute}))
		req := httptest.NewRequest(http.MethodGet, "/devices", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		s.handleDevices(w, req)
		if w.Code != http.StatusInternalServerError {
			t.Fatalf("status = %d, want 500 (body %s)", w.Code, w.Body.String())
		}
	})
}
