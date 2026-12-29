package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/i5heu/MentisEterna/internal/db"
	"github.com/i5heu/MentisEterna/pkg/notetype"
)

// Core-helper tests for the note handler files: ID parsing, tag persistence,
// upload placeholder resolution, parent-chain validation, singleton enforcement,
// and action-result ID extraction. These helpers carry the tree-integrity
// and privacy-adjacent invariants of the whole package.

// covnotesFakePlugin is a minimal notetype.Plugin + ActionHandler used to
// exercise dispatchAction and shouldNotifyForAction without depending on
// any built-in plugin's behavior.
type covnotesFakePlugin struct {
	manifest   notetype.Manifest
	actionFunc func(ctx context.Context, db *sql.DB, userID int, noteID int64, actionID string, params json.RawMessage) (any, error)
}

func (p *covnotesFakePlugin) ID() string                   { return p.manifest.ID }
func (p *covnotesFakePlugin) InitSchema(notetype.SchemaDB) error { return nil }
func (p *covnotesFakePlugin) Manifest() notetype.Manifest  { return p.manifest }
func (p *covnotesFakePlugin) CronJobs() []notetype.CronJob { return nil }
func (p *covnotesFakePlugin) HandleAction(ctx context.Context, d *sql.DB, userID int, noteID int64, actionID string, params json.RawMessage) (any, error) {
	return p.actionFunc(ctx, d, userID, noteID, actionID, params)
}

// covnotesRegisterPlugin installs a plugin in the global registry for the
// duration of the test and removes it on cleanup, so no other test (in
// this package or a concurrently added one) sees the fake type.
func covnotesRegisterPlugin(t *testing.T, p notetype.Plugin) {
	t.Helper()
	id := p.ID()
	if _, exists := notetype.Registry[id]; exists {
		t.Fatalf("plugin id %q already registered — pick a unique covnotes id", id)
	}
	notetype.Registry[id] = p
	t.Cleanup(func() { delete(notetype.Registry, id) })
}

func TestCovnotesNoteIDRaw(t *testing.T) {
	// Why: noteIDRaw parses IDs out of URL paths for the ancestors
	// endpoint; a parsing regression would 400 every legitimate request
	// or, worse, address the wrong note.
	cases := map[string]struct {
		path   string
		wantID int64
		wantOK bool
	}{
		"plain id":             {"/notes/123", 123, true},
		"ancestors suffix":     {"/notes/123/ancestors", 123, true},
		"history suffix":       {"/notes/123/history", 123, true},
		"children suffix":      {"/notes/123/children", 123, true},
		"non-numeric id":       {"/notes/abc", 0, false},
		"zero id rejected":     {"/notes/0", 0, false},
		"negative id rejected": {"/notes/-5", 0, false},
		"empty segment":        {"/notes/", 0, false},
		"missing prefix":       {"/other/123", 0, false},
		"float id rejected":    {"/notes/1.5", 0, false},
		"large id parses":      {"/notes/9223372036854775807", 9223372036854775807, true},
		"overflow id rejected": {"/notes/99223372036854775807", 0, false},
	}
	for name, tc := range cases {
		// Why: each row pins one parsing branch so a TrimSuffix/
		// ParseInt regression fails deterministically.
		t.Run(name, func(t *testing.T) {
			id, ok := noteIDRaw(tc.path)
			if ok != tc.wantOK || id != tc.wantID {
				t.Fatalf("noteIDRaw(%q) = (%d, %v), want (%d, %v)", tc.path, id, ok, tc.wantID, tc.wantOK)
			}
		})
	}
}

func TestCovnotesNoteID(t *testing.T) {
	// Why: noteID is the shared ID gate for most note handlers; on a bad
	// id it must write 400 and return false so handlers stop early.
	cases := map[string]struct {
		path   string
		wantID int64
		wantOK bool
	}{
		"plain id":              {"/notes/42", 42, true},
		"related suffix":        {"/notes/42/related", 42, true},
		"action suffix":         {"/notes/42/action", 42, true},
		"pin suffix":            {"/notes/42/pin", 42, true},
		"privacy suffix":        {"/notes/42/privacy", 42, true},
		"auto-tags suffix":      {"/notes/42/auto-tags", 42, true},
		"actions route":         {"/notes/42/actions/generate", 42, true},
		"history suffix":        {"/notes/42/history", 42, true},
		"children suffix":       {"/notes/42/children", 42, true},
		"invalid id writes 400": {"/notes/xyz", 0, false},
		"zero id writes 400":    {"/notes/0", 0, false},
	}
	for name, tc := range cases {
		// Why: each suffix is a real route; stripping the wrong one
		// would misroute every request of that route.
		t.Run(name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, tc.path, nil)
			w := httptest.NewRecorder()
			id, ok := noteID(w, r)
			if ok != tc.wantOK || id != tc.wantID {
				t.Fatalf("noteID(%q) = (%d, %v), want (%d, %v)", tc.path, id, ok, tc.wantID, tc.wantOK)
			}
			if !tc.wantOK && w.Code != http.StatusBadRequest {
				t.Fatalf("invalid id must write 400, got %d", w.Code)
			}
		})
	}
}

func TestCovnotesNoteIDAndAction(t *testing.T) {
	// Why: noteIDAndAction parses the v2 action route; a malformed path
	// must 400 instead of dispatching an action on the wrong note.
	cases := map[string]struct {
		path       string
		wantID     int64
		wantAction string
		wantOK     bool
	}{
		"valid action path":       {"/notes/7/actions/generate", 7, "generate", true},
		"action with slashes":     {"/notes/7/actions/a/b", 7, "a/b", true},
		"missing actions segment": {"/notes/7", 0, "", false},
		"empty action id":         {"/notes/7/actions/", 0, "", false},
		"non-numeric id":          {"/notes/xx/actions/a", 0, "", false},
		"zero id":                 {"/notes/0/actions/a", 0, "", false},
	}
	for name, tc := range cases {
		// Why: each row pins one parse branch of the v2 route.
		t.Run(name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, tc.path, nil)
			w := httptest.NewRecorder()
			id, action, ok := noteIDAndAction(w, r)
			if ok != tc.wantOK || id != tc.wantID || action != tc.wantAction {
				t.Fatalf("noteIDAndAction(%q) = (%d, %q, %v), want (%d, %q, %v)",
					tc.path, id, action, ok, tc.wantID, tc.wantAction, tc.wantOK)
			}
			if !tc.wantOK && w.Code != http.StatusBadRequest {
				t.Fatalf("invalid action path must write 400, got %d", w.Code)
			}
		})
	}
}

func TestCovnotesIsActionNoteIDKey(t *testing.T) {
	// Why: action results notify connected clients about affected notes;
	// the key matcher decides which result fields carry note IDs — a
	// mismatch means missing or spurious live updates.
	cases := map[string]struct {
		key  string
		want bool
	}{
		"note_id":                          {"note_id", true},
		"uppercase note_id":                {"NOTE_ID", true},
		"padded note_id":                   {"  note_id  ", true},
		"suffixed _note_id":                {"primary_note_id", true},
		"note_ids":                         {"note_ids", true},
		"suffixed _note_ids":               {"created_note_ids", true},
		"plain id is not":                  {"id", false},
		"noteid without underscore is not": {"noteid", false},
		"empty key is not":                 {"", false},
		"unrelated key is not":             {"title", false},
	}
	for name, tc := range cases {
		// Why: each row pins one matching rule of the key classifier.
		t.Run(name, func(t *testing.T) {
			if got := isActionNoteIDKey(tc.key); got != tc.want {
				t.Fatalf("isActionNoteIDKey(%q) = %v, want %v", tc.key, got, tc.want)
			}
		})
	}
}

func TestCovnotesActionRelatedNoteIDs(t *testing.T) {
	// Why: actionRelatedNoteIDs computes the live-update recipient set
	// from an action result; missing IDs mean stale UIs, extra IDs mean
	// needless refreshes.
	cases := map[string]struct {
		source int64
		result any
		want   []int64
	}{
		"nil result yields source only":      {5, nil, []int64{5}},
		"unmarshalable result yields source": {5, func() {}, []int64{5}},
		"flat note_id field":                 {5, map[string]any{"note_id": 7.0}, []int64{5, 7}},
		"suffixed key":                       {5, map[string]any{"primary_note_id": 9.0}, []int64{5, 9}},
		"note_ids array":                     {5, map[string]any{"note_ids": []any{2.0, 3.0}}, []int64{2, 3, 5}},
		"nested object":                      {5, map[string]any{"outer": map[string]any{"note_id": 4.0}}, []int64{4, 5}},
		"nested array":                       {5, map[string]any{"items": []any{map[string]any{"note_id": 6.0}}}, []int64{5, 6}},
		"non-integer float ignored":          {5, map[string]any{"note_id": 3.5}, []int64{5}},
		"zero and negative ids filtered":     {5, map[string]any{"note_id": 0.0, "other_note_id": -2.0}, []int64{5}},
		"string value under note_id ignored": {5, map[string]any{"note_id": "7"}, []int64{5}},
		"duplicates collapse":                {5, map[string]any{"note_id": 5.0, "another_note_id": 5.0}, []int64{5}},
		"unrelated keys ignored":             {5, map[string]any{"title": "x", "count": 3.0}, []int64{5}},
		"deeply nested mix":                  {5, map[string]any{"a": []any{map[string]any{"b_note_ids": []any{8.0, 9.0}}}}, []int64{5, 8, 9}},
	}
	for name, tc := range cases {
		// Why: each row pins one extraction rule so a regression in the
		// recursive walk drops or invents notification recipients.
		t.Run(name, func(t *testing.T) {
			got := actionRelatedNoteIDs(tc.source, tc.result)
			if len(got) != len(tc.want) {
				t.Fatalf("actionRelatedNoteIDs(%d, %v) = %v, want %v", tc.source, tc.result, got, tc.want)
			}
			seen := map[int64]bool{}
			for _, id := range got {
				seen[id] = true
			}
			for _, id := range tc.want {
				if !seen[id] {
					t.Fatalf("actionRelatedNoteIDs(%d, %v) = %v, missing %d", tc.source, tc.result, got, id)
				}
			}
		})
	}
}

func TestCovnotesShouldNotifyForAction(t *testing.T) {
	// Why: refresh_strategy "none" suppresses live updates for actions
	// that change nothing visible; inverting it would spam or starve
	// connected clients.
	plugin := &covnotesFakePlugin{manifest: notetype.Manifest{
		ID:    "covnotes_notify",
		Label: "Notify Fake",
		Actions: []notetype.ActionMeta{
			{ID: "quiet", RefreshStrategy: "none"},
			{ID: "loud", RefreshStrategy: "reload"},
		},
	}}
	covnotesRegisterPlugin(t, plugin)

	cases := map[string]struct {
		actionID string
		want     bool
	}{
		"refresh none suppresses":  {"quiet", false},
		"refresh reload notifies":  {"loud", true},
		"unknown action notifies":  {"nonexistent", true},
		"empty action id notifies": {"", true},
	}
	for name, tc := range cases {
		// Why: each row pins one branch of the strategy lookup.
		t.Run(name, func(t *testing.T) {
			if got := shouldNotifyForAction(plugin, tc.actionID); got != tc.want {
				t.Fatalf("shouldNotifyForAction(%q) = %v, want %v", tc.actionID, got, tc.want)
			}
		})
	}
}

func TestCovnotesEscapeMarkdownLabel(t *testing.T) {
	// Why: alt text is embedded into markdown link labels; unescaped
	// brackets would break out of the label and inject markdown.
	cases := map[string]struct {
		in   string
		want string
	}{
		"plain text unchanged": {"hello", "hello"},
		"brackets escaped":     {"a[b]c", `a\[b\]c`},
		"backslash escaped":    {`a\b`, `a\\b`},
		"combined":             {`a\[b]`, `a\\\[b\]`},
		"empty stays empty":    {"", ""},
		"only brackets":        {"[]", `\[\]`},
	}
	for name, tc := range cases {
		// Why: each row pins one escaping rule of the label sanitizer.
		t.Run(name, func(t *testing.T) {
			if got := escapeMarkdownLabel(tc.in); got != tc.want {
				t.Fatalf("escapeMarkdownLabel(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestCovnotesRenderResolvedUploadMarkdown(t *testing.T) {
	// Why: resolved uploads rewrite the note body; the alt-text fallback
	// and image-vs-link syntax must match what the editor produced.
	cases := map[string]struct {
		alt, fallback, url string
		image              bool
		want               string
	}{
		"image with alt":               {"pic", "file.png", "/file/1/2", true, "![pic](/file/1/2)"},
		"link with alt":                {"doc", "file.pdf", "/file/1/2", false, "[doc](/file/1/2)"},
		"empty alt uses fallback":      {"", "file.png", "/file/1/2", true, "![file.png](/file/1/2)"},
		"whitespace alt uses fallback": {"   ", "file.png", "/file/1/2", true, "![file.png](/file/1/2)"},
		"alt is escaped":               {"a[b]", "f", "/u", true, `![a\[b\]](/u)`},
		"fallback is escaped":          {"", "a[b]", "/u", false, `[a\[b\]](/u)`},
	}
	for name, tc := range cases {
		// Why: each row pins one rendering rule of the resolved markdown.
		t.Run(name, func(t *testing.T) {
			if got := renderResolvedUploadMarkdown(tc.alt, tc.fallback, tc.url, tc.image); got != tc.want {
				t.Fatalf("renderResolvedUploadMarkdown(%q, %q, %q, %v) = %q, want %q",
					tc.alt, tc.fallback, tc.url, tc.image, got, tc.want)
			}
		})
	}
}

func TestCovnotesMIMEHelpers(t *testing.T) {
	// Why: the MIME classifiers drive attachment rendering (image preview,
	// audio player, video tag); a misclassification breaks the UI type.
	imageCases := map[string]bool{
		"image/jpeg": true, "image/png": true, "image/gif": true, "image/webp": true,
		"image/svg+xml": true, "image/bmp": true, "image/tiff": true,
		"text/plain": false, "application/pdf": false, "audio/mpeg": false, "": false,
		"image/jpg": false, // not in the list — must not be guessed
	}
	for mime, want := range imageCases {
		// Why: every listed image type plus near-miss negatives.
		if got := isImageMIME(mime); got != want {
			t.Errorf("isImageMIME(%q) = %v, want %v", mime, got, want)
		}
	}
	audioCases := map[string]bool{
		"audio/mpeg": true, "audio/wav": true, "audio/ogg": true, "audio/mp4": true,
		"audio/webm": true, "audio/flac": true, "audio/aac": true,
		"video/mp4": false, "image/png": false, "": false,
	}
	for mime, want := range audioCases {
		// Why: every listed audio type plus cross-family negatives.
		if got := isAudioMIME(mime); got != want {
			t.Errorf("isAudioMIME(%q) = %v, want %v", mime, got, want)
		}
	}
	videoCases := map[string]bool{
		"video/mp4": true, "video/webm": true, "video/ogg": true,
		"video/quicktime": false, "audio/mp4": false, "image/png": false, "": false,
	}
	for mime, want := range videoCases {
		// Why: isVideoMIME had the weakest coverage; every branch pinned.
		if got := isVideoMIME(mime); got != want {
			t.Errorf("isVideoMIME(%q) = %v, want %v", mime, got, want)
		}
	}
}

func TestCovnotesValidateParentRef(t *testing.T) {
	// Why: validateParentRef is the tree-integrity gate — without it a
	// single bad move corrupts the whole note hierarchy.
	d, err := db.OpenInMemory()
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })

	mkNote := func(title string, parentID any) int64 {
		t.Helper()
		res, err := d.Exec(`INSERT INTO notes (title, parent_id) VALUES (?, ?)`, title, parentID)
		if err != nil {
			t.Fatalf("insert note: %v", err)
		}
		id, _ := res.LastInsertId()
		return id
	}
	root := mkNote("root", nil)
	child := mkNote("child", root)
	grandchild := mkNote("grandchild", child)

	cases := map[string]struct {
		noteID, parentID int64
		wantErr          string // empty = no error expected
	}{
		"self parent rejected":                    {child, child, "own parent"},
		"descendant parent rejected":              {root, grandchild, "descendants"},
		"direct child as parent of root rejected": {root, child, "descendants"},
		"valid new parent accepted":               {grandchild, root, ""},
		"root parent accepted":                    {child, root, ""},
		"missing parent accepted (FK owns it)":    {child, 999999, ""},
		"move to root-level null chain accepted":  {grandchild, root, ""},
	}
	for name, tc := range cases {
		// Why: each row pins one acceptance/rejection branch of the walk.
		t.Run(name, func(t *testing.T) {
			err := validateParentRef(d.DB, tc.noteID, tc.parentID)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("validateParentRef(%d, %d) = %v, want nil", tc.noteID, tc.parentID, err)
				}
				return
			}
			var badReq *notetype.BadRequestError
			if !errors.As(err, &badReq) {
				t.Fatalf("validateParentRef(%d, %d) error = %v, want BadRequestError", tc.noteID, tc.parentID, err)
			}
			if !strings.Contains(badReq.Message, tc.wantErr) {
				t.Fatalf("message = %q, want it to contain %q", badReq.Message, tc.wantErr)
			}
		})
	}

	// A stored cycle must be detected, not looped forever.
	cycA := mkNote("cycA", nil)
	cycB := mkNote("cycB", cycA)
	if _, err := d.Exec(`UPDATE notes SET parent_id = ? WHERE id = ?`, cycB, cycA); err != nil {
		t.Fatalf("create cycle: %v", err)
	}
	// Why: corrupt data must produce a BadRequestError, never a hang.
	err = validateParentRef(d.DB, root, cycA)
	var badReq *notetype.BadRequestError
	if !errors.As(err, &badReq) || !strings.Contains(badReq.Message, "cycle") {
		t.Fatalf("cycle detection error = %v, want BadRequestError mentioning cycle", err)
	}

	// A chain deeper than maxParentChainDepth must be refused.
	if _, err := d.Exec(`WITH RECURSIVE c(x) AS (SELECT 2000 UNION ALL SELECT x+1 FROM c WHERE x < 3100)
		INSERT INTO notes (id, title, parent_id)
		SELECT x, 'deep'||x, CASE WHEN x = 2000 THEN NULL ELSE x-1 END FROM c`); err != nil {
		t.Fatalf("insert deep chain: %v", err)
	}
	// Why: the depth cap is defense in depth against corrupt data; the
	// walk must terminate with an error instead of spinning.
	err = validateParentRef(d.DB, root, 3100)
	if !errors.As(err, &badReq) || !strings.Contains(badReq.Message, "too deep") {
		t.Fatalf("deep chain error = %v, want BadRequestError mentioning too deep", err)
	}
}

func TestCovnotesSingletonCheck(t *testing.T) {
	// Why: singletonCheck enforces one-instance note types app-wide; a
	// gap here lets users create duplicate global-config notes.
	d, err := db.OpenInMemory()
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })

	plugin := &covnotesFakePlugin{manifest: notetype.Manifest{
		ID: "covnotes_singleton", Label: "Covnotes Singleton", Singleton: true,
	}}
	covnotesRegisterPlugin(t, plugin)

	// Unknown type → no error (nothing to enforce).
	if err := singletonCheck(d.DB, "covnotes_unknown_type", 0); err != nil {
		t.Fatalf("unknown type: %v", err)
	}
	// Non-singleton registered type → no error.
	nonSingleton := &covnotesFakePlugin{manifest: notetype.Manifest{ID: "covnotes_nonsingleton", Label: "Non Singleton"}}
	covnotesRegisterPlugin(t, nonSingleton)
	if err := singletonCheck(d.DB, "covnotes_nonsingleton", 0); err != nil {
		t.Fatalf("non-singleton type: %v", err)
	}
	// First singleton note → allowed.
	if err := singletonCheck(d.DB, "covnotes_singleton", 0); err != nil {
		t.Fatalf("first singleton: %v", err)
	}
	res, err := d.Exec(`INSERT INTO notes (title, type) VALUES ('one', 'covnotes_singleton')`)
	if err != nil {
		t.Fatalf("insert singleton: %v", err)
	}
	existingID, _ := res.LastInsertId()

	// Second singleton note → BadRequestError.
	// Why: the app-wide uniqueness invariant must hold at create time.
	err = singletonCheck(d.DB, "covnotes_singleton", 0)
	var badReq *notetype.BadRequestError
	if !errors.As(err, &badReq) {
		t.Fatalf("second singleton error = %v, want BadRequestError", err)
	}
	if !strings.Contains(badReq.Message, "Covnotes Singleton") {
		t.Fatalf("message = %q, want it to name the type label", badReq.Message)
	}

	// Excluding the existing note (update path) → allowed.
	if err := singletonCheck(d.DB, "covnotes_singleton", existingID); err != nil {
		t.Fatalf("self-excluded singleton check: %v", err)
	}
}

func TestCovnotesLoadTagsAndKnownTags(t *testing.T) {
	// Why: tag loaders feed note responses and the tag picker; error
	// paths must return errors (callers log and degrade), and empty
	// results must be nil-safe.
	d, err := db.OpenInMemory()
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })

	res, err := d.Exec(`INSERT INTO notes (title) VALUES ('t')`)
	if err != nil {
		t.Fatalf("insert note: %v", err)
	}
	noteID, _ := res.LastInsertId()

	// No tags → nil slice, no error.
	tags, err := loadTags(d.DB, noteID)
	if err != nil {
		t.Fatalf("loadTags empty: %v", err)
	}
	if len(tags) != 0 {
		t.Fatalf("loadTags empty = %v, want none", tags)
	}

	// Save tags through the tx helper, then load them back sorted.
	tx, err := d.Begin()
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	if err := saveTags(tx, noteID, []string{"  Foo ", "#Bar", "foo"}); err != nil {
		_ = tx.Rollback()
		t.Fatalf("saveTags: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit: %v", err)
	}
	tags, err = loadTags(d.DB, noteID)
	if err != nil {
		t.Fatalf("loadTags: %v", err)
	}
	if len(tags) != 2 || tags[0] != "bar" || tags[1] != "foo" {
		t.Fatalf("loadTags = %v, want [bar foo] (normalized, deduped, sorted)", tags)
	}

	// Auto tags are a separate ref table.
	if tags, err = loadAutoTags(d.DB, noteID); err != nil || len(tags) != 0 {
		t.Fatalf("loadAutoTags = %v, %v — want empty", tags, err)
	}
	tx, _ = d.Begin()
	if err := saveAutoTags(tx, noteID, []string{"auto1"}); err != nil {
		t.Fatalf("saveAutoTags: %v", err)
	}
	_ = tx.Commit()
	if tags, err = loadAutoTags(d.DB, noteID); err != nil || len(tags) != 1 || tags[0] != "auto1" {
		t.Fatalf("loadAutoTags = %v, %v — want [auto1]", tags, err)
	}

	// loadAllKnownTags unions manual and auto tags.
	known, err := loadAllKnownTags(d.DB)
	if err != nil {
		t.Fatalf("loadAllKnownTags: %v", err)
	}
	if len(known) != 3 {
		t.Fatalf("loadAllKnownTags = %v, want 3 tags", known)
	}

	// Saving again replaces (not appends) the refs.
	tx, _ = d.Begin()
	if err := saveTags(tx, noteID, []string{"only"}); err != nil {
		t.Fatalf("saveTags replace: %v", err)
	}
	_ = tx.Commit()
	if tags, err = loadTags(d.DB, noteID); err != nil || len(tags) != 1 || tags[0] != "only" {
		t.Fatalf("after replace loadTags = %v, %v — want [only]", tags, err)
	}

	// Closed DB → error (callers degrade gracefully).
	d2, err := db.OpenInMemory()
	if err != nil {
		t.Fatalf("open db2: %v", err)
	}
	_ = d2.Close()
	// Why: the error branch is what enrichDetail logs and swallows; it
	// must return an error, not panic or return bogus data.
	if _, err := loadTags(d2.DB, 1); err == nil {
		t.Fatal("loadTags on closed DB must error")
	}
	if _, err := loadAllKnownTags(d2.DB); err == nil {
		t.Fatal("loadAllKnownTags on closed DB must error")
	}
}

func TestCovnotesSaveTagRefsErrorPath(t *testing.T) {
	// Why: saveTagRefs runs inside note-save transactions; its error
	// returns must propagate so a failed tag save rolls back the note.
	d, err := db.OpenInMemory()
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	tx, err := d.Begin()
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	_ = d.Close() // closing under the tx makes the DELETE fail
	// Why: the first Exec error must be returned, not swallowed.
	if err := saveTagRefs(tx, "tags_refs", 1, []string{"x"}); err == nil {
		t.Fatal("saveTagRefs on closed DB must error")
	}
	_ = tx.Rollback()
}

// covnotesInsertUploadSession inserts a done upload session with the given
// placeholder token and finish_result payload.
func covnotesInsertUploadSession(t *testing.T, s *Server, noteID int64, token, status, finishResult string) {
	t.Helper()
	var fr any
	if finishResult != "" {
		fr = finishResult
	}
	if _, err := s.db.Exec(`INSERT INTO upload_sessions
		(upload_id, note_id, filename, mime_type, total_size, chunk_size, total_chunks, inline, placeholder_token, status, finish_result, expires_at)
		VALUES (?, ?, 'f.png', 'image/png', 100, 1024, 1, 1, ?, ?, ?, datetime('now', '+1 day'))`,
		"upload-"+token, noteID, token, status, fr); err != nil {
		t.Fatalf("insert upload session: %v", err)
	}
}

func TestCovnotesResolveUploadPlaceholders(t *testing.T) {
	// Why: placeholder resolution rewrites note bodies on read; every
	// non-resolvable case must leave the body byte-identical so a pending
	// upload is never corrupted.
	s := newTestServer(t)
	n := helperCreateNoteRaw(t, s, `{"title":"P","body":"seed"}`)

	cases := map[string]struct {
		body string
		want string
	}{
		"no placeholder marker returns early": {"plain body", "plain body"},
		"unmatched token kept":                {"![x](__upload__:nope)", "![x](__upload__:nope)"},
		"marker without markdown shape kept":  {"__upload__:tok but no image", "__upload__:tok but no image"},
	}
	for name, tc := range cases {
		// Why: each row pins one pass-through branch of the resolver.
		t.Run(name, func(t *testing.T) {
			if got := s.resolveUploadPlaceholders(n.ID, tc.body); got != tc.want {
				t.Fatalf("resolveUploadPlaceholders(%q) = %q, want %q", tc.body, got, tc.want)
			}
		})
	}

	// A session that is not done yet keeps the placeholder.
	covnotesInsertUploadSession(t, s, n.ID, "pending-tok", "uploading", "")
	if got := s.resolveUploadPlaceholders(n.ID, "![x](__upload__:pending-tok)"); got != "![x](__upload__:pending-tok)" {
		t.Fatalf("pending upload resolved prematurely: %q", got)
	}

	// Invalid finish_result JSON keeps the placeholder.
	covnotesInsertUploadSession(t, s, n.ID, "badjson-tok", "done", "{not json")
	if got := s.resolveUploadPlaceholders(n.ID, "![x](__upload__:badjson-tok)"); got != "![x](__upload__:badjson-tok)" {
		t.Fatalf("invalid finish_result resolved: %q", got)
	}

	// Empty file URL keeps the placeholder.
	covnotesInsertUploadSession(t, s, n.ID, "emptyurl-tok", "done", `{"file":{"url":"","filename":"f.png"},"markdown":"![f.png]()"}`)
	if got := s.resolveUploadPlaceholders(n.ID, "![x](__upload__:emptyurl-tok)"); got != "![x](__upload__:emptyurl-tok)" {
		t.Fatalf("empty URL resolved: %q", got)
	}

	// A done session with an image markdown resolves to image syntax.
	covnotesInsertUploadSession(t, s, n.ID, "img-tok", "done",
		`{"file":{"url":"/file/1/9","filename":"pic.png"},"markdown":"![pic.png](/file/1/9)"}`)
	if got := s.resolveUploadPlaceholders(n.ID, "before ![my alt](__upload__:img-tok) after"); got != "before ![my alt](/file/1/9) after" {
		t.Fatalf("image placeholder resolution = %q", got)
	}

	// A done session whose stored markdown is link (non-image) syntax
	// resolves an image-shaped placeholder to a plain link.
	covnotesInsertUploadSession(t, s, n.ID, "link-tok", "done",
		`{"file":{"url":"/file/1/10","filename":"doc.pdf"},"markdown":"[doc.pdf](/file/1/10)"}`)
	if got := s.resolveUploadPlaceholders(n.ID, "![my doc](__upload__:link-tok)"); got != "[my doc](/file/1/10)" {
		t.Fatalf("link placeholder resolution = %q", got)
	}

	// A plain link-shaped placeholder is NOT matched by the resolver
	// (the regex targets image syntax only) and must pass through.
	if got := s.resolveUploadPlaceholders(n.ID, "[my doc](__upload__:link-tok)"); got != "[my doc](__upload__:link-tok)" {
		t.Fatalf("link-shaped placeholder must pass through, got %q", got)
	}

	// Why: alt fallback prevents empty link labels in the rendered note.
	if got := s.resolveUploadPlaceholders(n.ID, "![  ](__upload__:img-tok)"); got != "![pic.png](/file/1/9)" {
		t.Fatalf("alt fallback = %q, want ![pic.png](/file/1/9)", got)
	}

	// Alt text containing brackets is escaped in the output.
	if got := s.resolveUploadPlaceholders(n.ID, "![a[b]](__upload__:img-tok)"); got != `![a\[b\]](/file/1/9)` {
		t.Fatalf("alt escaping = %q, want escaped brackets", got)
	}
}

func TestCovnotesPersistResolvedUploadPlaceholders(t *testing.T) {
	// Why: persistResolvedUploadPlaceholders rewrites history when an
	// upload completes after the save; each guard clause must be inert.
	// Nil receiver and nil db are no-ops.
	var nilServer *Server
	if body, changed, err := nilServer.persistResolvedUploadPlaceholders(1); err != nil || changed || body != "" {
		t.Fatalf("nil server = (%q, %v, %v), want (\"\", false, nil)", body, changed, err)
	}
	emptyServer := &Server{}
	if body, changed, err := emptyServer.persistResolvedUploadPlaceholders(1); err != nil || changed || body != "" {
		t.Fatalf("nil db = (%q, %v, %v), want (\"\", false, nil)", body, changed, err)
	}

	s := newTestServer(t)
	// Non-positive note id is a no-op.
	if _, changed, err := s.persistResolvedUploadPlaceholders(0); err != nil || changed {
		t.Fatalf("noteID=0 = (changed %v, err %v), want (false, nil)", changed, err)
	}
	// Note without any updates row is a no-op.
	res, err := s.db.Exec(`INSERT INTO notes (title) VALUES ('no-updates')`)
	if err != nil {
		t.Fatalf("insert note: %v", err)
	}
	bareID, _ := res.LastInsertId()
	if _, changed, err := s.persistResolvedUploadPlaceholders(bareID); err != nil || changed {
		t.Fatalf("no updates = (changed %v, err %v), want (false, nil)", changed, err)
	}

	// Body without placeholders is returned unchanged.
	n := helperCreateNoteRaw(t, s, `{"title":"P2","body":"plain body"}`)
	body, changed, err := s.persistResolvedUploadPlaceholders(n.ID)
	if err != nil || changed || body != "plain body" {
		t.Fatalf("unchanged body = (%q, %v, %v), want (plain body, false, nil)", body, changed, err)
	}

	// A resolvable placeholder appends a new updates row with the
	// resolved body and reports changed=true.
	covnotesInsertUploadSession(t, s, n.ID, "persist-tok", "done",
		`{"file":{"url":"/file/1/11","filename":"pic.png"},"markdown":"![pic.png](/file/1/11)"}`)
	if _, err := s.db.Exec(`INSERT INTO updates (note_id, body) VALUES (?, ?)`, n.ID, "see ![x](__upload__:persist-tok)"); err != nil {
		t.Fatalf("insert update: %v", err)
	}
	body, changed, err = s.persistResolvedUploadPlaceholders(n.ID)
	if err != nil {
		t.Fatalf("persist: %v", err)
	}
	if !changed {
		t.Fatal("resolved placeholder must report changed=true")
	}
	if body != "see ![x](/file/1/11)" {
		t.Fatalf("resolved body = %q, want %q", body, "see ![x](/file/1/11)")
	}
	// The resolved body must be the latest history entry.
	var latest string
	if err := s.db.QueryRow(`SELECT body FROM updates WHERE note_id = ? ORDER BY id DESC LIMIT 1`, n.ID).Scan(&latest); err != nil {
		t.Fatalf("load latest update: %v", err)
	}
	if latest != body {
		t.Fatalf("latest update = %q, want the resolved body %q", latest, body)
	}
}

func TestCovnotesEnrichDetailNilAndBasics(t *testing.T) {
	// Why: enrichDetail decorates every note response; the nil guard and
	// the empty-tag normalization (nil → []) keep the JSON shape stable.
	s := newTestServer(t)
	// Nil note must be a no-op (no panic).
	s.enrichDetail(nil)

	n := helperCreateNoteRaw(t, s, `{"title":"E","body":"b"}`)
	detail := NoteDetail{ID: n.ID, Title: n.Title, Type: n.Type, Body: n.Body}
	s.enrichDetail(&detail)
	if detail.Tags == nil {
		t.Fatal("Tags must be [] not nil for JSON stability")
	}
	if detail.AutoTags == nil {
		t.Fatal("AutoTags must be [] not nil for JSON stability")
	}
	// Standard type has no plugin → Plugin stays nil.
	if detail.Plugin != nil {
		t.Fatalf("standard note Plugin = %+v, want nil", detail.Plugin)
	}
}

func TestCovnotesEnrichDetailWithPluginConfigAndView(t *testing.T) {
	// Why: plugin config/view decoration is how note-type data reaches
	// the frontend; a regression here blanks every plugin panel.
	d, err := db.OpenInMemory()
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })
	s := New(d, ":0", nil, nil, nil, nil, nil, nil)

	plugin := &covnotesFakePlugin{manifest: notetype.Manifest{ID: "covnotes_enrich", Label: "Enrich Fake", HasConfig: true, HasView: true}}
	covnotesRegisterPlugin(t, plugin)

	res, err := d.Exec(`INSERT INTO notes (title, type) VALUES ('e', 'covnotes_enrich')`)
	if err != nil {
		t.Fatalf("insert note: %v", err)
	}
	noteID, _ := res.LastInsertId()
	if _, err := d.Exec(`INSERT INTO updates (note_id, body) VALUES (?, 'body')`, noteID); err != nil {
		t.Fatalf("insert update: %v", err)
	}

	detail := NoteDetail{ID: noteID, Title: "e", Type: "covnotes_enrich", Body: "body"}
	s.enrichDetail(&detail)
	if detail.Plugin == nil {
		t.Fatal("registered plugin type must produce a PluginDetail")
	}
	if detail.Plugin.Type != "covnotes_enrich" {
		t.Fatalf("plugin type = %q, want covnotes_enrich", detail.Plugin.Type)
	}
}

// covnotesFakeConfigPlugin extends the fake with config load/save/validate
// and a view builder, for enrichDetail and createNoteCore paths.
type covnotesFakeConfigPlugin struct {
	covnotesFakePlugin
	validateErr error
	saveErr     error
	loadConfig  json.RawMessage
	loadErr     error
	view        any
	viewErr     error
	savedConfig json.RawMessage
}

func (p *covnotesFakeConfigPlugin) ValidateConfig(json.RawMessage) error { return p.validateErr }
func (p *covnotesFakeConfigPlugin) SaveConfig(_ context.Context, _ *sql.Tx, _ int, _ int64, config json.RawMessage) error {
	p.savedConfig = config
	return p.saveErr
}
func (p *covnotesFakeConfigPlugin) LoadConfig(context.Context, *sql.DB, int, int64) (json.RawMessage, error) {
	return p.loadConfig, p.loadErr
}
func (p *covnotesFakeConfigPlugin) BuildView(context.Context, *sql.DB, int, int64) (any, error) {
	return p.view, p.viewErr
}

func TestCovnotesEnrichDetailPluginConfigViewAndErrors(t *testing.T) {
	// Why: enrichDetail must surface plugin config and view data, and
	// degrade gracefully (log + omit) when the plugin errors.
	d, err := db.OpenInMemory()
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })
	s := New(d, ":0", nil, nil, nil, nil, nil, nil)

	plugin := &covnotesFakeConfigPlugin{
		covnotesFakePlugin: covnotesFakePlugin{manifest: notetype.Manifest{ID: "covnotes_enrich2", Label: "E2", HasConfig: true, HasView: true}},
		loadConfig:         json.RawMessage(`{"k":"v"}`),
		view:               map[string]any{"rows": 3},
	}
	covnotesRegisterPlugin(t, plugin)

	res, err := d.Exec(`INSERT INTO notes (title, type) VALUES ('e', 'covnotes_enrich2')`)
	if err != nil {
		t.Fatalf("insert: %v", err)
	}
	noteID, _ := res.LastInsertId()
	if _, err := d.Exec(`INSERT INTO updates (note_id, body) VALUES (?, 'b')`, noteID); err != nil {
		t.Fatalf("insert update: %v", err)
	}

	detail := NoteDetail{ID: noteID, Type: "covnotes_enrich2"}
	s.enrichDetail(&detail)
	if detail.Plugin == nil {
		t.Fatal("PluginDetail missing")
	}
	cfg, ok := detail.Plugin.Config.(map[string]any)
	if !ok || cfg["k"] != "v" {
		t.Fatalf("plugin config = %#v, want map[k:v]", detail.Plugin.Config)
	}
	view, ok := detail.Plugin.View.(map[string]any)
	if !ok || view["rows"] != 3 {
		t.Fatalf("plugin view = %#v, want map[rows:3]", detail.Plugin.View)
	}

	// Load error → config omitted, no panic.
	plugin.loadErr = errors.New("load exploded")
	plugin.viewErr = errors.New("view exploded")
	detail2 := NoteDetail{ID: noteID, Type: "covnotes_enrich2"}
	s.enrichDetail(&detail2)
	if detail2.Plugin == nil {
		t.Fatal("PluginDetail missing on error path")
	}
	if detail2.Plugin.Config != nil {
		t.Fatalf("config must be omitted on load error, got %#v", detail2.Plugin.Config)
	}
	if detail2.Plugin.View != nil {
		t.Fatalf("view must be omitted on build error, got %#v", detail2.Plugin.View)
	}

	// Invalid JSON config payload → omitted silently.
	plugin.loadErr = nil
	plugin.viewErr = nil
	plugin.loadConfig = json.RawMessage(`{invalid`)
	detail3 := NoteDetail{ID: noteID, Type: "covnotes_enrich2"}
	s.enrichDetail(&detail3)
	if detail3.Plugin.Config != nil {
		t.Fatalf("invalid JSON config must be omitted, got %#v", detail3.Plugin.Config)
	}
}

func TestCovnotesLoadNoteAttachments(t *testing.T) {
	// Why: attachment metadata rides on note responses; the URL shape and
	// MIME flags must be computed per file.
	s := newTestServer(t)
	n := helperCreateNoteRaw(t, s, `{"title":"A","body":"b"}`)
	fileID := covnotesInsertFileRow(t, s, n.ID, "attach-key-1")

	files, err := s.loadNoteAttachments(n.ID)
	if err != nil {
		t.Fatalf("loadNoteAttachments: %v", err)
	}
	if len(files) != 1 {
		t.Fatalf("got %d files, want 1", len(files))
	}
	f := files[0]
	if f.ID != fileID {
		t.Errorf("file id = %d, want %d", f.ID, fileID)
	}
	if f.URL != fmt.Sprintf("/file/%d/%d", n.ID, fileID) {
		t.Errorf("url = %q, want /file/%d/%d", f.URL, n.ID, fileID)
	}
	if !f.IsImage || f.IsAudio || f.IsVideo {
		t.Errorf("mime flags = image:%v audio:%v video:%v, want image only", f.IsImage, f.IsAudio, f.IsVideo)
	}

	// Soft-deleted files are excluded.
	if _, err := s.db.Exec(`UPDATE files SET deleted_at = datetime('now') WHERE id = ?`, fileID); err != nil {
		t.Fatalf("soft delete: %v", err)
	}
	files, err = s.loadNoteAttachments(n.ID)
	if err != nil {
		t.Fatalf("loadNoteAttachments after delete: %v", err)
	}
	if len(files) != 0 {
		t.Fatalf("deleted file still listed: %v", files)
	}
}
