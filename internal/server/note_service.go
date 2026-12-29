package server

import (
	"context"
	"database/sql"
	"log"
)

// noteWriteEffects describes the side effects shared by create, full update,
// and inline-content update. The flags are intent, not a second set of
// guards: recording and the legacy fallback apply the same client/VSS checks
// as the existing enqueue helpers.
type noteWriteEffects struct {
	vssIndex          bool
	generateTitle     bool
	titleBody         string
	autoTags          bool
	liveReason        string
	liveNoteIDs       []int64
	liveIncludeParent bool
}

// recordNoteEffectsTx writes side-effect intent in the same transaction as
// the note mutation. Servers constructed without the outbox retain the old
// direct-dispatch behavior in dispatchNoteEffects.
func (s *Server) recordNoteEffectsTx(ctx context.Context, tx *sql.Tx, noteID int64, effects noteWriteEffects) error {
	if s.outbox == nil {
		return nil
	}
	if effects.vssIndex && s.jobManager != nil && s.llm != nil && s.db.VSSAvailable() {
		if _, err := s.outbox.recordJobTx(ctx, tx, noteID, "_system", "vss_index", vssIndexJobPayload(noteID)); err != nil {
			return err
		}
	}
	if effects.generateTitle && s.jobManager != nil && s.titleClient != nil {
		if _, err := s.outbox.recordJobTx(ctx, tx, noteID, "_system", "generate_title", titleGenerationJobPayload(noteID, effects.titleBody)); err != nil {
			return err
		}
	}
	if effects.autoTags && s.jobManager != nil && s.autoTagger != nil {
		if _, err := s.outbox.recordJobTx(ctx, tx, noteID, "_system", "generate_auto_tags", autoTagGenerationJobPayload(noteID)); err != nil {
			return err
		}
	}
	if effects.liveReason != "" {
		if effects.liveIncludeParent {
			if _, err := s.outbox.recordLiveParentTx(ctx, tx, noteID, effects.liveReason); err != nil {
				return err
			}
		} else if _, err := s.outbox.recordLiveTx(ctx, tx, noteID, effects.liveReason, effects.liveNoteIDs...); err != nil {
			return err
		}
	}
	return nil
}

// dispatchNoteEffects runs after the note transaction commits. With an
// outbox, draining also recovers intents left by an earlier crashed request.
// Without one, it preserves the original direct enqueue/notify behavior for
// lightweight manually constructed servers and tests.
func (s *Server) dispatchNoteEffects(ctx context.Context, noteID int64, effects noteWriteEffects) {
	if s.outbox != nil {
		if err := s.outbox.drain(ctx); err != nil {
			log.Printf("outbox: post-commit dispatch for note %d: %v", noteID, err)
		}
		s.outbox.kick()
		return
	}
	if effects.vssIndex {
		s.enqueueVSSIndex(noteID)
	}
	if effects.generateTitle {
		s.enqueueTitleGeneration(noteID, effects.titleBody)
	}
	if effects.autoTags {
		s.enqueueAutoTagGeneration(noteID)
	}
	if effects.liveReason != "" {
		s.notifyNotesChanged(effects.liveReason, effects.liveNoteIDs...)
	}
}

// loadNoteDetail performs the common post-commit response read. Keeping it
// here prevents the three write paths from drifting in their response shape.
func (s *Server) loadNoteDetail(ctx context.Context, noteID int64) (NoteDetail, error) {
	sum, err := scanSummary(s.db.QueryRowContext(ctx, noteSelectSQL+` WHERE n.id = ?`, noteID))
	if err != nil {
		return NoteDetail{}, err
	}
	n := NoteDetail{
		ID: sum.ID, Title: sum.Title, ParentID: sum.ParentID,
		Type: sum.Type, Pinned: sum.Pinned, HighPrivate: sum.HighPrivate,
		Body: sum.Body, CreatedAt: sum.CreatedAt, UpdatedAt: sum.UpdatedAt,
	}
	s.enrichDetailContext(ctx, &n)
	n.Attachments, _ = s.loadNoteAttachments(n.ID)
	return n, nil
}
