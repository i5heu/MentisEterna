package config

import (
	"path/filepath"
	"testing"

	"github.com/BurntSushi/toml"
	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
)

// TestDefaultTemplateMatchesBuiltInDefaults prevents the documented template
// from silently acquiring production overrides, private endpoint addresses, or
// example infrastructure that a user would enable by copying it.
func TestDefaultTemplateMatchesBuiltInDefaults(t *testing.T) {
	path := filepath.Join("..", "..", "config.default.toml")
	got := DefaultConfig()
	if _, err := toml.DecodeFile(path, &got); err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}
	want := DefaultConfig()
	if diff := cmp.Diff(want, got, cmpopts.EquateEmpty()); diff != "" {
		t.Errorf("config.default.toml drifted from DefaultConfig() (-want +got):\n%s", diff)
	}
}
