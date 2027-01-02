package llminferencer

import (
	"database/sql"
	"fmt"
	"strings"

	"github.com/i5heu/MentisEterna/internal/llm"
)

// Privacy guard for notes marked high_private (notes.high_private = 1): the
// user declared their content too private for remote providers, so it must
// never be sent to an llm_inferencer-bound remote endpoint. Two mechanisms:
//
//   - ResolveChatForNotes: call sites whose prompt embeds note content that
//     cannot be omitted (e.g. the RSS classification prompt built from an
//     rss_prompt note's body) downgrade any resolution whose endpoint is
//     remote — note-sourced resolutions on the routing label alone, all
//     others per the resolved client's actual endpoint — to the config.toml
//     local LLM for that call, and REFUSE the call when no local endpoint
//     exists. All resolver/privacy-check errors fail closed (no client).
//
//   - Archive chat retrieval (internal/server/chat.go) instead EXCLUDES
//     high_private notes from the context it sends to a remote provider
//     (public notes keep the remote routing); a local/config resolution
//     includes everything.
//
// Both paths share the same rule: a remote provider never receives content
// of a high_private note.

// NoteIsHighPrivate reports whether a note is marked highly private.
// A missing note is not private (the guard then only concerns the notes that
// exist).
func NoteIsHighPrivate(db *sql.DB, noteID int64) (bool, error) {
	if db == nil || noteID <= 0 {
		return false, nil
	}
	var flag bool
	err := db.QueryRow(`SELECT high_private FROM notes WHERE id = ?`, noteID).Scan(&flag)
	if err == sql.ErrNoRows {
		return false, nil
	} else if err != nil {
		return false, fmt.Errorf("llm_inferencer: high_private of note %d: %w", noteID, err)
	}
	return flag, nil
}

// AnyNoteHighPrivate reports whether any of the notes is marked highly
// private (ignoring id 0 = "no note"). It short-circuits on the first
// private note.
func AnyNoteHighPrivate(db *sql.DB, noteIDs ...int64) (bool, error) {
	ids := make([]int64, 0, len(noteIDs))
	for _, id := range noteIDs {
		if id > 0 {
			ids = append(ids, id)
		}
	}
	if db == nil || len(ids) == 0 {
		return false, nil
	}
	placeholders := make([]string, len(ids))
	args := make([]any, len(ids))
	for i, id := range ids {
		placeholders[i] = "?"
		args[i] = id
	}
	var n int
	err := db.QueryRow(
		`SELECT COUNT(*) FROM notes WHERE high_private = 1 AND id IN (`+strings.Join(placeholders, ",")+`)`,
		args...,
	).Scan(&n)
	if err != nil {
		return false, fmt.Errorf("llm_inferencer: high_private scan: %w", err)
	}
	return n > 0, nil
}

// ResolveChatForNotes resolves the chat client for a usage whose prompt will
// include content of the given notes (e.g. the rss_prompt note body feeding
// the rss_classify prompt). When any of the notes is marked high_private,
// the endpoint that receives the prompt must be local:
//
//   - a note-sourced resolution (Source "note") is downgraded on the routing
//     label alone — note config is untrusted input, so the label is treated
//     as remote until proven otherwise (fail closed);
//   - any other resolution is downgraded only when its endpoint is actually
//     remote per llm.ClientEndpointIsRemote — a config.toml client can point
//     at a hosted provider (Source "config"/"local" is not necessarily
//     local), and those resolutions previously passed through unchecked.
//
// The downgrade target is the config.toml feature/tier client, but only when
// THAT endpoint is local itself; when no local endpoint exists the resolution
// is REFUSED (error, no client) rather than sending private content to a
// remote provider. All errors fail closed: no client is returned, so a
// broken resolver or privacy check can never lead to a remote call.
//
// The downgrade is recorded in ResolvedChat.Warning; the call ledger sees
// the routing as "config".
func ResolveChatForNotes(db *sql.DB, usage string, noteIDs ...int64) (*llm.ChatClient, ResolvedChat, error) {
	client, res, err := ResolveChat(db, usage)
	if err != nil {
		return nil, res, err
	}
	if client == nil {
		return nil, res, fmt.Errorf("llm_inferencer: usage %q resolved no client", usage)
	}
	private, err := AnyNoteHighPrivate(db, noteIDs...)
	if err != nil {
		// Fail closed: a broken privacy check must not leak note content.
		return nil, res, err
	}
	if !private {
		return client, res, nil
	}
	if res.Source != SourceNote && !llm.ClientEndpointIsRemote(client) {
		// Local endpoint (including an explicit local pin): the local LLM
		// may read private content.
		return client, res, nil
	}

	privateIDs := make([]int64, 0, len(noteIDs))
	for _, id := range noteIDs {
		if id > 0 {
			privateIDs = append(privateIDs, id)
		}
	}
	// Downgrade: the config.toml feature/tier system client — but only when
	// it is local itself. A remote config endpoint is not a safe fallback.
	local := NewConfigChatClient(db, usage)
	if local == nil {
		return nil, res, fmt.Errorf("llm_inferencer: unknown usage %q", usage)
	}
	if llm.ClientEndpointIsRemote(local) {
		return nil, res, fmt.Errorf(
			"llm_inferencer: note %s is marked highly private and no local LLM endpoint is configured (resolved endpoint %q is remote)",
			formatIDList(privateIDs), res.BaseURL,
		)
	}
	res = ResolvedChat{
		Usage:   usage,
		Source:  SourceConfig,
		Model:   local.Model,
		BaseURL: local.BaseURL,
		Warning: fmt.Sprintf(
			"note %s is marked highly private: the remote provider was downgraded to the local LLM for this call",
			formatIDList(privateIDs),
		),
	}
	return local, res, nil
}

// formatIDList renders note ids for a human-readable warning ("1", "1, 2").
func formatIDList(ids []int64) string {
	parts := make([]string, len(ids))
	for i, id := range ids {
		parts[i] = fmt.Sprintf("%d", id)
	}
	return strings.Join(parts, ", ")
}

// ResolveJevForNotes resolves the Jev decision-model client for a decision
// usage whose questions will embed content of the given notes (the RSS
// evaluation sends article content to the judge). Jev is a remote hosted
// API, so ANY high_private note among them refuses the resolution: nil
// client plus a warning in ResolvedJev — the caller falls back to its local
// chat-LLM path, and private content never reaches Jev. All errors fail
// closed (no client is returned, so a broken resolver or privacy check can
// never lead to a remote call).
func ResolveJevForNotes(db *sql.DB, usage string, noteIDs ...int64) (*llm.JevClient, ResolvedJev, error) {
	client, res, err := ResolveJev(db, usage)
	if err != nil || client == nil {
		return client, res, err
	}
	private, err := AnyNoteHighPrivate(db, noteIDs...)
	if err != nil {
		// Fail closed: a broken privacy check must not leak note content.
		return nil, res, err
	}
	if !private {
		return client, res, nil
	}
	privateIDs := make([]int64, 0, len(noteIDs))
	for _, id := range noteIDs {
		if id > 0 {
			privateIDs = append(privateIDs, id)
		}
	}
	res.Warning = fmt.Sprintf(
		"note %s is marked highly private: the Jev decision model (remote) is not called — falling back to the local LLM path",
		formatIDList(privateIDs),
	)
	return nil, res, nil
}
