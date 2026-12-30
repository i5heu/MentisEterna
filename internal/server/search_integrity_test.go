package server

import (
	"errors"
	"testing"
)

func TestMergeAttachmentSearchHitsAllowlistsIdentifiers(t *testing.T) {
	cases := map[string]struct {
		table  string
		column string
	}{
		// Table names cannot be parameters, so an arbitrary table must never
		// reach fmt.Sprintf even when it looks like a legitimate missing table.
		"unknown table": {table: "vss_other", column: "ocr_embedding"},
		// A valid table paired with an arbitrary column is equally unsafe.
		"unknown column": {table: "vss_files_ocr", column: "stt_embedding"},
		// Injection-shaped input is rejected by the same allowlist rather than
		// being quoted insufficiently or concatenated into the query.
		"injection shaped table":  {table: "vss_files_ocr; DROP TABLE notes; --", column: "ocr_embedding"},
		"injection shaped column": {table: "vss_files_ocr", column: "ocr_embedding MATCH ?; DROP TABLE notes; --"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			s := newTestServer(t)
			scores := map[int64]*noteSearchScore{}
			err := s.mergeAttachmentSearchHits(scores, "[]", tc.table, tc.column, nil)
			if !errors.Is(err, errInvalidAttachmentSearchIdentifier) {
				t.Fatalf("error = %v, want errInvalidAttachmentSearchIdentifier", err)
			}
			if len(scores) != 0 {
				t.Fatalf("rejected identifier changed scores: %v", scores)
			}
		})
	}
}
