package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/i5heu/MentisEterna/internal/db"
	"github.com/i5heu/MentisEterna/internal/jobs"
)

type stubTitleGenerator struct {
	title string
	err   error
}

func (g stubTitleGenerator) GenerateTitle(_ string) (string, error) {
	return g.title, g.err
}

func newLiveTestHTTPServer(t *testing.T, s *Server) (*httptest.Server, string) {
	t.Helper()
	// M-5/M-6: bypass device.hello PoP for existing tests that use
	// hardcoded non-fingerprint device ids. PoP-specific tests must opt out.
	if s.liveHub != nil {
		s.liveHub.testDisableDeviceHelloPoP = true
	}
	mux := http.NewServeMux()
	protected := func(h http.HandlerFunc) http.Handler {
		return s.requireAuth(h)
	}
	mux.Handle("/ws", protected(s.handleWebSocket))
	server := httptest.NewServer(s.withSecurityHeaders(s.requireTrustedRequest(mux)))
	t.Cleanup(server.Close)
	s.cfg.TrustedOrigins = map[string]struct{}{normalizeOrigin(server.URL): {}}
	return server, "ws" + server.URL[len("http"):] + "/ws"
}

func dialLiveWebSocket(t *testing.T, wsURL, token, origin string) (*websocket.Conn, *http.Response, error) {
	t.Helper()
	headers := http.Header{}
	if token != "" {
		headers.Add("Cookie", (&http.Cookie{Name: authCookieName, Value: token}).String())
	}
	if origin != "" {
		headers.Set("Origin", origin)
	}
	conn, resp, err := websocket.DefaultDialer.Dial(wsURL, headers)
	return conn, resp, err
}

func readLiveMessage(t *testing.T, conn *websocket.Conn) liveMessage {
	t.Helper()
	if err := conn.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatalf("set read deadline: %v", err)
	}
	var msg liveMessage
	if err := conn.ReadJSON(&msg); err != nil {
		t.Fatalf("read websocket message: %v", err)
	}
	return msg
}

func requireLiveMessageType(t *testing.T, conn *websocket.Conn, want string) liveMessage {
	t.Helper()
	msg := readLiveMessage(t, conn)
	if msg.Type != want {
		t.Fatalf("message type = %q, want %q", msg.Type, want)
	}
	return msg
}

func assertNoteIDsEqual(t *testing.T, got []int64, want ...int64) {
	t.Helper()
	gotCopy := append([]int64(nil), got...)
	wantCopy := append([]int64(nil), want...)
	sort.Slice(gotCopy, func(i, j int) bool { return gotCopy[i] < gotCopy[j] })
	sort.Slice(wantCopy, func(i, j int) bool { return wantCopy[i] < wantCopy[j] })
	if len(gotCopy) != len(wantCopy) {
		t.Fatalf("note_ids length = %d (%v), want %d (%v)", len(gotCopy), gotCopy, len(wantCopy), wantCopy)
	}
	for i := range gotCopy {
		if gotCopy[i] != wantCopy[i] {
			t.Fatalf("note_ids = %v, want %v", gotCopy, wantCopy)
		}
	}
}

func TestWebSocketRequiresAuth(t *testing.T) {
	s := newTestServer(t)
	_, wsURL := newLiveTestHTTPServer(t, s)

	conn, resp, err := dialLiveWebSocket(t, wsURL, "", "")
	if conn != nil {
		_ = conn.Close()
		t.Fatal("expected websocket dial without auth to fail")
	}
	if err == nil {
		t.Fatal("expected websocket dial without auth to fail")
	}
	if resp == nil {
		t.Fatalf("expected HTTP response, got nil (err=%v)", err)
	}
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status = %d, want %d", resp.StatusCode, http.StatusUnauthorized)
	}
}

func TestWebSocketRejectsUntrustedOrigin(t *testing.T) {
	s := newTestServer(t)
	token := createTestSession(t, s)
	_, wsURL := newLiveTestHTTPServer(t, s)

	conn, resp, err := dialLiveWebSocket(t, wsURL, token, "https://evil.example")
	if conn != nil {
		_ = conn.Close()
		t.Fatal("expected websocket dial with untrusted origin to fail")
	}
	if err == nil {
		t.Fatal("expected websocket dial with untrusted origin to fail")
	}
	if resp == nil {
		t.Fatalf("expected HTTP response, got nil (err=%v)", err)
	}
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("status = %d, want %d", resp.StatusCode, http.StatusForbidden)
	}
}

func TestWebSocketSendsReadyAndJobEvents(t *testing.T) {
	s := newTestServer(t)
	if err := s.jobManager.RegisterAdHoc("test", []jobs.CronJob{{
		Name: "live_job",
		Task: func(context.Context, *jobs.RunContext) (string, error) {
			return "ok", nil
		},
	}}); err != nil {
		t.Fatalf("register ad-hoc job: %v", err)
	}
	token := createTestSession(t, s)
	httpServer, wsURL := newLiveTestHTTPServer(t, s)

	conn, _, err := dialLiveWebSocket(t, wsURL, token, httpServer.URL)
	if err != nil {
		t.Fatalf("dial websocket: %v", err)
	}
	defer func() { _ = conn.Close() }()

	requireLiveMessageType(t, conn, liveTypeReady)

	runID, err := s.jobManager.Enqueue("test", "live_job", nil)
	if err != nil {
		t.Fatalf("enqueue job: %v", err)
	}
	msg := requireLiveMessageType(t, conn, liveTypeJobsChange)
	if msg.Job == nil {
		t.Fatal("expected job payload on jobs.changed")
	}
	if msg.Job.Type != "enqueued" || msg.Job.RunID != runID || msg.Job.Status != jobs.StatusPlanned {
		t.Fatalf("unexpected job event: %+v", msg.Job)
	}

	if err := s.jobManager.CancelRun(runID); err != nil {
		t.Fatalf("cancel job: %v", err)
	}
	msg = requireLiveMessageType(t, conn, liveTypeJobsChange)
	if msg.Job == nil {
		t.Fatal("expected job payload on jobs.changed")
	}
	if msg.Job.Type != "cancelled" || msg.Job.RunID != runID || msg.Job.Status != jobs.StatusCancelled {
		t.Fatalf("unexpected cancelled job event: %+v", msg.Job)
	}
}

func TestCreateChildNoteBroadcastsParentAndChildIDs(t *testing.T) {
	s := newTestServer(t)
	parent := helperCreateNote(t, s, "Parent", "", nil)
	token := createTestSession(t, s)
	httpServer, wsURL := newLiveTestHTTPServer(t, s)

	conn, _, err := dialLiveWebSocket(t, wsURL, token, httpServer.URL)
	if err != nil {
		t.Fatalf("dial websocket: %v", err)
	}
	defer func() { _ = conn.Close() }()
	requireLiveMessageType(t, conn, liveTypeReady)

	payload := fmt.Sprintf(`{"title":"Child","body":"hello","parent_id":%d}`, parent.ID)
	req := httptest.NewRequest(http.MethodPost, "/notes", bytes.NewBufferString(payload))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.createNote(w, req)
	if w.Code != http.StatusCreated {
		t.Fatalf("create note: status=%d body=%s", w.Code, w.Body.String())
	}
	var created NoteDetail
	if err := json.NewDecoder(w.Body).Decode(&created); err != nil {
		t.Fatalf("decode created note: %v", err)
	}

	msg := requireLiveMessageType(t, conn, liveTypeNotesChange)
	if msg.Reason != "created" {
		t.Fatalf("reason = %q, want %q", msg.Reason, "created")
	}
	assertNoteIDsEqual(t, msg.NoteIDs, created.ID, parent.ID)
}

func TestUpdateNoteReparentBroadcastsOldAndNewParents(t *testing.T) {
	s := newTestServer(t)
	oldParent := helperCreateNote(t, s, "Old Parent", "", nil)
	newParent := helperCreateNote(t, s, "New Parent", "", nil)
	child := helperCreateNote(t, s, "Child", "body", &oldParent.ID)
	token := createTestSession(t, s)
	httpServer, wsURL := newLiveTestHTTPServer(t, s)

	conn, _, err := dialLiveWebSocket(t, wsURL, token, httpServer.URL)
	if err != nil {
		t.Fatalf("dial websocket: %v", err)
	}
	defer func() { _ = conn.Close() }()
	requireLiveMessageType(t, conn, liveTypeReady)

	payload := fmt.Sprintf(`{"title":"Child","body":"updated","parent_id":%d}`, newParent.ID)
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPut, fmt.Sprintf("/notes/%d", child.ID), bytes.NewBufferString(payload))
	req.Header.Set("Content-Type", "application/json")
	s.updateNote(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("update note: status=%d body=%s", w.Code, w.Body.String())
	}

	msg := requireLiveMessageType(t, conn, liveTypeNotesChange)
	if msg.Reason != "updated" {
		t.Fatalf("reason = %q, want %q", msg.Reason, "updated")
	}
	assertNoteIDsEqual(t, msg.NoteIDs, child.ID, oldParent.ID, newParent.ID)
}

func TestChunkedInlineFinishBroadcastsUploadResolution(t *testing.T) {
	s, _ := newTestServerWithMedia(t)
	s.liveHub = newLiveHub()
	token := createTestSession(t, s)

	createReq := httptest.NewRequest(http.MethodPost, "/notes",
		bytes.NewReader([]byte(`{"title":"live-upload","body":"before ![clip.webm](__upload__:live-token) after"}`)))
	createReq.Header.Set("Authorization", "Bearer "+token)
	createReq.Header.Set("Content-Type", "application/json")
	cw := httptest.NewRecorder()
	s.createNote(cw, createReq)
	if cw.Code != http.StatusCreated {
		t.Fatalf("create note: %d: %s", cw.Code, cw.Body.String())
	}

	var noteID int64
	if err := s.db.QueryRow(`SELECT id FROM notes WHERE title = 'live-upload'`).Scan(&noteID); err != nil {
		t.Fatalf("find note: %v", err)
	}

	httpServer, wsURL := newLiveTestHTTPServer(t, s)
	conn, _, err := dialLiveWebSocket(t, wsURL, token, httpServer.URL)
	if err != nil {
		t.Fatalf("dial websocket: %v", err)
	}
	defer func() { _ = conn.Close() }()
	requireLiveMessageType(t, conn, liveTypeReady)

	startBody := `{"filename":"clip.webm","mime_type":"video/webm","total_size":12,"chunk_size":1048576,"total_chunks":1,"inline":true,"placeholder_token":"live-token"}`
	startReq := httptest.NewRequest(http.MethodPost,
		fmt.Sprintf("/notes/%d/chunked/start", noteID),
		bytes.NewReader([]byte(startBody)))
	startReq.Header.Set("Authorization", "Bearer "+token)
	startReq.Header.Set("Content-Type", "application/json")
	sw := httptest.NewRecorder()
	s.handleChunkedStart(sw, startReq, noteID)
	if sw.Code != http.StatusOK {
		t.Fatalf("start session: %d: %s", sw.Code, sw.Body.String())
	}

	var startResp struct {
		UploadID string `json:"upload_id"`
	}
	if err := json.Unmarshal(sw.Body.Bytes(), &startResp); err != nil {
		t.Fatalf("decode start response: %v", err)
	}

	chunkData := []byte("live upload!")
	var chunkBuf bytes.Buffer
	mw := multipart.NewWriter(&chunkBuf)
	part, _ := mw.CreateFormFile("chunk", "chunk")
	_, _ = part.Write(chunkData)
	_ = mw.Close()

	chunkReq := httptest.NewRequest(http.MethodPost,
		fmt.Sprintf("/notes/%d/chunked/%s/chunk?index=0", noteID, startResp.UploadID),
		&chunkBuf)
	chunkReq.Header.Set("Authorization", "Bearer "+token)
	chunkReq.Header.Set("Content-Type", mw.FormDataContentType())
	chunkW := httptest.NewRecorder()
	s.handleChunkedChunk(chunkW, chunkReq, noteID, startResp.UploadID)
	if chunkW.Code != http.StatusOK {
		t.Fatalf("upload chunk: %d: %s", chunkW.Code, chunkW.Body.String())
	}

	finishReq := httptest.NewRequest(http.MethodPost,
		fmt.Sprintf("/notes/%d/chunked/%s/finish", noteID, startResp.UploadID), nil)
	finishReq.Header.Set("Authorization", "Bearer "+token)
	finishW := httptest.NewRecorder()
	s.handleChunkedFinish(finishW, finishReq, noteID, startResp.UploadID)
	if finishW.Code != http.StatusCreated {
		t.Fatalf("finish upload: %d: %s", finishW.Code, finishW.Body.String())
	}

	msg := requireLiveMessageType(t, conn, liveTypeNotesChange)
	if msg.Reason != liveReasonInlineUploadResolved {
		t.Fatalf("reason = %q, want %q", msg.Reason, liveReasonInlineUploadResolved)
	}
	assertNoteIDsEqual(t, msg.NoteIDs, noteID)
	if msg.UploadResolution == nil {
		t.Fatal("expected upload_resolution payload")
	}
	if msg.UploadResolution.NoteID != noteID {
		t.Fatalf("upload_resolution.note_id = %d, want %d", msg.UploadResolution.NoteID, noteID)
	}
	if msg.UploadResolution.PlaceholderToken != "live-token" {
		t.Fatalf("placeholder_token = %q, want %q", msg.UploadResolution.PlaceholderToken, "live-token")
	}
	if !strings.Contains(msg.UploadResolution.Markdown, "/file/") {
		t.Fatalf("markdown should contain /file/ URL, got %q", msg.UploadResolution.Markdown)
	}
	if msg.UploadResolution.File == nil || msg.UploadResolution.File.ID <= 0 {
		t.Fatalf("upload_resolution.file = %#v, want populated file payload", msg.UploadResolution.File)
	}
}

func TestDeleteNoteBroadcastsParentAndDetachedChildren(t *testing.T) {
	s := newTestServer(t)
	root := helperCreateNote(t, s, "Root", "", nil)
	parent := helperCreateNote(t, s, "Parent", "", &root.ID)
	child := helperCreateNote(t, s, "Child", "", &parent.ID)
	token := createTestSession(t, s)
	httpServer, wsURL := newLiveTestHTTPServer(t, s)

	conn, _, err := dialLiveWebSocket(t, wsURL, token, httpServer.URL)
	if err != nil {
		t.Fatalf("dial websocket: %v", err)
	}
	defer func() { _ = conn.Close() }()
	requireLiveMessageType(t, conn, liveTypeReady)

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodDelete, fmt.Sprintf("/notes/%d", parent.ID), nil)
	s.deleteNote(w, req)
	if w.Code != http.StatusNoContent {
		t.Fatalf("delete note: status=%d body=%s", w.Code, w.Body.String())
	}

	msg := requireLiveMessageType(t, conn, liveTypeNotesChange)
	if msg.Reason != "deleted" {
		t.Fatalf("reason = %q, want %q", msg.Reason, "deleted")
	}
	assertNoteIDsEqual(t, msg.NoteIDs, parent.ID, root.ID, child.ID)
}

func TestActionRelatedNoteIDsIncludesEmbeddedIDs(t *testing.T) {
	result := map[string]any{
		"task_note_id":     float64(7),
		"created_note_ids": []any{float64(11), float64(12), float64(-1)},
		"nested": map[string]any{
			"primary_note_id": float64(19),
		},
	}
	got := actionRelatedNoteIDs(3, result)
	assertNoteIDsEqual(t, got, 3, 7, 11, 12, 19)
}

func TestGenerateTitleTaskBroadcastsNoteChange(t *testing.T) {
	d, err := db.OpenInMemory()
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer func() { _ = d.Close() }()
	s := New(d, ":0", nil, stubTitleGenerator{title: "Generated Title"}, nil, nil, nil, nil)
	note := helperCreateNote(t, s, "Untitled", "body", nil)
	token := createTestSession(t, s)
	httpServer, wsURL := newLiveTestHTTPServer(t, s)

	conn, _, err := dialLiveWebSocket(t, wsURL, token, httpServer.URL)
	if err != nil {
		t.Fatalf("dial websocket: %v", err)
	}
	defer func() { _ = conn.Close() }()
	requireLiveMessageType(t, conn, liveTypeReady)

	payload, _ := json.Marshal(map[string]any{"note_id": note.ID, "body": "body"})
	if _, err := s.generateTitleTask(context.Background(), &jobs.RunContext{DB: s.db.DB, Payload: payload}); err != nil {
		t.Fatalf("generateTitleTask: %v", err)
	}

	msg := requireLiveMessageType(t, conn, liveTypeNotesChange)
	if msg.Reason != "title_generated" {
		t.Fatalf("reason = %q, want %q", msg.Reason, "title_generated")
	}
	assertNoteIDsEqual(t, msg.NoteIDs, note.ID)
}

func TestWebSocketAppPingPong(t *testing.T) {
	t.Parallel()

	s := newTestServer(t)
	token := createTestSession(t, s)
	httpServer, wsURL := newLiveTestHTTPServer(t, s)

	conn, _, err := dialLiveWebSocket(t, wsURL, token, httpServer.URL)
	if err != nil {
		t.Fatalf("dial websocket: %v", err)
	}
	defer func() { _ = conn.Close() }()

	requireLiveMessageType(t, conn, liveTypeReady)

	// Send application-level ping.
	beforeSend := time.Now()
	clientSentAt := 123.456
	if err := conn.WriteJSON(map[string]any{"type": "ping", "client_sent_at_ms": clientSentAt}); err != nil {
		t.Fatalf("write ping: %v", err)
	}

	// Expect a pong response.
	msg := requireLiveMessageType(t, conn, "pong")
	rtt := time.Since(beforeSend)
	if rtt > 2*time.Second {
		t.Errorf("pong RTT too high: %v", rtt)
	}
	if msg.Timestamp == "" {
		t.Error("pong message has empty timestamp")
	}
	if _, err := time.Parse(time.RFC3339Nano, msg.Timestamp); err != nil {
		t.Errorf("pong timestamp %q is not valid RFC3339Nano: %v", msg.Timestamp, err)
	}
	if msg.ClientSentAtMS == nil || *msg.ClientSentAtMS != clientSentAt {
		t.Fatalf("client_sent_at_ms = %v, want %v", msg.ClientSentAtMS, clientSentAt)
	}
	if msg.ServerReceivedAtUS == 0 {
		t.Error("pong missing server_received_at_us")
	}
	if msg.ServerSentAtUS == 0 {
		t.Error("pong missing server_sent_at_us")
	}
	if msg.ServerSentAtUS < msg.ServerReceivedAtUS {
		t.Errorf("server_sent_at_us %d before server_received_at_us %d", msg.ServerSentAtUS, msg.ServerReceivedAtUS)
	}

	// Verify the connection is still healthy by sending another ping and
	// checking the channel is not closed.
	if err := conn.WriteJSON(map[string]any{"type": "ping", "client_sent_at_ms": 789.012}); err != nil {
		t.Fatalf("write second ping: %v", err)
	}
	msg2 := requireLiveMessageType(t, conn, "pong")
	if msg2.Timestamp == "" {
		t.Error("second pong message has empty timestamp")
	}
	if msg2.ClientSentAtMS == nil || *msg2.ClientSentAtMS != 789.012 {
		t.Fatalf("second client_sent_at_ms = %v, want %v", msg2.ClientSentAtMS, 789.012)
	}
}
