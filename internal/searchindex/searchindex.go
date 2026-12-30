package searchindex

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/i5heu/MentisEterna/internal/llm"
)

const (
	ChunkTableName = "note_search_chunks"
	VecTableName   = "vss_note_search"
	VecColumnName  = "embedding"

	ChunkFieldTitle = "title"
	ChunkFieldPath  = "path"
	ChunkFieldTags  = "tags"
	ChunkFieldBody  = "body"
)

type Document struct {
	NoteID       int64
	Title        string
	Body         string
	PathSegments []string
	Tags         []string
}

type Chunk struct {
	Field   string
	Ordinal int
	Text    string
}

func (d Document) DisplayPath() string {
	return DisplayPath(d.PathSegments)
}

func (d Document) SearchPathText() string {
	return SearchPathText(d.PathSegments)
}

func DisplayPath(segments []string) string {
	return strings.Join(segments, ":")
}

func SearchPathText(segments []string) string {
	return strings.Join(segments, " / ")
}

func LoadDocument(db *sql.DB, noteID int64) (Document, error) {
	return LoadDocumentContext(context.Background(), db, noteID)
}

// AncestorFilter reports whether the title of the ancestor note ancestorID
// must be omitted from a document's path segments. It is used to keep a
// high_private ancestor's title out of the embedded text when the embedding
// endpoint is remote (a public child's path segments would otherwise carry
// it). Returning an error aborts the document load (fail closed). The note
// itself is never filtered here — callers guard the note's own content
// separately.
type AncestorFilter func(ancestorID int64) (exclude bool, err error)

// LoadDocumentContext is the ctx-aware variant of LoadDocument: every read
// honors ctx, so a canceled job run stops loading instead of continuing
// with stale work.
func LoadDocumentContext(ctx context.Context, db *sql.DB, noteID int64) (Document, error) {
	return LoadDocumentContextFiltered(ctx, db, noteID, nil)
}

// LoadDocumentContextFiltered is LoadDocumentContext with an optional
// ancestor filter: when filter is non-nil, titles of ancestor notes it
// excludes are omitted from the document's path segments, so they never
// reach the embedded text. A nil filter preserves the unfiltered behavior
// (local endpoints and all existing callers).
func LoadDocumentContextFiltered(ctx context.Context, db *sql.DB, noteID int64, filter AncestorFilter) (Document, error) {
	var doc Document
	doc.NoteID = noteID
	if err := db.QueryRowContext(ctx, `
		SELECT n.title, COALESCE(u.body, '') AS body
		FROM notes n
		LEFT JOIN updates u ON u.id = (
			SELECT id FROM updates WHERE note_id = n.id ORDER BY id DESC LIMIT 1
		)
		WHERE n.id = ?
	`, noteID).Scan(&doc.Title, &doc.Body); err != nil {
		return Document{}, err
	}

	segments, err := loadPathSegmentsFilteredContext(ctx, db, noteID, filter)
	if err != nil {
		return Document{}, err
	}
	doc.PathSegments = segments

	tags, err := loadTagsContext(ctx, db, noteID)
	if err != nil {
		return Document{}, err
	}
	doc.Tags = tags

	return doc, nil
}

func LoadPathSegments(db *sql.DB, noteID int64) ([]string, error) {
	return loadPathSegmentsContext(context.Background(), db, noteID)
}

func loadPathSegmentsContext(ctx context.Context, db *sql.DB, noteID int64) ([]string, error) {
	return loadPathSegmentsFilteredContext(ctx, db, noteID, nil)
}

// loadPathSegmentsFilteredContext walks the ancestor chain like
// loadPathSegmentsContext, additionally consulting filter (when non-nil) for
// every STRICT ancestor: excluded ancestors contribute no title to the chain
// but the walk continues above them.
func loadPathSegmentsFilteredContext(ctx context.Context, db *sql.DB, noteID int64, filter AncestorFilter) ([]string, error) {
	var chain []string
	cur := noteID
	seen := make(map[int64]bool)
	for i := 0; i < 1000; i++ {
		if seen[cur] {
			break // corrupt tree (cycle): stop instead of spinning forever
		}
		seen[cur] = true
		var title string
		var parentID sql.NullInt64
		if err := db.QueryRowContext(ctx, `SELECT title, parent_id FROM notes WHERE id = ?`, cur).Scan(&title, &parentID); err != nil {
			return nil, err
		}
		// The starting note's own title is never filtered here (the caller
		// guards the note itself); only strict ancestors are.
		if cur != noteID && filter != nil {
			exclude, err := filter(cur)
			if err != nil {
				return nil, err
			}
			if exclude {
				if !parentID.Valid {
					break
				}
				cur = parentID.Int64
				continue
			}
		}
		title = strings.TrimSpace(title)
		if title == "" {
			title = "Untitled"
		}
		chain = append(chain, title)
		if !parentID.Valid {
			break
		}
		cur = parentID.Int64
	}
	for i, j := 0, len(chain)-1; i < j; i, j = i+1, j-1 {
		chain[i], chain[j] = chain[j], chain[i]
	}
	return chain, nil
}

func BuildChunks(doc Document) []Chunk {
	chunks := make([]Chunk, 0, 4)
	title := strings.TrimSpace(doc.Title)
	if title != "" {
		chunks = append(chunks, Chunk{Field: ChunkFieldTitle, Ordinal: 0, Text: title})
	}

	pathText := strings.TrimSpace(doc.SearchPathText())
	if pathText != "" && !strings.EqualFold(pathText, title) {
		chunks = append(chunks, Chunk{Field: ChunkFieldPath, Ordinal: 0, Text: pathText})
	}

	tagText := strings.TrimSpace(strings.Join(cleanTags(doc.Tags), " "))
	if tagText != "" {
		chunks = append(chunks, Chunk{Field: ChunkFieldTags, Ordinal: 0, Text: tagText})
	}

	ordinal := 0
	for _, paragraph := range splitParagraphs(doc.Body) {
		for _, chunkText := range splitLongTextForEmbedding(paragraph) {
			chunks = append(chunks, Chunk{Field: ChunkFieldBody, Ordinal: ordinal, Text: chunkText})
			ordinal++
		}
	}

	return chunks
}

func ReplaceNoteIndex(db *sql.DB, embedder llm.Embedder, doc Document) (int, error) {
	return ReplaceNoteIndexContext(context.Background(), db, embedder, doc)
}

// ReplaceNoteIndexContext is the ctx-aware variant of ReplaceNoteIndex.
// Embeddings go through llm.GenerateEmbeddingContext, which uses the
// embedder's context-aware method when it implements llm.ContextEmbedder
// (the production clients do: canceling ctx aborts the in-flight HTTP
// request) and falls back to the plain Embedder method otherwise. ctx is
// additionally checked before and after each embedding call and before the
// write transaction opens, so a run that is canceled or times out
// mid-indexing stops embedding further chunks and never writes a partial
// index — the previous index (if any) stays untouched because the
// delete+insert only happens inside the final transaction.
func ReplaceNoteIndexContext(ctx context.Context, db *sql.DB, embedder llm.Embedder, doc Document) (int, error) {
	release := llm.BeginBackendUse(embedder)
	defer release()

	chunks := BuildChunks(doc)
	indexed := make([]struct {
		Chunk
		VecJSON string
	}, 0, len(chunks))

	for _, chunk := range chunks {
		text := strings.TrimSpace(chunk.Text)
		if text == "" {
			continue
		}
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		vec, err := llm.GenerateEmbeddingContext(ctx, embedder, text)
		if err != nil {
			return 0, fmt.Errorf("embed %s chunk %d: %w", chunk.Field, chunk.Ordinal, err)
		}
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		indexed = append(indexed, struct {
			Chunk
			VecJSON string
		}{
			Chunk:   chunk,
			VecJSON: llm.EmbeddingToJSON(vec),
		})
	}

	if err := ctx.Err(); err != nil {
		return 0, err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()

	if err := deleteNoteIndexTx(ctx, tx, doc.NoteID); err != nil {
		return 0, err
	}

	for _, item := range indexed {
		res, err := tx.ExecContext(ctx,
			`INSERT INTO `+ChunkTableName+`(note_id, field, ordinal, content) VALUES (?, ?, ?, ?)`,
			doc.NoteID,
			item.Field,
			item.Ordinal,
			item.Text,
		)
		if err != nil {
			return 0, fmt.Errorf("insert %s chunk %d: %w", item.Field, item.Ordinal, err)
		}
		chunkID, err := res.LastInsertId()
		if err != nil {
			return 0, fmt.Errorf("resolve chunk id: %w", err)
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO `+VecTableName+`(rowid, `+VecColumnName+`) VALUES (?, ?)`,
			chunkID,
			item.VecJSON,
		); err != nil {
			return 0, fmt.Errorf("insert vector for %s chunk %d: %w", item.Field, item.Ordinal, err)
		}
	}

	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return len(indexed), nil
}

func DeleteNoteIndex(db *sql.DB, noteID int64) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := deleteNoteIndexTx(context.Background(), tx, noteID); err != nil {
		return err
	}
	return tx.Commit()
}

func deleteNoteIndexTx(ctx context.Context, tx *sql.Tx, noteID int64) error {
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM `+VecTableName+` WHERE rowid IN (SELECT id FROM `+ChunkTableName+` WHERE note_id = ?)`,
		noteID,
	); err != nil {
		return fmt.Errorf("delete vectors: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM `+ChunkTableName+` WHERE note_id = ?`, noteID); err != nil {
		return fmt.Errorf("delete chunks: %w", err)
	}
	return nil
}

func loadTags(db *sql.DB, noteID int64) ([]string, error) {
	return loadTagsContext(context.Background(), db, noteID)
}

func loadTagsContext(ctx context.Context, db *sql.DB, noteID int64) ([]string, error) {
	rows, err := db.QueryContext(ctx, `
		SELECT tag_name
		FROM (
			SELECT DISTINCT t.name AS tag_name
			FROM tags t
			JOIN tags_refs tr ON tr.tag_id = t.id
			WHERE tr.note_id = ?
			UNION
			SELECT DISTINCT t.name AS tag_name
			FROM tags t
			JOIN auto_tags_refs atr ON atr.tag_id = t.id
			WHERE atr.note_id = ?
		)
		ORDER BY tag_name
	`, noteID, noteID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var tags []string
	for rows.Next() {
		var tag string
		if err := rows.Scan(&tag); err != nil {
			return nil, err
		}
		tag = strings.TrimSpace(tag)
		if tag != "" {
			tags = append(tags, tag)
		}
	}
	return tags, rows.Err()
}

func cleanTags(tags []string) []string {
	seen := make(map[string]bool, len(tags))
	out := make([]string, 0, len(tags))
	for _, tag := range tags {
		tag = strings.TrimSpace(tag)
		if tag == "" || seen[tag] {
			continue
		}
		seen[tag] = true
		out = append(out, tag)
	}
	return out
}

func splitParagraphs(body string) []string {
	normalized := strings.ReplaceAll(body, "\r\n", "\n")
	normalized = strings.ReplaceAll(normalized, "\r", "\n")
	parts := strings.Split(normalized, "\n\n")
	paragraphs := make([]string, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		paragraphs = append(paragraphs, part)
	}
	return paragraphs
}

func splitLongTextForEmbedding(text string) []string {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil
	}
	budget := llm.MaxEmbeddingChars()
	if budget <= 0 {
		// Degenerate budget (nothing else validated it): split into one
		// chunk instead of panicking on the division below.
		return []string{text}
	}
	if utf8.RuneCountInString(text) <= budget {
		return []string{text}
	}

	runes := []rune(text)
	chunks := make([]string, 0, len(runes)/budget+1)
	start := 0
	for start < len(runes) {
		end := start + budget
		if end >= len(runes) {
			chunk := strings.TrimSpace(string(runes[start:]))
			if chunk != "" {
				chunks = append(chunks, chunk)
			}
			break
		}

		split := end
		for i := end; i > start+budget/2; i-- {
			if unicode.IsSpace(runes[i-1]) {
				split = i
				break
			}
		}
		chunk := strings.TrimSpace(string(runes[start:split]))
		if chunk == "" {
			split = end
			chunk = strings.TrimSpace(string(runes[start:split]))
		}
		if chunk != "" {
			chunks = append(chunks, chunk)
		}
		start = split
		for start < len(runes) && unicode.IsSpace(runes[start]) {
			start++
		}
	}
	return chunks
}
