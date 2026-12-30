package server

import (
	"testing"
	"time"
)

// TestDeliverDropsEphemeralOnFullBuffer pins the flood fix: a full send
// buffer must not evict a client when the overflowing message is an
// ephemeral frame (live typing / presence pong). Evicting there let a
// flooding peer force-disconnect slow but alive clients.
func TestDeliverDropsEphemeralOnFullBuffer(t *testing.T) {
	for _, msgType := range []string{liveTypeEditBody, liveTypeEditSync, "pong"} {
		t.Run(msgType, func(t *testing.T) {
			hub := newLiveHub()
			c := &liveClient{hub: hub, send: make(chan liveMessage, 1), stop: make(chan struct{}), username: "alice"}
			hub.register(c)
			c.send <- liveMessage{Type: "filler"} // full buffer

			hub.deliver(c, liveMessage{Type: msgType, NoteID: 1, Body: "x"})

			hub.mu.RLock()
			_, stillRegistered := hub.clients[c]
			hub.mu.RUnlock()
			if !stillRegistered {
				t.Fatalf("ephemeral %s overflow evicted the client", msgType)
			}
			select {
			case <-c.stop:
				t.Fatalf("ephemeral %s overflow closed the stop channel", msgType)
			default:
			}
			// The overflowing frame was dropped; the buffer still holds only
			// the filler.
			if got := len(c.send); got != 1 {
				t.Fatalf("buffer holds %d messages, want the 1 filler (overflow dropped)", got)
			}
		})
	}
}

// TestDeliverStillEvictsStateChangeOnFullBuffer pins that the wedged-client
// eviction remains for state-change events: a client that cannot drain must
// still be disconnected rather than silently losing notes.changed events.
func TestDeliverStillEvictsStateChangeOnFullBuffer(t *testing.T) {
	hub := newLiveHub()
	conn, _ := covinfraWSDial(t)
	c := &liveClient{hub: hub, conn: conn, send: make(chan liveMessage, 1), stop: make(chan struct{}), username: "alice"}
	hub.register(c)
	c.send <- liveMessage{Type: "filler"} // full buffer

	hub.deliver(c, liveMessage{Type: liveTypeNotesChange})

	hub.mu.RLock()
	_, stillRegistered := hub.clients[c]
	hub.mu.RUnlock()
	if stillRegistered {
		t.Fatal("state-change overflow no longer evicts the wedged client")
	}
}

// TestAllowEphemeralFrameRateLimit pins the inbound flood guard: the burst
// is allowed, sustained flooding beyond the refill rate is dropped, and the
// bucket refills over time so legitimate typing is never blocked.
func TestAllowEphemeralFrameRateLimit(t *testing.T) {
	c := &liveClient{}
	// The full burst is available immediately.
	for i := 0; i < ephemeralFrameBurst; i++ {
		if !c.allowEphemeralFrame() {
			t.Fatalf("frame %d within the burst was denied", i+1)
		}
	}
	// Sustained flooding past the burst is denied...
	for i := 0; i < 50; i++ {
		if c.allowEphemeralFrame() {
			t.Fatalf("flood frame %d past the burst was allowed", i+1)
		}
	}
	// ...and the bucket refills so real typing resumes.
	time.Sleep(250 * time.Millisecond) // 2.5 tokens at 10/sec
	if !c.allowEphemeralFrame() {
		t.Fatal("bucket did not refill after 250ms")
	}
}
