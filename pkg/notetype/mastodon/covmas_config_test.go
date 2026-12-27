package mastodon

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// TestCovmasLoadConfigDefaults pins the no-row read path: a note without a
// config row loads the canonical default payload (which itself validates),
// and defaultConfigJSON never fails.
func TestCovmasLoadConfigDefaults(t *testing.T) {
	d := newTestDB(t)
	noteID := createNote(t, d, "Masto")
	p := &Plugin{}

	raw, err := p.LoadConfig(context.Background(), d, 0, noteID)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	var cfg Config
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if cfg.Instance != "" || cfg.PollMinutes != 15 || cfg.AccessTokenSet {
		t.Errorf("defaults = %+v, want empty instance, poll 15, no token", cfg)
	}
	// The default payload must round-trip through validation (the harness
	// and the UI re-save exactly this shape).
	if err := p.ValidateConfig(raw); err != nil {
		t.Errorf("default payload must validate: %v", err)
	}
	if string(defaultConfigJSON()) == "" {
		t.Error("defaultConfigJSON must not be empty")
	}

	// A closed database surfaces the load error (no silent defaults).
	closed := newTestDB(t)
	if err := closed.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	if _, err := p.LoadConfig(context.Background(), closed, 0, noteID); err == nil {
		t.Error("LoadConfig on a closed database must error")
	}
}

// TestCovmasSaveConfigEdges pins the write path's uncovered branches:
// malformed JSON and invalid configs fail before writing, an empty payload
// writes the defaults, poll_minutes 0 becomes the 15-minute default, and
// the instance is stored normalized.
func TestCovmasSaveConfigEdges(t *testing.T) {
	d := newTestDB(t)
	noteID := createNote(t, d, "Masto")
	p := &Plugin{}

	// Malformed JSON fails.
	tx, err := d.Begin()
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	if err := p.SaveConfig(context.Background(), tx, 0, noteID, json.RawMessage(`{oops`)); err == nil {
		t.Error("malformed JSON must fail SaveConfig")
	}
	_ = tx.Rollback()

	// An invalid config (bad instance) fails.
	tx, _ = d.Begin()
	if err := p.SaveConfig(context.Background(), tx, 0, noteID, json.RawMessage(`{"instance":"ftp://x"}`)); err == nil {
		t.Error("invalid config must fail SaveConfig")
	}
	_ = tx.Rollback()

	// Empty payload writes the defaults.
	tx, _ = d.Begin()
	if err := p.SaveConfig(context.Background(), tx, 0, noteID, nil); err != nil {
		t.Fatalf("empty SaveConfig: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit: %v", err)
	}
	row, ok, err := loadConfigRow(d, noteID)
	if err != nil || !ok {
		t.Fatalf("loadConfigRow: %v ok=%v", err, ok)
	}
	if row.Instance != "" || row.PollMinutes != 15 {
		t.Errorf("defaults row = %+v", row)
	}

	// poll_minutes 0 in the payload becomes the default; the instance is
	// stored normalized (no trailing slash).
	saveConfig(t, d, noteID, `{"instance":"https://mastodon.social/","poll_minutes":0}`)
	row, _, err = loadConfigRow(d, noteID)
	if err != nil {
		t.Fatalf("loadConfigRow: %v", err)
	}
	if row.Instance != "https://mastodon.social" {
		t.Errorf("instance = %q, want normalized", row.Instance)
	}
	if row.PollMinutes != 15 {
		t.Errorf("poll_minutes = %d, want the 15 default for 0", row.PollMinutes)
	}
}

// TestCovmasValidateConfigBoundaries pins the numeric and length boundaries:
// poll_minutes 5/720 are the inclusive limits, and the instance /
// client_website length caps reject over-long input.
func TestCovmasValidateConfigBoundaries(t *testing.T) {
	p := &Plugin{}
	cases := map[string]struct {
		payload string
		wantErr bool
	}{
		// The inclusive poll boundaries.
		"poll min boundary": {payload: `{"poll_minutes":5}`, wantErr: false},
		"poll max boundary": {payload: `{"poll_minutes":720}`, wantErr: false},
		"poll below min":    {payload: `{"poll_minutes":4}`, wantErr: true},
		"poll above max":    {payload: `{"poll_minutes":721}`, wantErr: true},
		// The instance length cap (300): 8 (https://) + 284 + 8 (.example).
		"instance at cap":   {payload: `{"instance":"https://` + strings.Repeat("a", 284) + `.example"}`, wantErr: false},
		"instance over cap": {payload: `{"instance":"https://` + strings.Repeat("a", 285) + `.example"}`, wantErr: true},
		// The client_website length cap (2048 runes).
		"website over cap": {payload: `{"client_website":"https://example.org/` + strings.Repeat("a", 2100) + `"}`, wantErr: true},
		// Control characters in the website are rejected (the link is
		// rendered on the instance).
		"website control char": {payload: `{"client_website":"https://example.org/\u0001"}`, wantErr: true},
	}
	for name, tc := range cases {
		tc := tc
		t.Run(name, func(t *testing.T) {
			err := p.ValidateConfig(json.RawMessage(tc.payload))
			if (err != nil) != tc.wantErr {
				t.Fatalf("ValidateConfig error = %v, wantErr %v", err, tc.wantErr)
			}
		})
	}
}

// TestCovmasNormalizeInstanceTable pins the instance canonicalization
// directly: scheme+host only, no path, http(s) only, surrounding whitespace
// tolerated.
func TestCovmasNormalizeInstanceTable(t *testing.T) {
	cases := map[string]struct {
		in      string
		want    string
		wantErr bool
	}{
		"empty":             {in: "", want: ""},
		"whitespace empty":  {in: "   ", want: ""},
		"plain":             {in: "https://mastodon.social", want: "https://mastodon.social"},
		"trailing slash":    {in: "https://mastodon.social/", want: "https://mastodon.social"},
		"surrounding space": {in: "  https://mastodon.social  ", want: "https://mastodon.social"},
		"with port":         {in: "http://192.168.1.5:8080", want: "http://192.168.1.5:8080"},
		"root path ok":      {in: "https://mastodon.social///", want: "https://mastodon.social"},
		"path refused":      {in: "https://mastodon.social/web", wantErr: true},
		"ftp refused":       {in: "ftp://mastodon.social", wantErr: true},
		"no scheme":         {in: "mastodon.social", wantErr: true},
		"no host":           {in: "https://", wantErr: true},
		"unparseable":       {in: "://bad", wantErr: true},
	}
	for name, tc := range cases {
		tc := tc
		t.Run(name, func(t *testing.T) {
			got, err := normalizeInstance(tc.in)
			if (err != nil) != tc.wantErr {
				t.Fatalf("normalizeInstance(%q) error = %v, wantErr %v", tc.in, err, tc.wantErr)
			}
			if got != tc.want {
				t.Errorf("normalizeInstance(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

// TestCovmasLoadConfigRowEdges pins the row loader: a missing row reports
// ok=false, and a legacy poll_minutes <= 0 reads as the 15-minute default.
func TestCovmasLoadConfigRowEdges(t *testing.T) {
	d := newTestDB(t)

	if _, ok, err := loadConfigRow(d, 424242); err != nil || ok {
		t.Fatalf("missing row = (ok=%v, err=%v), want (false, nil)", ok, err)
	}

	noteID := createNote(t, d, "Masto")
	if _, err := d.Exec(`INSERT INTO ct_mastodon_config (note_id, instance, access_token, poll_minutes) VALUES (?, 'https://x.example', 'tok', 0)`, noteID); err != nil {
		t.Fatalf("plant row: %v", err)
	}
	row, ok, err := loadConfigRow(d, noteID)
	if err != nil || !ok {
		t.Fatalf("loadConfigRow: %v ok=%v", err, ok)
	}
	if row.PollMinutes != 15 {
		t.Errorf("poll_minutes = %d, want the 15 default for legacy 0", row.PollMinutes)
	}

	// A closed database surfaces the scan error.
	closed := newTestDB(t)
	if err := closed.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	if _, _, err := loadConfigRow(closed, noteID); err == nil {
		t.Error("loadConfigRow on a closed database must error")
	}
}

// TestCovmasInitSchemaErrorPaths pins that schema failures propagate: a
// closed database fails the CREATE, the column check, and the pragma read.
func TestCovmasInitSchemaErrorPaths(t *testing.T) {
	closed := newTestDB(t)
	if err := closed.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	if err := (&Plugin{}).InitSchema(closed); err == nil {
		t.Error("InitSchema on a closed database must error")
	}
	if err := ensureConfigColumns(closed); err == nil {
		t.Error("ensureConfigColumns on a closed database must error")
	}
	if _, err := tableHasColumn(closed, "ct_mastodon_config", "client_name"); err == nil {
		t.Error("tableHasColumn on a closed database must error")
	}
}

// TestCovmasValidVisibility pins the visibility whitelist exactly: the four
// Mastodon visibilities pass, everything else (including case variants and
// empty) fails.
func TestCovmasValidVisibility(t *testing.T) {
	cases := map[string]bool{
		"public":   true,
		"unlisted": true,
		"private":  true,
		"direct":   true,
		"":         false,
		"friends":  false,
		"PUBLIC":   false, // case-sensitive: the API enum is lowercase
		" public":  false,
	}
	for v, want := range cases {
		if got := validVisibility(v); got != want {
			t.Errorf("validVisibility(%q) = %v, want %v", v, got, want)
		}
	}
}
