package media

// Edge-case tests for refs.go beyond refs_test.go.

import (
	"reflect"
	"testing"
)

func TestCovmediaExtractReferencedFileIDsEdgeCases(t *testing.T) {
	tests := []struct {
		name string
		body string
		want []int64
	}{
		{
			name: "id overflowing int64 is skipped",
			body: `[huge](/file/1/99999999999999999999999999)`,
			want: nil,
		},
		{
			name: "leading zeros parse",
			body: `[pad](/file/1/007)`,
			want: []int64{7},
		},
		{
			name: "first-seen order preserved with dedup",
			body: `/file/1/5 then /file/1/3 then /file/1/5 again`,
			want: []int64{5, 3},
		},
		{
			name: "reference at end of string without closing paren",
			body: `see /file/1/42`,
			want: []int64{42},
		},
		{
			name: "trailing slash after id",
			body: `[x](/file/1/42/)`,
			want: []int64{42},
		},
		{
			name: "alphanumeric note segment",
			body: `[x](/file/abc123/45)`,
			want: []int64{45},
		},
		{
			name: "overflowing id among valid ones",
			body: `/file/1/99999999999999999999999999 and /file/1/7`,
			want: []int64{7},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ExtractReferencedFileIDs(tt.body)
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("ExtractReferencedFileIDs(%q) = %v, want %v", tt.body, got, tt.want)
			}
		})
	}
}
