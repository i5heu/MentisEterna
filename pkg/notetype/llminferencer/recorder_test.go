package llminferencer

import (
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/i5heu/MentisEterna/internal/llm"
)

func recorderTestServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":3,"completion_tokens":2,"total_tokens":5}}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestResolveChatAttachesDBCallStatsRecorder(t *testing.T) {
	allowPrivateLLMHosts(t)
	srv := recorderTestServer(t)
	db := testDB(t)
	noteID := createNote(t, db, "Inferencer", PluginID, 0)
	payload := fmt.Sprintf(`{"provider":"compatible","base_url":%q,"usages":{"chat":{"model":"test-model"}}}`, srv.URL)
	saveCfg(t, db, noteID, payload)

	client, res, err := ResolveChat(db, "chat")
	if err != nil {
		t.Fatalf("ResolveChat: %v", err)
	}
	if res.Source != SourceNote {
		t.Fatalf("source = %q, want note", res.Source)
	}
	if _, err := client.Complete([]llm.ChatMessage{{Role: "user", Content: "ping"}}); err != nil {
		t.Fatalf("Complete: %v", err)
	}
	assertRecorderRow(t, db, SourceNote, "test-model")
}

func TestNewConfigChatClientAttachesDBCallStatsRecorder(t *testing.T) {
	srv := recorderTestServer(t)
	db := testDB(t)
	client := NewConfigChatClient(db, "chat")
	if client == nil {
		t.Fatal("NewConfigChatClient returned nil")
	}
	// BaseURL is read at request time; replacing it keeps this test independent
	// of the process-global config while retaining the config-client transport.
	client.BaseURL = srv.URL
	if _, err := client.Complete([]llm.ChatMessage{{Role: "user", Content: "ping"}}); err != nil {
		t.Fatalf("Complete: %v", err)
	}
	assertRecorderRow(t, db, SourceConfig, client.Model)
}

func assertRecorderRow(t *testing.T, db *sql.DB, wantSource, wantModel string) {
	t.Helper()
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM ct_llm_inferencer_stats`).Scan(&count); err != nil {
		t.Fatalf("count recorded calls: %v", err)
	}
	if count != 1 {
		t.Fatalf("recorded calls = %d, want exactly one", count)
	}
	var usage, source, model string
	var prompt, completion, total int
	if err := db.QueryRow(`SELECT usage, source, model, prompt_tokens, completion_tokens, total_tokens FROM ct_llm_inferencer_stats`).Scan(&usage, &source, &model, &prompt, &completion, &total); err != nil {
		t.Fatalf("read recorded call: %v", err)
	}
	if usage != "chat" || source != wantSource || model != wantModel || prompt != 3 || completion != 2 || total != 5 {
		t.Fatalf("recorded call = (%q, %q, %q, %d, %d, %d), want chat/%s/%s/3/2/5", usage, source, model, prompt, completion, total, wantSource, wantModel)
	}
}
