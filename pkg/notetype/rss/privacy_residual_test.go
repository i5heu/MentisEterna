package rss

import (
	"strings"
	"testing"

	"github.com/i5heu/MentisEterna/internal/config"
	"github.com/i5heu/MentisEterna/internal/llm"
	"github.com/i5heu/MentisEterna/pkg/notetype"
	"github.com/i5heu/MentisEterna/pkg/notetype/plugintest"
)

// Regression tests for the RSS classify/summarize privacy hardening:
// resolution goes through ResolveChatForNotes (endpoint-based guard, fail
// closed on errors), and the seams never fall back to a REMOTE config
// client when resolution fails or is refused.

// setRemoteConfig points the config.toml LLM base URL at a remote hosted
// provider for the test's duration.
func setRemoteConfig(t *testing.T) {
	t.Helper()
	config.Reset()
	t.Cleanup(config.Reset)
	config.Get().LLM.BaseURL = "https://api.example.com/v1"
}

// On resolver failure with a REMOTE config.toml endpoint, newClassifier must
// fail closed instead of falling back to that remote client (the old
// fail-open behavior): no remote call can happen.
func TestNewClassifierFailsClosedOnResolverErrorWithRemoteConfig(t *testing.T) {
	setRemoteConfig(t)
	bare := covrssBareDB(t) // no notes table → resolution errors

	cls := newClassifier(bare, 0, 0)
	if _, ok := cls.(llmClassifier); ok {
		t.Fatalf("resolver error + remote config must not yield an llmClassifier, got %T", cls)
	}
	fc, ok := cls.(failClosedClassifier)
	if !ok {
		t.Fatalf("classifier type = %T, want failClosedClassifier", cls)
	}
	if _, err := fc.Classify("sys", "user"); err == nil {
		t.Fatal("fail-closed classifier must return the resolution error")
	}
}

// A remote config.toml client with a high_private prompt note is refused:
// the classifier fails closed. With a public prompt note the same remote
// client is used unchanged (the guard concerns private content only).
func TestNewClassifierRemoteConfigPrivatePromptNote(t *testing.T) {
	setRemoteConfig(t)
	p := notetype.Registry[PluginID].(*Plugin)
	d := plugintest.DB(t, p)
	reader := createTestNote(t, d, "Reader", PluginID, 0)
	prompt := createTestNote(t, d, "Prompt", "rss_prompt", reader)
	if _, err := d.Exec(`UPDATE notes SET high_private = 1 WHERE id = ?`, prompt); err != nil {
		t.Fatalf("flag prompt: %v", err)
	}

	cls := newClassifier(d.DB, reader, prompt)
	if _, ok := cls.(failClosedClassifier); !ok {
		t.Fatalf("remote config + private prompt note must fail closed, got %T", cls)
	}

	// Public prompt note: the remote config client is used (no private
	// content involved).
	if _, err := d.Exec(`UPDATE notes SET high_private = 0 WHERE id = ?`, prompt); err != nil {
		t.Fatalf("unflag prompt: %v", err)
	}
	cls = newClassifier(d.DB, reader, prompt)
	ll, ok := cls.(llmClassifier)
	if !ok {
		t.Fatalf("public prompt note must keep the config resolution, got %T", cls)
	}
	if !llm.ClientEndpointIsRemote(ll.client) {
		t.Fatal("test setup: config client must be remote")
	}
}

// The classify drain skips (items stay pending) when the classifier fails
// closed, instead of error-stamping the backlog or calling a remote endpoint.
func TestClassifyPendingItemsSkipsWhenClassifierFailsClosed(t *testing.T) {
	setRemoteConfig(t)
	_, d, noteID := covrssNewReader(t, "")
	if _, err := d.Exec(`INSERT INTO ct_rss_feeds (note_id, url, name, enabled) VALUES (?, 'https://a.example/rss', 'A', 1)`, noteID); err != nil {
		t.Fatalf("insert feed: %v", err)
	}
	feedID := covrssFeedID(t, d, noteID)
	itemID := covrssInsertItem(t, d, feedID, "key-1", "Article", "article content")
	if _, err := d.Exec(`UPDATE notes SET high_private = 1 WHERE id = ?`, noteID); err != nil {
		t.Fatalf("flag reader: %v", err)
	}

	if n := classifyPendingItems(d.DB, noteID, Config{AutoClassify: true}); n != 0 {
		t.Fatalf("processed = %d, want 0 when the classifier fails closed", n)
	}
	var status string
	if err := d.QueryRow(`SELECT classify_status FROM ct_rss_items WHERE id = ?`, itemID).Scan(&status); err != nil {
		t.Fatalf("load item: %v", err)
	}
	if status != "pending" {
		t.Fatalf("item status = %q, want pending (skip must not error-stamp the backlog)", status)
	}
}

// The summarizer resolves through the privacy guard with the reader note id:
// a high_private reader downgrades a remote note-binding to the local LLM,
// keeps public readers on the binding, and fails closed when no local
// endpoint exists.
func TestNewSummarizerGuardsHighPrivateReader(t *testing.T) {
	config.Reset()
	t.Cleanup(config.Reset)
	p := notetype.Registry[PluginID].(*Plugin)
	d := plugintest.DB(t, p)
	if err := notetype.Registry["llm_inferencer"].InitSchema(d.DB); err != nil {
		t.Fatalf("llm_inferencer schema: %v", err)
	}
	reader := createTestNote(t, d, "Reader", PluginID, 0)
	inferencer := createTestNote(t, d, "Inferencer", "llm_inferencer", 0)
	saveInferencerCfg(t, d, inferencer, `{
		"provider": "compatible",
		"base_url": "https://llm.example.com/v1",
		"api_key": "sk-x",
		"default_tier": "small",
		"tiers": {"small": {"model": "prov/small"}},
		"usages": {"rss_summarize": {"tier": "small"}}
	}`)

	// Public reader: the remote binding wins.
	sum := newSummarizer(d.DB, reader)
	ll, ok := sum.(llmSummarizer)
	if !ok {
		t.Fatalf("public reader must keep the binding, got %T", sum)
	}
	if ll.client.Model != "prov/small" || ll.client.BaseURL != "https://llm.example.com/v1" {
		t.Fatalf("public reader resolution = %q %q, want the note binding", ll.client.BaseURL, ll.client.Model)
	}

	// High_private reader: downgraded to the local config client.
	if _, err := d.Exec(`UPDATE notes SET high_private = 1 WHERE id = ?`, reader); err != nil {
		t.Fatalf("flag reader: %v", err)
	}
	sum = newSummarizer(d.DB, reader)
	ll, ok = sum.(llmSummarizer)
	if !ok {
		t.Fatalf("private reader must downgrade to the local LLM, got %T", sum)
	}
	if ll.client.Model != llm.FeatureModel("rss_summarize") || ll.client.Source != llm.ChatSourceConfig {
		t.Fatalf("downgraded summarizer = %q source %q, want the local config client", ll.client.Model, ll.client.Source)
	}
	if llm.ClientEndpointIsRemote(ll.client) {
		t.Fatal("downgraded summarizer must be local")
	}
}

// With a remote config.toml endpoint and no local fallback, a high_private
// reader's summarization fails closed (no remote call).
func TestNewSummarizerFailsClosedWithoutLocalEndpoint(t *testing.T) {
	setRemoteConfig(t)
	_, d, noteID := covrssNewReader(t, "")
	if _, err := d.Exec(`UPDATE notes SET high_private = 1 WHERE id = ?`, noteID); err != nil {
		t.Fatalf("flag reader: %v", err)
	}

	sum := newSummarizer(d.DB, noteID)
	fc, ok := sum.(failClosedSummarizer)
	if !ok {
		t.Fatalf("summarizer type = %T, want failClosedSummarizer", sum)
	}
	if _, err := fc.Summarize("sys", "user"); err == nil {
		t.Fatal("fail-closed summarizer must return the resolution error")
	}
}

// The batch summarize submit seam never submits a high_private reader's
// articles to the remote batch API: the guarded resolution downgrades to the
// local LLM (never batch-eligible), so the seam returns nil.
func TestNewBatchSummarizeClientSkipsHighPrivateReader(t *testing.T) {
	config.Reset()
	t.Cleanup(config.Reset)
	p := notetype.Registry[PluginID].(*Plugin)
	d := plugintest.DB(t, p)
	if err := notetype.Registry["llm_inferencer"].InitSchema(d.DB); err != nil {
		t.Fatalf("llm_inferencer schema: %v", err)
	}
	reader := createTestNote(t, d, "Reader", PluginID, 0)
	inferencer := createTestNote(t, d, "Inferencer", "llm_inferencer", 0)
	saveInferencerCfg(t, d, inferencer, `{
		"provider": "mistral",
		"api_key": "sk-mistral",
		"default_tier": "small",
		"tiers": {"small": {"model": "mistral-small-latest"}},
		"usages": {"rss_summarize": {"tier": "small"}}
	}`)

	if bc := newBatchSummarizeClient(d.DB, reader); bc == nil {
		t.Fatal("public reader: batch summarize client must be built")
	}
	if _, err := d.Exec(`UPDATE notes SET high_private = 1 WHERE id = ?`, reader); err != nil {
		t.Fatalf("flag reader: %v", err)
	}
	if bc := newBatchSummarizeClient(d.DB, reader); bc != nil {
		t.Fatal("high_private reader must not be submitted to the remote batch API")
	}
}

// The summarize drain skips when the summarizer fails closed.
func TestSummarizePendingItemsSkipsWhenSummarizerFailsClosed(t *testing.T) {
	setRemoteConfig(t)
	_, d, noteID := covrssNewReader(t, "")
	if _, err := d.Exec(`INSERT INTO ct_rss_feeds (note_id, url, name, enabled) VALUES (?, 'https://a.example/rss', 'A', 1)`, noteID); err != nil {
		t.Fatalf("insert feed: %v", err)
	}
	feedID := covrssFeedID(t, d, noteID)
	itemID := covrssInsertItem(t, d, feedID, "key-1", "Article", "article content")
	// Summarize-eligible: pending summary, finished classification above the
	// default gate.
	if _, err := d.Exec(`UPDATE ct_rss_items SET summary_status = 'pending', classify_status = 'done', evaluated = 1, points = 100 WHERE id = ?`, itemID); err != nil {
		t.Fatalf("prepare item: %v", err)
	}
	if _, err := d.Exec(`UPDATE notes SET high_private = 1 WHERE id = ?`, noteID); err != nil {
		t.Fatalf("flag reader: %v", err)
	}

	if n := summarizePendingItems(d.DB, noteID, Config{AutoClassify: true}); n != 0 {
		t.Fatalf("processed = %d, want 0 when the summarizer fails closed", n)
	}
	var status string
	if err := d.QueryRow(`SELECT summary_status FROM ct_rss_items WHERE id = ?`, itemID).Scan(&status); err != nil {
		t.Fatalf("load item: %v", err)
	}
	if status != "pending" {
		t.Fatalf("item summary_status = %q, want pending", status)
	}
}

// Sanity: the fail-closed error surfaces the resolution failure text.
func TestFailClosedSeamsCarryResolutionError(t *testing.T) {
	setRemoteConfig(t)
	bare := covrssBareDB(t)
	cls := newClassifier(bare, 0, 0)
	fc, ok := cls.(failClosedClassifier)
	if !ok {
		t.Fatalf("classifier type = %T, want failClosedClassifier", cls)
	}
	_, err := fc.Classify("sys", "user")
	if err == nil || !strings.Contains(err.Error(), "rss") && !strings.Contains(err.Error(), "llm_inferencer") && !strings.Contains(err.Error(), "notes") {
		t.Fatalf("error = %v, want the resolution failure", err)
	}
}
