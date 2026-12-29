package llm

import "testing"

func TestCallStatsRecordersAreClientOwned(t *testing.T) {
	fastRetries(t)
	srv := newChatServer(t, 200, chatReply("ok", ""))
	first := NewChatClient(srv.URL, "first")
	second := NewChatClient(srv.URL, "second")
	firstCalls := 0
	secondCalls := 0
	first.SetCallStatsRecorder(CallStatsRecorder(func(CallStats) { firstCalls++ }))
	second.SetCallStatsRecorder(CallStatsRecorder(func(CallStats) { secondCalls++ }))

	if _, err := first.Complete([]ChatMessage{{Role: "user", Content: "x"}}); err != nil {
		t.Fatalf("first Complete: %v", err)
	}
	if firstCalls != 1 || secondCalls != 0 {
		t.Fatalf("after first call: first=%d second=%d, want 1/0", firstCalls, secondCalls)
	}
	if _, err := second.Complete([]ChatMessage{{Role: "user", Content: "x"}}); err != nil {
		t.Fatalf("second Complete: %v", err)
	}
	if firstCalls != 1 || secondCalls != 1 {
		t.Fatalf("after second call: first=%d second=%d, want 1/1", firstCalls, secondCalls)
	}
}

func TestBatchClientInheritsCallStatsRecorder(t *testing.T) {
	chat := NewChatClient("https://provider.invalid", "model")
	var recorded []CallStats
	chat.SetCallStatsRecorder(CallStatsRecorder(func(stats CallStats) {
		recorded = append(recorded, stats)
	}))
	batch := NewBatchClientFromChat(chat)
	batch.emitCallStats(CallStats{OK: true, Usage: "rss_classify"})
	if len(recorded) != 1 || !recorded[0].OK || recorded[0].Usage != "rss_classify" {
		t.Fatalf("inherited recorder received %+v, want one call", recorded)
	}
}
