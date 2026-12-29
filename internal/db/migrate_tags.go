package db

import (
	"database/sql"

	internaltags "github.com/i5heu/MentisEterna/internal/tags"
)

func (d *DB) migrateTags() error {
	_, err := d.Exec(`
		CREATE TABLE IF NOT EXISTS tags (
			id   INTEGER PRIMARY KEY AUTOINCREMENT,
			name TEXT    NOT NULL UNIQUE
		);

		CREATE TABLE IF NOT EXISTS tags_refs (
			note_id INTEGER NOT NULL REFERENCES notes(id) ON DELETE CASCADE,
			tag_id  INTEGER NOT NULL REFERENCES tags(id) ON DELETE CASCADE,
			PRIMARY KEY (note_id, tag_id)
		);

		CREATE TABLE IF NOT EXISTS auto_tags_refs (
			note_id    INTEGER NOT NULL REFERENCES notes(id) ON DELETE CASCADE,
			tag_id     INTEGER NOT NULL REFERENCES tags(id) ON DELETE CASCADE,
			created_at DATETIME NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
			PRIMARY KEY (note_id, tag_id)
		);

		CREATE INDEX IF NOT EXISTS idx_tags_name ON tags(name);
		CREATE INDEX IF NOT EXISTS idx_tags_refs_note_id ON tags_refs(note_id);
		CREATE INDEX IF NOT EXISTS idx_tags_refs_tag_id ON tags_refs(tag_id);
		CREATE INDEX IF NOT EXISTS idx_auto_tags_refs_note_id ON auto_tags_refs(note_id);
		CREATE INDEX IF NOT EXISTS idx_auto_tags_refs_tag_id ON auto_tags_refs(tag_id);
	`)
	if err != nil {
		return err
	}
	return d.normalizeTagNames()
}

func (d *DB) normalizeTagNames() error {
	tx, err := d.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	type row struct {
		id   int64
		name string
	}
	rows, err := tx.Query(`SELECT id, name FROM tags ORDER BY id ASC`)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()

	groups := make(map[string][]row)
	var orderedNames []string
	var blankIDs []int64
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.id, &r.name); err != nil {
			return err
		}
		normalized := internaltags.NormalizeName(r.name)
		if normalized == "" {
			blankIDs = append(blankIDs, r.id)
			continue
		}
		if _, exists := groups[normalized]; !exists {
			orderedNames = append(orderedNames, normalized)
		}
		groups[normalized] = append(groups[normalized], r)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}

	for _, id := range blankIDs {
		if err := reassignMergedTagRefs(tx, "tags_refs", id, 0); err != nil {
			return err
		}
		if err := reassignMergedTagRefs(tx, "auto_tags_refs", id, 0); err != nil {
			return err
		}
		if _, err := tx.Exec(`DELETE FROM tags WHERE id = ?`, id); err != nil {
			return err
		}
	}

	for _, normalized := range orderedNames {
		group := groups[normalized]
		canonical := group[0]
		for _, dup := range group[1:] {
			if err := reassignMergedTagRefs(tx, "tags_refs", dup.id, canonical.id); err != nil {
				return err
			}
			if err := reassignMergedTagRefs(tx, "auto_tags_refs", dup.id, canonical.id); err != nil {
				return err
			}
			if _, err := tx.Exec(`DELETE FROM tags WHERE id = ?`, dup.id); err != nil {
				return err
			}
		}
		if canonical.name != normalized {
			if _, err := tx.Exec(`UPDATE tags SET name = ? WHERE id = ?`, normalized, canonical.id); err != nil {
				return err
			}
		}
	}

	return tx.Commit()
}

func reassignMergedTagRefs(tx *sql.Tx, table string, fromTagID, toTagID int64) error {
	if fromTagID <= 0 {
		return nil
	}
	if toTagID > 0 && toTagID != fromTagID {
		if _, err := tx.Exec(
			`INSERT OR IGNORE INTO `+table+` (note_id, tag_id) SELECT note_id, ? FROM `+table+` WHERE tag_id = ?`,
			toTagID,
			fromTagID,
		); err != nil {
			return err
		}
	}
	_, err := tx.Exec(`DELETE FROM `+table+` WHERE tag_id = ?`, fromTagID)
	return err
}
