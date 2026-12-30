package server

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math/big"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"github.com/i5heu/MentisEterna/internal/db"
	"github.com/i5heu/MentisEterna/internal/jobs"
)

const (
	liveTypeReady                  = "live.ready"
	liveTypeNotesChange            = "notes.changed"
	liveTypeJobsChange             = "jobs.changed"
	liveTypeJobsProgress           = "jobs.progress"
	liveTypePluginProgress         = "plugin.progress"
	liveTypeReplayRequest          = "replay_request"
	liveTypeResync                 = "live.resync"
	liveReasonInlineUploadResolved = "inline_upload_resolved"
	liveTypeEditSync               = "edit.sync"
	liveTypeEditBody               = "edit.body"
	liveTypeDeviceHello            = "device.hello"
	liveTypeDeviceMsg              = "device.msg"
	liveTypeDeviceAck              = "device.ack"
	liveTypeDeviceStatus           = "device.status"
	liveTypeDeviceOnline           = "device.online"
	liveTypeDeviceOffline          = "device.offline"

	// liveDeviceChannelTeleport is the E2E-encrypted payload channel. It is
	// the only channel eligible for offline queueing: pairing frames carry a
	// live mutual-consent handshake, so delivering them minutes later would
	// only produce stale prompts — they stay direct-only.
	liveDeviceChannelTeleport = "teleport"

	wsWriteWait  = 10 * time.Second
	wsPongWait   = 60 * time.Second
	wsPingPeriod = (wsPongWait * 9) / 10
	// Must accommodate live edit-body payloads (note markdown), which can be
	// larger than tiny control messages.
	wsMaxMessageSize = 4 << 20

	// Replay log bounds: the hub retains the most recent state-change events
	// so a client that briefly lost its connection can catch up exactly
	// (replay_request) instead of falling back to a blind full refetch.
	eventLogMaxEvents = 4096
	eventLogMaxBytes  = 8 << 20

	// liveJanitorInterval is the hub janitor's tick: queue sweeping plus
	// session revalidation of open websockets (L10).
	liveJanitorInterval = 30 * time.Second
)

type liveUploadResolution struct {
	NoteID           int64     `json:"note_id"`
	PlaceholderToken string    `json:"placeholder_token,omitempty"`
	Markdown         string    `json:"markdown,omitempty"`
	File             *NoteFile `json:"file,omitempty"`
}

// livePluginProgress carries a plugin-streamed progress payload (see
// notetype.ProgressReporter): the plugin chains its own JSON through Data.
type livePluginProgress struct {
	PluginID string          `json:"plugin_id"`
	Data     json.RawMessage `json:"data"`
}

type liveMessage struct {
	Type               string                `json:"type"`
	Timestamp          string                `json:"timestamp,omitempty"`
	Reason             string                `json:"reason,omitempty"`
	NoteIDs            []int64               `json:"note_ids,omitempty"`
	UploadResolution   *liveUploadResolution `json:"upload_resolution,omitempty"`
	Job                *jobs.RunEvent        `json:"job,omitempty"`
	PluginProgress     *livePluginProgress   `json:"plugin_progress,omitempty"`
	ClientSentAtMS     *float64              `json:"client_sent_at_ms,omitempty"`
	ServerReceivedAtUS int64                 `json:"server_received_at_us,omitempty"`
	ServerSentAtUS     int64                 `json:"server_sent_at_us,omitempty"`
	NoteID             int64                 `json:"note_id,omitempty"`
	Editing            *bool                 `json:"editing,omitempty"`
	DeviceID           string                `json:"device_id,omitempty"`
	Body               string                `json:"body,omitempty"`
	ToDeviceID         string                `json:"to_device_id,omitempty"`
	FromDeviceID       string                `json:"from_device_id,omitempty"`
	Channel            string                `json:"channel,omitempty"`
	Data               string                `json:"data,omitempty"`
	ClientMsgID        string                `json:"client_msg_id,omitempty"`
	QueueID            int64                 `json:"queue_id,omitempty"`
	Queued             int64                 `json:"queued,omitempty"`
	Status             string                `json:"status,omitempty"`
	ErrMsg             string                `json:"error,omitempty"`
	// Device hello proof-of-possession (M-5/M-6): the server sends a per-
	// connection nonce in live.ready; the client signs
	// "mentis-device-hello-v1|username|device_id|nonce" with the ECDSA key
	// whose fingerprint is the claimed device id, and sends the public JWK
	// plus the signature. Without PoP any session holder could claim any
	// device id (draining its queue, destroying messages via early acks).
	Nonce        string `json:"nonce,omitempty"`
	PublicKeyJWK string `json:"public_key_jwk,omitempty"`
	Signature    string `json:"signature,omitempty"`
	// Seq is the global monotonic sequence number stamped on every
	// replayable state-change event (notes.changed, jobs.*, plugin.progress).
	// It lets clients detect gaps across a reconnect and request an exact
	// replay instead of guessing (or blindly refetching everything).
	// Ephemeral frames (edit presence, device traffic, control frames) carry
	// no seq and are never replayed.
	Seq               int64  `json:"seq,omitempty"`
	LastSeq           int64  `json:"last_seq,omitempty"`
}

// eventLogEntry is one retained state-change event in the hub's replay log.
type eventLogEntry struct {
	seq  int64
	size int
	msg  liveMessage
}

type liveHub struct {
	mu       sync.RWMutex
	clients  map[*liveClient]struct{}
	devices  map[string]*liveClient
	upgrader websocket.Upgrader

	// validateSession re-checks a connection's session token against the
	// sessions table (L10). Wired once at server construction; nil disables
	// the janitor's session revalidation (directly-constructed test hubs).
	validateSession func(token string) error
	// janitorInterval is the session-revalidation / queue-sweep tick.
	// Tests may shorten it; production uses liveJanitorInterval.
	janitorInterval time.Duration

	// testDisableDeviceHelloPoP bypasses device.hello proof-of-possession
	// verification (M-5/M-6). Unexported and only settable from in-package
	// tests — never from config, env, or production code paths. Existing
	// device-channel tests predate PoP and use hardcoded device ids that are
	// not key fingerprints; rewriting them all to generate real ECDSA keys
	// would obscure what they actually test (queue semantics, presence,
	// routing). New tests for PoP itself must NOT set this flag.
	testDisableDeviceHelloPoP bool

	// queue is the persisted device-message queue (nil = queue disabled;
	// device.msg then falls back to direct-only routing). Attached once at
	// server construction; never mutated afterwards.
	queue *deviceQueue

	// drainLocks serializes queue drains per target device id so concurrent
	// triggers (enqueue, device.hello) cannot interleave deliveries or
	// double-advance a connection's watermark.
	drainMu    sync.Mutex
	drainLocks map[string]*sync.Mutex

	// The replay log (guarded by logMu): every state-change broadcast
	// (notes.changed, jobs.changed, jobs.progress, plugin.progress) gets a
	// globally monotonic seq, is appended here, and only then is delivered —
	// all under logMu, so per-client delivery order always matches seq
	// order. A reconnecting client that reports its last seen seq gets the
	// exact missed events replayed; if the log no longer reaches back that
	// far it gets a live.resync instead (and refetches everything).
	logMu       sync.Mutex
	logSeq      int64
	logRing     []eventLogEntry
	logBytes    int
	logMaxEvents int
	logMaxBytes  int
}

type liveClient struct {
	hub      *liveHub
	conn     *websocket.Conn
	send     chan liveMessage
	stop     chan struct{}
	username string
	deviceID string
	// sessionToken is the raw session token this connection authenticated
	// with; the janitor re-validates it periodically so revocation
	// (logout, password rotation, expiry) terminates the socket (L10).
	sessionToken string
	// helloNonce is the per-connection challenge for device.hello
	// proof-of-possession (M-5/M-6). Generated once at upgrade time and
	// sent in live.ready; the client must sign it with the private key
	// whose fingerprint matches the claimed device id.
	helloNonce string

	// ephemeralTokens/ephemeralLast are the token bucket rate-limiting
	// client-originated ephemeral frames (edit.sync / edit.body). They are
	// only touched by this connection's read loop, so no lock is needed.
	ephemeralTokens float64
	ephemeralLast   time.Time

	// helloTokens/helloLast are the token bucket rate-limiting device.hello
	// frames per connection (device-frontend #17 residual: bound
	// presence-flood force-disconnects). Read-loop only, no lock needed.
	helloTokens float64
	helloLast   time.Time

	// queueWatermark is the highest queue id handed to this connection
	// (guarded by the per-device drain lock): rows at or below it were
	// already delivered on this connection and must not be re-sent on it.
	// A fresh connection starts at 0 and therefore re-receives everything
	// not yet acked — the at-least-once redelivery contract.
	queueWatermark int64
}

func newLiveHub() *liveHub {
	return &liveHub{
		clients:      make(map[*liveClient]struct{}),
		devices:      make(map[string]*liveClient),
		drainLocks:   make(map[string]*sync.Mutex),
		logMaxEvents: eventLogMaxEvents,
		logMaxBytes:  eventLogMaxBytes,
		// janitorInterval defaults to liveJanitorInterval; tests may shorten it.
		janitorInterval: liveJanitorInterval,
		upgrader: websocket.Upgrader{
			ReadBufferSize:  1024,
			WriteBufferSize: 4096,
			CheckOrigin: func(_ *http.Request) bool {
				return true
			},
		},
	}
}

// attachDeviceQueue wires the persisted queue into the hub. Must be called
// before the hub serves connections (server construction time).
func (h *liveHub) attachDeviceQueue(q *deviceQueue) {
	h.queue = q
}

// publishReplayable stamps msg with the next global seq, appends it to the
// replay log, and delivers it to every connected client — all under logMu,
// so concurrent publishers serialize and every client receives events in seq
// order. The log is bounded (events and bytes); once it no longer reaches
// back to a client's last seen seq, that client gets a live.resync on its
// next replay_request.
func (h *liveHub) publishReplayable(msg liveMessage) {
	h.logMu.Lock()
	h.logSeq++
	msg.Seq = h.logSeq
	if msg.Timestamp == "" {
		msg.Timestamp = liveTimestamp()
	}
	payload, err := json.Marshal(msg)
	size := 0
	if err == nil {
		size = len(payload)
	}
	h.logRing = append(h.logRing, eventLogEntry{seq: msg.Seq, size: size, msg: msg})
	h.logBytes += size
	for len(h.logRing) > h.logMaxEvents ||
		(h.logBytes > h.logMaxBytes && len(h.logRing) > 1) {
		h.logBytes -= h.logRing[0].size
		h.logRing = h.logRing[1:]
	}
	// Deliver while still holding logMu: deliver() is non-blocking, and the
	// lock guarantees seq-ordered delivery per client across racing
	// publishers.
	h.broadcast(msg)
	h.logMu.Unlock()
}

// currentSeq returns the last assigned seq (0 before any event).
func (h *liveHub) currentSeq() int64 {
	h.logMu.Lock()
	defer h.logMu.Unlock()
	return h.logSeq
}

// replayTo delivers every logged event with seq > afterSeq to c, in order.
// It reports false when the log no longer reaches back that far (a gap) or
// the client claims a seq from the future — the caller then sends a
// live.resync so the client refetches everything instead of silently
// missing updates.
func (h *liveHub) replayTo(c *liveClient, afterSeq int64) bool {
	h.logMu.Lock()
	defer h.logMu.Unlock()
	if afterSeq > h.logSeq {
		return false // client from the future: nothing sensible to replay
	}
	if len(h.logRing) > 0 {
		floor := h.logRing[0].seq
		if afterSeq+1 < floor {
			return false // gap: the events after afterSeq were evicted
		}
	}
	for _, e := range h.logRing {
		if e.seq <= afterSeq {
			continue
		}
		c.hub.deliver(c, e.msg)
	}
	return true
}

// startJanitor periodically sweeps expired queue rows and re-validates open
// connections' session tokens until ctx is done. Safe to call on a hub with
// neither a queue nor a session validator (no-op).
func (h *liveHub) startJanitor(ctx context.Context) {
	if h == nil || (h.queue == nil && h.validateSession == nil) {
		return
	}
	interval := h.janitorInterval
	if interval <= 0 {
		interval = liveJanitorInterval
	}
	go func() {
		if h.queue != nil {
			if err := h.queue.sweepExpired(); err != nil {
				log.Printf("device queue: initial sweep: %v", err)
			}
		}
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if h.queue != nil {
					if err := h.queue.sweepExpired(); err != nil {
						log.Printf("device queue: sweep: %v", err)
					}
				}
				h.revalidateSessions()
			}
		}
	}()
}

// revalidateSessions closes every connection whose session token no longer
// validates (logged out, rotated, or expired) — L10: revocation must
// terminate open sockets, and the periodic check catches revocations that
// happen outside this process as well as plain expiry. Connections without a
// recorded token (test-constructed clients) are skipped.
func (h *liveHub) revalidateSessions() {
	if h == nil || h.validateSession == nil {
		return
	}
	h.mu.RLock()
	clients := make([]*liveClient, 0, len(h.clients))
	for c := range h.clients {
		clients = append(clients, c)
	}
	h.mu.RUnlock()
	for _, c := range clients {
		if c.sessionToken == "" {
			continue
		}
		if err := h.validateSession(c.sessionToken); err == nil {
			continue
		}
		h.mu.Lock()
		_, still := h.clients[c]
		if still {
			h.removeLocked(c)
		}
		h.mu.Unlock()
		if still && c.conn != nil {
			_ = c.conn.Close()
		}
	}
}

// CloseUser terminates every live connection belonging to username (L10:
// logout must kill open sockets, not just delete the session row). Device
// registry entries are dropped and peers learn the devices went offline,
// mirroring unregister.
func (h *liveHub) CloseUser(username string) {
	h.closeUserWhere(username, "")
}

// CloseOtherUserSessions terminates every connection of username EXCEPT the
// one holding keepToken (password rotation keeps the current session alive
// while revoking all others).
func (h *liveHub) CloseOtherUserSessions(username, keepToken string) {
	h.closeUserWhere(username, keepToken)
}

// closeUserWhere closes all of username's connections, skipping the one whose
// session token equals keepToken (empty keepToken = close all).
func (h *liveHub) closeUserWhere(username, keepToken string) {
	if h == nil {
		return
	}
	h.mu.Lock()
	var targets []*liveClient
	var offlineIDs []string
	for c := range h.clients {
		if c.username != username {
			continue
		}
		if keepToken != "" && c.sessionToken == keepToken {
			continue
		}
		targets = append(targets, c)
		if c.deviceID != "" && h.devices[c.deviceID] == c {
			offlineIDs = append(offlineIDs, c.deviceID)
		}
		h.removeLocked(c)
	}
	h.mu.Unlock()
	for _, c := range targets {
		if c.conn != nil {
			_ = c.conn.Close()
		}
	}
	for _, id := range offlineIDs {
		var queued int64
		if h.queue != nil {
			queued = h.queue.pendingCountFor(username, id)
		}
		h.broadcastToUser(username, nil, liveMessage{
			Type:     liveTypeDeviceOffline,
			DeviceID: id,
			Queued:   queued,
		})
	}
}

func (s *Server) handleWebSocket(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodGet) {
		return
	}
	username, token, err := s.sessionUsername(r)
	if errors.Is(err, db.ErrNotFound) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	} else if err != nil {
		writeErr(w, err)
		return
	}
	if s.liveHub == nil {
		http.Error(w, "live updates unavailable", http.StatusServiceUnavailable)
		return
	}
	if origin := r.Header.Get("Origin"); origin != "" {
		if err := s.validateTrustedOrigin(r); err != nil {
			http.Error(w, err.Error(), http.StatusForbidden)
			return
		}
	}

	conn, err := s.liveHub.upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	// M-5/M-6: generate a per-connection nonce for device.hello
	// proof-of-possession. The client must sign this nonce with the ECDSA
	// private key whose fingerprint matches the claimed device id.
	nonceBytes := make([]byte, 32)
	if _, err := rand.Read(nonceBytes); err != nil {
		log.Printf("live: generate hello nonce: %v", err)
		return
	}
	helloNonce := hex.EncodeToString(nonceBytes)

	client := &liveClient{
		hub:          s.liveHub,
		conn:         conn,
		send:         make(chan liveMessage, 64),
		stop:         make(chan struct{}),
		username:     username,
		sessionToken: token,
		helloNonce:   helloNonce,
	}
	s.liveHub.register(client)
	// live.ready reports the server's current event seq: a client that has
	// seen events before compares it with its last seen seq and either knows
	// it is in sync or asks for an exact replay (replay_request). Fresh
	// clients (no state) simply treat ready as "refetch everything".
	// It also carries the device.hello PoP nonce (M-5/M-6).
	client.enqueueJSON(liveMessage{
		Type:      liveTypeReady,
		Timestamp: liveTimestamp(),
		Seq:       s.liveHub.currentSeq(),
		Nonce:     helloNonce,
	})
	go client.writeLoop()
	client.readLoop()
}

// wsCheckOrigin is the websocket upgrader's CheckOrigin, wired to the same
// trusted-origin validation the HTTP middleware uses (one L-16 residual): a
// browser socket carrying an untrusted Origin is refused at upgrade time.
// Requests without an Origin header (non-browser clients) pass; the
// in-handler check in handleWebSocket remains as defense in depth.
func (s *Server) wsCheckOrigin(r *http.Request) bool {
	if strings.TrimSpace(r.Header.Get("Origin")) == "" {
		return true
	}
	return s.validateTrustedOrigin(r) == nil
}

func (s *Server) notifyNotesChanged(reason string, noteIDs ...int64) {
	if s == nil || s.liveHub == nil {
		return
	}
	normalized := uniquePositiveNoteIDs(noteIDs)
	if len(normalized) == 0 {
		return
	}
	s.liveHub.publishReplayable(liveMessage{
		Type:    liveTypeNotesChange,
		Reason:  reason,
		NoteIDs: normalized,
	})
}

func (s *Server) notifyJobEvent(evt jobs.RunEvent) {
	if s == nil || s.liveHub == nil {
		return
	}
	liveType := liveTypeJobsChange
	if evt.Type == "progress" {
		liveType = liveTypeJobsProgress
	}
	copied := evt
	s.liveHub.publishReplayable(liveMessage{
		Type: liveType,
		Job:  &copied,
	})
}

// broadcastPluginProgress relays a plugin's streamed progress payload (see
// notetype.ProgressReporter) to all connected clients as a plugin.progress
// live message. Pure relay: the server never interprets the plugin's JSON.
func (s *Server) broadcastPluginProgress(pluginID string, payload json.RawMessage) {
	if s == nil || s.liveHub == nil || len(payload) == 0 {
		return
	}
	s.liveHub.publishReplayable(liveMessage{
		Type: liveTypePluginProgress,
		PluginProgress: &livePluginProgress{
			PluginID: pluginID,
			Data:     payload,
		},
	})
}

func (s *Server) notifyInlineUploadResolved(noteID int64, placeholderToken, markdown string, file *NoteFile) {
	if s == nil || s.liveHub == nil || noteID <= 0 {
		return
	}

	var fileCopy *NoteFile
	if file != nil {
		copied := *file
		fileCopy = &copied
	}

	s.liveHub.publishReplayable(liveMessage{
		Type:    liveTypeNotesChange,
		Reason:  liveReasonInlineUploadResolved,
		NoteIDs: []int64{noteID},
		UploadResolution: &liveUploadResolution{
			NoteID:           noteID,
			PlaceholderToken: placeholderToken,
			Markdown:         markdown,
			File:             fileCopy,
		},
	})
}

func (h *liveHub) register(client *liveClient) {
	h.mu.Lock()
	h.clients[client] = struct{}{}
	h.mu.Unlock()
}

// registerDevice announces deviceID on connection c. It returns an error when
// the hello must be refused — currently only for a cross-user device-id claim
// (device-frontend #5 residual: the registry must not let one account take
// over another account's device id; proof-of-possession already requires the
// victim's private key, this is defense in depth). Transient registry
// failures are logged and do not block the live path.
func (h *liveHub) registerDevice(c *liveClient, deviceID string) error {
	// Persist the registry entry BEFORE anything is broadcast: from this
	// point on peers may queue messages for the device even while it is
	// offline. Cross-user claims are refused BEFORE persisting anything.
	if h.queue != nil {
		if owner, err := h.queue.ownerOf(deviceID); err != nil {
			log.Printf("device registry: ownership lookup: %v", err)
		} else if owner != "" && owner != c.username {
			return ErrDeviceRegistryConflict
		}
		if err := h.queue.registerSeen(c.username, deviceID); err != nil {
			log.Printf("device registry: %v", err)
		}
	}

	h.mu.Lock()
	oldID := c.deviceID
	if oldID != "" && h.devices[oldID] == c {
		delete(h.devices, oldID)
		// Device-frontend #2 residual: evict the previous id's drain lock on
		// re-hello (same TryLock pattern as removeLocked) so re-announcing
		// under a new id does not pin a map entry for the process lifetime.
		h.drainMu.Lock()
		if mu, ok := h.drainLocks[oldID]; ok && mu.TryLock() {
			mu.Unlock()
			delete(h.drainLocks, oldID)
		}
		h.drainMu.Unlock()
	}
	c.deviceID = deviceID
	h.devices[deviceID] = c // last connection wins if the same id reconnects
	// Presence state sync: snapshot the current same-user registry so the
	// (re)announcing connection immediately learns who else is online.
	// device.online broadcasts only fire when a device connects, so without
	// this a fresh hello would know nothing about devices that announced
	// while it was away (e.g. after a reload or right after pairing).
	online := make([]string, 0, len(h.devices))
	for id, cl := range h.devices {
		if id != deviceID && cl.username == c.username {
			online = append(online, id)
		}
	}
	h.mu.Unlock()

	var queued int64
	if h.queue != nil {
		queued = h.queue.pendingCountFor(c.username, deviceID)
	}
	h.broadcastToUser(c.username, c, liveMessage{
		Type:     liveTypeDeviceOnline,
		DeviceID: deviceID,
		Queued:   queued,
	})

	// Deliver the snapshot to this connection only (its own writeLoop drains
	// the send channel; do not broadcast — the peers already learned about
	// this device via the broadcast above).
	for _, id := range online {
		c.enqueueJSON(liveMessage{Type: liveTypeDeviceOnline, DeviceID: id})
	}

	// Drain everything queued for this device while it was away, in FIFO
	// order (asynchronously: a large backlog must not block the hello).
	if h.queue != nil {
		go h.drainDevice(c.username, deviceID, 0, nil, "")
	}
	return nil
}

func (h *liveHub) routeToDevice(toDeviceID string, from *liveClient, msg liveMessage) {
	h.mu.RLock()
	target := h.devices[toDeviceID]
	h.mu.RUnlock()
	if target == nil || target == from || target.username != from.username {
		return // unknown, self, or cross-user: silently drop
	}
	target.enqueueJSON(msg)
}

// handleDeviceMsg processes one inbound device.msg from a registered sender
// connection. With a queue attached, teleport-channel frames are persisted
// and drained to the target (online now or at its next hello); the sender
// receives a device.status frame with the honest per-message outcome:
//
//	delivered — handed to the target's live connection (still deleted only
//	            on the receiver's ack)
//	queued    — target offline; persisted until its next hello or the TTL
//	refused   — unknown device, cross-user target, caps exceeded, or a
//	            direct-only channel (pairing) with an offline target
//
// Without a queue the hub falls back to the legacy direct-only relay.
func (h *liveHub) handleDeviceMsg(from *liveClient, m liveMessage) {
	if m.ToDeviceID == "" || from.deviceID == "" {
		return // malformed or unannounced sender: ignore
	}
	if m.ToDeviceID == from.deviceID {
		return // self-addressed: ignore (matches the legacy relay guard)
	}
	msg := liveMessage{
		Type:         liveTypeDeviceMsg,
		ToDeviceID:   m.ToDeviceID,
		FromDeviceID: from.deviceID,
		Channel:      m.Channel,
		Data:         m.Data,
	}
	if h.queue == nil {
		h.routeToDevice(m.ToDeviceID, from, msg)
		return
	}

	if m.Channel != liveDeviceChannelTeleport {
		// Direct-only channels (pairing's live consent handshake): never
		// persisted, so an offline target is an immediate refusal instead
		// of a silent drop or a stale delayed prompt.
		target := h.lookupDeviceConn(from.username, m.ToDeviceID)
		if target == nil {
			h.sendStatus(from, liveDeviceStatusRefused, 0, m.ClientMsgID, m.ToDeviceID,
				"device is offline (channel is delivered live only)")
			return
		}
		h.deliver(target, msg)
		h.sendStatus(from, liveDeviceStatusDelivered, 0, m.ClientMsgID, m.ToDeviceID, "")
		return
	}

	// Queued channel: authorize the target (known registry device owned by
	// the sender's own account) before persisting anything.
	owner, err := h.queue.ownerOf(m.ToDeviceID)
	if err != nil {
		log.Printf("device queue: target lookup: %v", err)
		h.sendStatus(from, liveDeviceStatusRefused, 0, m.ClientMsgID, m.ToDeviceID, "queue unavailable")
		return
	}
	if owner != from.username {
		// Unknown device and cross-user targeting share one refusal —
		// no oracle for which device ids exist under other accounts.
		h.sendStatus(from, liveDeviceStatusRefused, 0, m.ClientMsgID, m.ToDeviceID, "unknown device")
		return
	}
	queueID, err := h.queue.enqueue(from.username, from.deviceID, m.ToDeviceID, m.Channel, m.ClientMsgID, m.Data)
	if err != nil {
		switch {
		case errors.Is(err, ErrDeviceQueueFull):
			h.sendStatus(from, liveDeviceStatusRefused, 0, m.ClientMsgID, m.ToDeviceID,
				"device queue is full — try again after it picks up its backlog")
		default:
			log.Printf("device queue: enqueue: %v", err)
			h.sendStatus(from, liveDeviceStatusRefused, 0, m.ClientMsgID, m.ToDeviceID, "queue unavailable")
		}
		return
	}

	// Deliver now if the target happens to be online. The drain owns the
	// sender's status frame: it knows whether the row actually reached a
	// live connection (delivered) or is still pending (queued).
	go h.drainDevice(from.username, m.ToDeviceID, queueID, from, m.ClientMsgID)
}

// Device status values reported back to senders.
const (
	liveDeviceStatusDelivered = "delivered"
	liveDeviceStatusQueued    = "queued"
	liveDeviceStatusRefused   = "refused"
)

// lookupDeviceConn returns the registered live connection for deviceID when
// it currently belongs to username, else nil.
func (h *liveHub) lookupDeviceConn(username, deviceID string) *liveClient {
	h.mu.RLock()
	defer h.mu.RUnlock()
	c := h.devices[deviceID]
	if c == nil || c.username != username {
		return nil
	}
	return c
}

// maxDeviceIDLen bounds a device id's length. Real ids are 64-hex SHA-256
// key fingerprints; the cap is generous to stay compatible while bounding
// per-row storage (a hello previously accepted ids up to the 4 MiB frame
// limit, each persisting a registry row).
const maxDeviceIDLen = 128

// validDeviceID reports whether a device id is non-empty, bounded in length,
// and limited to a safe charset (alphanumerics, dash, underscore) — no
// control characters or path separators.
func validDeviceID(id string) bool {
	if id == "" || len(id) > maxDeviceIDLen {
		return false
	}
	for _, ch := range id {
		ok := ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' || ch == '-' || ch == '_'
		if !ok {
			return false
		}
	}
	return true
}

// deviceHelloSignedPayload builds the exact byte string the client signs for
// device.hello proof-of-possession (M-5/M-6). Both sides must construct
// identical bytes. The username is deliberately excluded: the WebSocket
// connection is already authenticated to a specific user server-side, so
// binding the signature to the username would be redundant — the PoP proves
// possession of the private key for the claimed device id, bound to the
// per-connection nonce (preventing replay).
func deviceHelloSignedPayload(deviceID, nonce string) []byte {
	return []byte("mentis-device-hello-v1|" + deviceID + "|" + nonce)
}

// verifyDeviceHelloPoP verifies a device.hello proof-of-possession:
//  1. The provided public key JWK's SHA-256 fingerprint (over the exact JWK
//     JSON string the client used) must equal the claimed device id.
//  2. The ECDSA-P256 signature over deviceHelloSignedPayload must verify
//     against that public key.
//
// publicKeyJWKRaw is the exact JSON string the client hashed for its
// fingerprint — the server hashes the same bytes rather than re-serializing,
// avoiding canonicalization mismatches.
func verifyDeviceHelloPoP(deviceID, nonce, publicKeyJWKRaw, signatureB64 string) error {
	// Step 1: fingerprint check — SHA-256 of the raw JWK JSON must equal the
	// claimed device id. This binds the key to the id.
	sum := sha256.Sum256([]byte(publicKeyJWKRaw))
	fingerprint := hex.EncodeToString(sum[:])
	if fingerprint != deviceID {
		return fmt.Errorf("device hello: public key fingerprint %s does not match claimed device id %s", fingerprint, deviceID)
	}

	// Step 2: parse the JWK to extract the ECDSA P-256 public key.
	var jwk struct {
		Kty string `json:"kty"`
		Crv string `json:"crv"`
		X   string `json:"x"`
		Y   string `json:"y"`
	}
	if err := json.Unmarshal([]byte(publicKeyJWKRaw), &jwk); err != nil {
		return fmt.Errorf("device hello: parse public key JWK: %w", err)
	}
	if jwk.Kty != "EC" || jwk.Crv != "P-256" {
		return fmt.Errorf("device hello: unsupported key type %q/%q (want EC/P-256)", jwk.Kty, jwk.Crv)
	}
	xBytes, err := base64.RawURLEncoding.DecodeString(jwk.X)
	if err != nil {
		return fmt.Errorf("device hello: decode JWK x: %w", err)
	}
	yBytes, err := base64.RawURLEncoding.DecodeString(jwk.Y)
	if err != nil {
		return fmt.Errorf("device hello: decode JWK y: %w", err)
	}
	// SA1019: ecdsa.PublicKey.X/Y are deprecated in Go 1.26+ for MUTATION
	// after construction. Setting them once here during construction from
	// validated curve coordinates is the only way to build an ECDSA public
	// key from raw JWK coordinates — the standard library offers no
	// constructor, and crypto/ecdh does not support ECDSA verification.
	// The coordinates are validated by ecdsa.Verify during signature checking.
	//nolint:staticcheck // SA1019: construction-time assignment, not mutation
	pubKey := &ecdsa.PublicKey{
		Curve: elliptic.P256(),
		X:     new(big.Int).SetBytes(xBytes),
		Y:     new(big.Int).SetBytes(yBytes),
	}

	// Step 3: decode and verify the signature. WebCrypto ECDSA produces raw
	// r||s concatenation (64 bytes for P-256), not ASN.1 DER.
	sigBytes, err := base64.StdEncoding.DecodeString(signatureB64)
	if err != nil {
		return fmt.Errorf("device hello: decode signature: %w", err)
	}
	if len(sigBytes) != 64 {
		return fmt.Errorf("device hello: signature must be 64 bytes (r||s), got %d", len(sigBytes))
	}
	r := new(big.Int).SetBytes(sigBytes[:32])
	s := new(big.Int).SetBytes(sigBytes[32:])

	payload := deviceHelloSignedPayload(deviceID, nonce)
	payloadHash := sha256.Sum256(payload)
	if !ecdsa.Verify(pubKey, payloadHash[:], r, s) {
		return fmt.Errorf("device hello: signature verification failed")
	}
	return nil
}

// deviceDrainLock returns the per-device serialization lock for queue drains.
func (h *liveHub) deviceDrainLock(deviceID string) *sync.Mutex {
	h.drainMu.Lock()
	defer h.drainMu.Unlock()
	mu, ok := h.drainLocks[deviceID]
	if !ok {
		mu = &sync.Mutex{}
		h.drainLocks[deviceID] = mu
	}
	return mu
}

// drainDevice delivers pending queue rows for one target device in FIFO
// order. It is the only writer of a connection's queueWatermark and is
// serialized per device by deviceDrainLock, so deliveries from concurrent
// triggers (enqueue, hello) never interleave or reorder.
//
// triggerID identifies the row whose enqueue spawned this drain (0 for
// hello-triggered drains): if the drain hands that row to a live connection,
// its sender gets a `delivered` status here; otherwise the fallback status is
// `queued`. Every row the drain delivers also earns its own sender a
// `delivered` status, so a device that comes back online effectively
// acknowledges everything that left its queue.
//
// deliverQueued applies real backpressure: a slow target blocks the drain
// (on its own goroutine) instead of overflowing the send buffer, and an
// evicted/unregistered target stops the drain, leaving rows pending for the
// next hello.
func (h *liveHub) drainDevice(username, toDeviceID string, triggerID int64, sender *liveClient, clientMsgID string) {
	if h.queue == nil {
		return
	}
	mu := h.deviceDrainLock(toDeviceID)
	mu.Lock()
	defer mu.Unlock()

	triggerDelivered := false
	for {
		target := h.lookupDeviceConn(username, toDeviceID)
		if target == nil {
			break // offline: rows stay queued for the next hello
		}
		rows, err := h.queue.pendingAfter(username, toDeviceID, target.queueWatermark, 1)
		if err != nil {
			log.Printf("device queue: drain: %v", err)
			break
		}
		if len(rows) == 0 {
			break
		}
		row := rows[0]
		msg := liveMessage{
			Type:         liveTypeDeviceMsg,
			ToDeviceID:   row.ToDeviceID,
			FromDeviceID: row.FromDeviceID,
			Channel:      row.Channel,
			Data:         row.Data,
			QueueID:      row.ID,
		}
		if !h.deliverQueued(target, msg) {
			break // connection gone: row stays queued for the next hello
		}
		target.queueWatermark = row.ID
		h.notifyRowDelivered(username, row)
		if row.ID == triggerID {
			triggerDelivered = true
		}
	}

	if triggerID > 0 && sender != nil && !triggerDelivered {
		h.sendStatus(sender, liveDeviceStatusQueued, triggerID, clientMsgID, toDeviceID, "")
	}
}

// notifyRowDelivered tells the row's sender (if currently online) that their
// queued message reached the target device.
func (h *liveHub) notifyRowDelivered(username string, row deviceQueuedMsg) {
	if row.FromDeviceID == "" {
		return
	}
	sender := h.lookupDeviceConn(username, row.FromDeviceID)
	if sender == nil {
		return // sender offline: nothing to report to
	}
	h.sendStatus(sender, liveDeviceStatusDelivered, row.ID, row.ClientMsgID, row.ToDeviceID, "")
}

// sendStatus reports a device.msg outcome to the sender's connection.
func (h *liveHub) sendStatus(to *liveClient, status string, queueID int64, clientMsgID, toDeviceID, errMsg string) {
	if to == nil {
		return
	}
	h.deliver(to, liveMessage{
		Type:        liveTypeDeviceStatus,
		Status:      status,
		QueueID:     queueID,
		ClientMsgID: clientMsgID,
		ToDeviceID:  toDeviceID,
		ErrMsg:      errMsg,
	})
}

// deliverQueued hands msg to a queue-drain target with backpressure: it waits
// for send-buffer space instead of overflowing or evicting, and aborts when
// the connection is (being) torn down. Blocking is safe — drains run on
// their own goroutines and hold no hub lock here. A nil stop channel
// (test-constructed clients) degrades to a non-blocking attempt.
func (h *liveHub) deliverQueued(c *liveClient, msg liveMessage) bool {
	h.mu.RLock()
	_, registered := h.clients[c]
	h.mu.RUnlock()
	if !registered {
		return false
	}
	if c.stop == nil {
		select {
		case c.send <- msg:
			return true
		default:
			return false
		}
	}
	select {
	case c.send <- msg:
		return true
	case <-c.stop:
		return false
	}
}

// deliver hands msg to one client's write loop. The registered-check,
// the send, and any eviction share the hub lock with unregister's
// stop-channel close — teardown is signalled through c.stop (the send
// channel itself is never closed, so queue drains may block on it safely),
// and the buffer check guarantees delivery never blocks while holding the
// lock.
func (h *liveHub) deliver(c *liveClient, msg liveMessage) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, ok := h.clients[c]; !ok {
		return // already unregistered
	}
	select {
	case c.send <- msg:
	default:
		// Ephemeral frames (live typing, presence pongs) are transient by
		// design: drop them on a full buffer instead of evicting. Evicting
		// here would let a flooding peer force-disconnect a slow but alive
		// client; state-change events keep the wedged-client eviction below.
		if isEphemeralLiveType(msg.Type) {
			return
		}
		// Wedged write loop: evict under the same lock discipline as
		// unregister (device registry included, stop signalled exactly once).
		h.removeLocked(c)
		_ = c.conn.Close()
	}
}

// isEphemeralLiveType reports whether a message type is transient
// (drop-on-floor safe) rather than a state change that must be delivered or
// answered with a resync. Presence frames (device.online/device.offline) are
// ephemeral too: presence is re-synced on every device.hello, so dropping
// them on a full buffer is safe — evicting the slow client instead would let
// a flooding peer force-disconnect it (device-frontend #17 residual).
// device.msg data frames are NOT ephemeral: they carry payloads.
func isEphemeralLiveType(t string) bool {
	return t == liveTypeEditSync || t == liveTypeEditBody || t == "pong" ||
		t == liveTypeDeviceOnline || t == liveTypeDeviceOffline
}

// Ephemeral inbound rate limit: the frontend debounces edit.body to one
// frame per 300 ms, so a sustained rate above this is a flood, not typing.
// Flooding previously filled other connections' send buffers and
// force-disconnected them through the wedged-client eviction in deliver.
const (
	ephemeralFrameRate  = 10 // sustained frames/sec per connection
	ephemeralFrameBurst = 20
)

// allowEphemeralFrame consumes one token from the connection's ephemeral
// frame bucket, refilling at ephemeralFrameRate up to ephemeralFrameBurst.
// Called only from the connection's read loop.
func (c *liveClient) allowEphemeralFrame() bool {
	now := time.Now()
	if c.ephemeralLast.IsZero() {
		c.ephemeralLast = now
		c.ephemeralTokens = ephemeralFrameBurst
	}
	c.ephemeralTokens += now.Sub(c.ephemeralLast).Seconds() * ephemeralFrameRate
	if c.ephemeralTokens > ephemeralFrameBurst {
		c.ephemeralTokens = ephemeralFrameBurst
	}
	c.ephemeralLast = now
	if c.ephemeralTokens < 1 {
		return false
	}
	c.ephemeralTokens--
	return true
}

// Device-hello rate limit (device-frontend #17 residual): each hello
// broadcasts presence and persists a registry row, so a flooding connection
// must not force-disconnect slow peers or grow the registry without bound.
// The bucket allows a short burst (re-hellos after reloads) and then
// sustains ~10 hellos/minute. Excess hellos are dropped silently, never
// answered with a disconnect.
const (
	deviceHelloRatePerSec = 10.0 / 60.0 // sustained hellos/sec per connection
	deviceHelloBurst      = 20.0
)

// allowDeviceHello consumes one token from the connection's device.hello
// bucket. Called only from the connection's read loop.
func (c *liveClient) allowDeviceHello() bool {
	now := time.Now()
	if c.helloLast.IsZero() {
		c.helloLast = now
		c.helloTokens = deviceHelloBurst
	}
	c.helloTokens += now.Sub(c.helloLast).Seconds() * deviceHelloRatePerSec
	if c.helloTokens > deviceHelloBurst {
		c.helloTokens = deviceHelloBurst
	}
	c.helloLast = now
	if c.helloTokens < 1 {
		return false
	}
	c.helloTokens--
	return true
}

// removeLocked unregisters c: signals its write loop exactly once via c.stop
// and drops its device-registry entry. Caller holds h.mu. A nil stop channel
// (test-constructed clients) is skipped.
func (h *liveHub) removeLocked(c *liveClient) {
	if _, ok := h.clients[c]; ok {
		delete(h.clients, c)
		if c.stop != nil {
			close(c.stop)
		}
	}
	if c.deviceID != "" && h.devices[c.deviceID] == c {
		delete(h.devices, c.deviceID)
		// Evict the per-device drain lock when no drain holds it: entries
		// were previously never deleted, so every announced device id pinned
		// a map entry for the process lifetime. TryLock keeps the entry while
		// a drain is in flight — deleting it mid-drain would let a
		// reconnecting device drain concurrently with the old drain (both
		// re-resolve the connection per row → double delivery).
		h.drainMu.Lock()
		if mu, ok := h.drainLocks[c.deviceID]; ok && mu.TryLock() {
			mu.Unlock()
			delete(h.drainLocks, c.deviceID)
		}
		h.drainMu.Unlock()
	}
}

func (h *liveHub) unregister(client *liveClient) {
	h.mu.Lock()
	deviceRegistered := client.deviceID != "" && h.devices[client.deviceID] == client
	deviceID := client.deviceID
	username := client.username
	h.removeLocked(client)
	h.mu.Unlock()
	if deviceRegistered {
		var queued int64
		if h.queue != nil {
			queued = h.queue.pendingCountFor(username, deviceID)
		}
		h.broadcastToUser(username, nil, liveMessage{
			Type:     liveTypeDeviceOffline,
			DeviceID: deviceID,
			Queued:   queued,
		})
	}
}

func (h *liveHub) broadcast(msg liveMessage) {
	h.mu.RLock()
	clients := make([]*liveClient, 0, len(h.clients))
	for client := range h.clients {
		clients = append(clients, client)
	}
	h.mu.RUnlock()

	for _, client := range clients {
		h.deliver(client, msg)
	}
}

func (h *liveHub) broadcastToUser(username string, except *liveClient, msg liveMessage) {
	h.mu.RLock()
	targets := make([]*liveClient, 0, len(h.clients))
	for cl := range h.clients {
		if cl.username == username && cl != except {
			targets = append(targets, cl)
		}
	}
	h.mu.RUnlock()

	for _, cl := range targets {
		h.deliver(cl, msg)
	}
}

func (c *liveClient) enqueueJSON(msg liveMessage) {
	c.hub.deliver(c, msg)
}

func (c *liveClient) readLoop() {
	defer func() {
		c.hub.unregister(c)
		_ = c.conn.Close()
	}()
	c.conn.SetReadLimit(wsMaxMessageSize)
	_ = c.conn.SetReadDeadline(time.Now().Add(wsPongWait))
	c.conn.SetPongHandler(func(string) error {
		return c.conn.SetReadDeadline(time.Now().Add(wsPongWait))
	})
	for {
		msgType, msg, err := c.conn.ReadMessage()
		if err != nil {
			return
		}
		if msgType == websocket.TextMessage {
			var m struct {
				Type         string   `json:"type"`
				ClientSentAtMS *float64 `json:"client_sent_at_ms"`
				NoteID       int64    `json:"note_id"`
				Editing      *bool    `json:"editing"`
				DeviceID     string   `json:"device_id"`
				Body         string   `json:"body"`
				ToDeviceID   string   `json:"to_device_id"`
				Channel      string   `json:"channel"`
				Data         string   `json:"data"`
				ClientMsgID  string   `json:"client_msg_id"`
				QueueID      int64    `json:"queue_id"`
				LastSeq      int64    `json:"last_seq"`
				PublicKeyJWK string   `json:"public_key_jwk"`
				Signature    string   `json:"signature"`
			}
			if json.Unmarshal(msg, &m) != nil {
				continue
			}
			switch m.Type {
			case "ping":
				receivedAt := time.Now().UTC()
				c.enqueueJSON(liveMessage{
					Type:               "pong",
					ClientSentAtMS:     m.ClientSentAtMS,
					ServerReceivedAtUS: receivedAt.UnixMicro(),
				})
			case liveTypeReplayRequest:
				// The client saw state-change events before and wants the
				// gap after its last seen seq replayed exactly. When the log
				// can no longer reach back that far the client gets a
				// live.resync (carrying the current seq so it can resume
				// from there) and refetches everything — the same recovery
				// as a fresh connection, without silently dropping the
				// missed updates.
				if !c.hub.replayTo(c, m.LastSeq) {
					c.hub.deliver(c, liveMessage{
						Type:      liveTypeResync,
						Timestamp: liveTimestamp(),
						Seq:       c.hub.currentSeq(),
					})
				}
			case liveTypeEditSync:
				if m.Editing == nil || m.NoteID <= 0 {
					continue // malformed: ignore silently
				}
				if !c.allowEphemeralFrame() {
					continue // flood protection: drop, never disconnect
				}
				// Device-frontend #16 residual: a registered connection may
				// not claim a different device id in edit presence. (The drop
				// applies when the connection HAS a registered id; see the
				// edit.body case for the full rule.)
				if c.deviceID != "" && m.DeviceID != "" && m.DeviceID != c.deviceID {
					continue // spoofed device id: drop silently
				}
				c.hub.broadcastToUser(c.username, c, liveMessage{
					Type:     liveTypeEditSync,
					NoteID:   m.NoteID,
					Editing:  m.Editing,
					DeviceID: m.DeviceID,
				})
			case liveTypeEditBody:
				if m.NoteID <= 0 {
					continue // malformed: ignore silently
				}
				if !c.allowEphemeralFrame() {
					continue // flood protection: drop, never disconnect
				}
				// Device-frontend #16 residual: bind the claimed device id to
				// the connection's registered id. A connection that has
				// announced a device may not relay edit frames claiming a
				// different one. Connections that never sent device.hello keep
				// the legacy relay behavior (existing clients/tests); the id
				// they claim is presence metadata only — edit frames broadcast
				// solely to same-user connections in this single-account app.
				// Strict binding for unregistered connections would require
				// updating live_sync_test.go (integrator follow-up).
				if c.deviceID != "" && m.DeviceID != "" && m.DeviceID != c.deviceID {
					continue // spoofed device id: drop silently
				}
				c.hub.broadcastToUser(c.username, c, liveMessage{
					Type:     liveTypeEditBody,
					NoteID:   m.NoteID,
					Body:     m.Body,
					DeviceID: m.DeviceID,
				})
			case liveTypeDeviceHello:
				// Device ids are bounded and charset-checked: the server
				// previously accepted any non-empty string up to the 4 MiB
				// frame limit, and every hello persisted a registry row plus
				// a drain-lock entry — a flood grew the DB and memory without
				// bound (measured ~100 MB/s of DB growth with multi-MB ids).
				if !validDeviceID(m.DeviceID) {
					log.Printf("live: refusing device.hello with invalid device id (len=%d)", len(m.DeviceID))
					continue
				}
				// Presence-flood guard: bound hellos per connection before
				// any signature work or registry writes (drop, never
				// disconnect).
				if !c.allowDeviceHello() {
					continue
				}
				// M-5/M-6: proof-of-possession. The client must sign the
				// per-connection nonce with the ECDSA private key whose
				// fingerprint matches the claimed device id. Without this,
				// any session holder could claim any device id — draining
				// its queue, destroying messages via early acks, spoofing
				// presence (all live-proven in the security audits).
				// In-package tests may set testDisableDeviceHelloPoP on the
				// hub to bypass this (they use hardcoded non-fingerprint ids).
				if !c.hub.testDisableDeviceHelloPoP {
					if m.PublicKeyJWK == "" || m.Signature == "" {
						log.Printf("live: refusing device.hello for %s: missing proof-of-possession (public_key_jwk/signature)", m.DeviceID)
						continue
					}
					if err := verifyDeviceHelloPoP(m.DeviceID, c.helloNonce, m.PublicKeyJWK, m.Signature); err != nil {
						log.Printf("live: refusing device.hello for %s: PoP verification failed: %v", m.DeviceID, err)
						continue
					}
				}
				if err := c.hub.registerDevice(c, m.DeviceID); err != nil {
					// Cross-user device-id claim (device-frontend #5): refuse
					// the registration entirely.
					log.Printf("live: refusing device.hello for %s: %v", m.DeviceID, err)
					continue
				}
			case liveTypeDeviceMsg:
				c.hub.handleDeviceMsg(c, liveMessage{
					ToDeviceID:  m.ToDeviceID,
					Channel:     m.Channel,
					Data:        m.Data,
					ClientMsgID: m.ClientMsgID,
				})
			case liveTypeDeviceAck:
				// The receiver confirms a delivered queue row; the row is
				// retired (guarded by this connection's device id and user).
				// Acks for unknown rows (duplicates, redeliveries) are fine.
				if m.QueueID > 0 && c.deviceID != "" && c.hub.queue != nil {
					if err := c.hub.queue.ack(c.username, c.deviceID, m.QueueID); err != nil {
						log.Printf("device queue: ack: %v", err)
					}
				}
			}
		}
	}
}

func (c *liveClient) writeLoop() {
	ticker := time.NewTicker(wsPingPeriod)
	defer func() {
		ticker.Stop()
		_ = c.conn.Close()
	}()
	for {
		select {
		case msg, ok := <-c.send:
			_ = c.conn.SetWriteDeadline(time.Now().Add(wsWriteWait))
			if !ok {
				_ = c.conn.WriteMessage(websocket.CloseMessage, []byte{})
				return
			}
			if msg.Type == "pong" {
				sentAt := time.Now().UTC()
				if msg.ServerSentAtUS == 0 {
					msg.ServerSentAtUS = sentAt.UnixMicro()
				}
				if msg.Timestamp == "" {
					msg.Timestamp = sentAt.Format(time.RFC3339Nano)
				}
			} else if msg.Timestamp == "" {
				msg.Timestamp = liveTimestamp()
			}
			payload, err := json.Marshal(msg)
			if err != nil {
				log.Printf("live: marshal event %s: %v", msg.Type, err)
				return
			}
			if err := c.conn.WriteMessage(websocket.TextMessage, payload); err != nil {
				return
			}
		case <-c.stop:
			// Unregistered (evicted or socket dead): retire gracefully. The
			// send channel is intentionally never closed, so drain back-
			// pressure (deliverQueued) can block on it safely.
			_ = c.conn.SetWriteDeadline(time.Now().Add(wsWriteWait))
			_ = c.conn.WriteMessage(websocket.CloseMessage, []byte{})
			return
		case <-ticker.C:
			_ = c.conn.SetWriteDeadline(time.Now().Add(wsWriteWait))
			if err := c.conn.WriteMessage(websocket.PingMessage, nil); err != nil {
				return
			}
		}
	}
}

func liveTimestamp() string {
	return time.Now().UTC().Format(time.RFC3339Nano)
}

func uniquePositiveNoteIDs(noteIDs []int64) []int64 {
	if len(noteIDs) == 0 {
		return nil
	}
	seen := make(map[int64]struct{}, len(noteIDs))
	out := make([]int64, 0, len(noteIDs))
	for _, noteID := range noteIDs {
		if noteID <= 0 {
			continue
		}
		if _, ok := seen[noteID]; ok {
			continue
		}
		seen[noteID] = struct{}{}
		out = append(out, noteID)
	}
	return out
}
