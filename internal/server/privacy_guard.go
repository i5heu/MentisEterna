package server

import (
	"context"
	"database/sql"
	"errors"
	"log"

	"github.com/i5heu/MentisEterna/internal/llm"
)

// errPrivateNoteRemoteEndpoint is returned by content-bearing LLM helpers
// when they refuse to send a high_private note's content to a remote
// endpoint. Callers map it to a skip result rather than a job failure.
var errPrivateNoteRemoteEndpoint = errors.New("high_private note: content not sent to a remote LLM endpoint")

// noteContentBlockedFromClient reports whether the note's content must not be
// sent to the given LLM client: the note is high_private AND the client's
// endpoint is remote (outside the operator's local trust zone — see
// llm.BaseURLIsRemote). Local/LAN endpoints are unaffected: the flag guards
// remote egress only. DB errors fail CLOSED (blocked) when the endpoint is
// remote — a privacy check that errors must not leak content.
func (s *Server) noteContentBlockedFromClient(ctx context.Context, db *sql.DB, noteID int64, client any) bool {
	if !llm.ClientEndpointIsRemote(client) {
		return false
	}
	var private int
	err := db.QueryRowContext(ctx, `SELECT high_private FROM notes WHERE id = ?`, noteID).Scan(&private)
	if errors.Is(err, sql.ErrNoRows) {
		return false // missing note: callers handle that case separately
	}
	if err != nil {
		log.Printf("privacy: check high_private for note %d failed (failing closed): %v", noteID, err)
		return true
	}
	return private != 0
}

// fileContentBlockedFromClient is the file variant of
// noteContentBlockedFromClient: a file's content is private when ANY note
// referencing it (files_refs) or its original note is high_private.
func (s *Server) fileContentBlockedFromClient(ctx context.Context, db *sql.DB, fileID int64, client any) bool {
	if !llm.ClientEndpointIsRemote(client) {
		return false
	}
	var private int
	err := db.QueryRowContext(ctx, `
		SELECT COALESCE(MAX(n.high_private), 0)
		FROM notes n
		WHERE n.id IN (
			SELECT fr.note_id FROM files_refs fr WHERE fr.file_id = ?
			UNION
			SELECT f.original_note_id FROM files f
			WHERE f.id = ? AND f.original_note_id IS NOT NULL
		)`, fileID, fileID).Scan(&private)
	if err != nil {
		log.Printf("privacy: check high_private for file %d failed (failing closed): %v", fileID, err)
		return true
	}
	return private != 0
}
