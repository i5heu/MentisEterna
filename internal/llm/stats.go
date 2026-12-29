package llm

// Routing sources of a model call (ChatClient.Source / JevClient.Source /
// CallStats.Source). A call is REMOTE when an llm_inferencer note bound its
// usage to a remote provider; "local" and "config" both land on the app's
// config.toml feature/tier system (the local LLM) — "local" is the explicit
// {local: true} pin, "config" the plain fallback. "jev" is the note's jev
// block (the Jev decision model, a remote hosted API).
const (
	ChatSourceNote   = "note"   // llm_inferencer binding → remote provider
	ChatSourceLocal  = "local"  // explicit {local: true} pin → config.toml
	ChatSourceConfig = "config" // config.toml feature/tier fallback
	ChatSourceJev    = "jev"    // llm_inferencer jev block → Jev decision model
)

// CallStats describes one chat completion call — successful or failed —
// for the app's LLM statistics (surfaced in the llm_inferencer note's
// view). Token counts are exactly what the backend reported in the
// OpenAI-compatible response `usage` block; backends that omit it leave
// them zero (calls are still counted).
type CallStats struct {
	Usage    string // app usage id ("rss_classify", "title", ...) — "" = untagged client
	Source   string // ChatSource* ("note" = remote, "local"/"config" = config.toml system)
	Provider string // provider of the binding note ("openrouter", "mistral", ...) — "" for local routing
	BaseURL  string
	Model    string
	// OK is false when the call failed (network, HTTP, or decode error);
	// Error carries the error text then, and token counts are zero.
	OK    bool
	Error string
	// Tokens as reported by the backend (0 when absent or the call failed).
	PromptTokens     int
	CompletionTokens int
	TotalTokens      int
	// DurationMS covers the whole exchange (request + response decode).
	DurationMS int64
}

// CallStatsRecorder receives one completed chat call. Recorders are owned by
// clients rather than installed process-wide, so independent servers and
// tests cannot overwrite each other's telemetry. Implementations must be
// safe for concurrent use, must not block, and must swallow their own errors:
// statistics are best-effort and never break an LLM call.
type CallStatsRecorder func(CallStats)

// CallStatsRecorderSetter is implemented by clients that accept an owned
// call-statistics recorder.
type CallStatsRecorderSetter interface {
	SetCallStatsRecorder(CallStatsRecorder)
}

// Record delivers one call to the recorder. A nil recorder is a no-op and a
// panicking recorder is recovered: telemetry must never take a call down.
func (r CallStatsRecorder) Record(stats CallStats) {
	if r == nil {
		return
	}
	defer func() { _ = recover() }()
	r(stats)
}

// callStatsEmitter is embedded by each client that reports chat statistics.
type callStatsEmitter struct {
	recorder CallStatsRecorder
}

func (e *callStatsEmitter) SetCallStatsRecorder(recorder CallStatsRecorder) {
	e.recorder = recorder
}

func (e *callStatsEmitter) emitCallStats(stats CallStats) {
	e.recorder.Record(stats)
}
