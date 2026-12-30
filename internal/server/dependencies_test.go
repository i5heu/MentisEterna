package server

import (
	"context"
	"errors"
	"testing"

	"github.com/i5heu/MentisEterna/internal/config"
	"github.com/i5heu/MentisEterna/internal/db"
	"github.com/i5heu/MentisEterna/pkg/notetype"
)

type dependencyIsolationPlugin struct{ id string }

func (p *dependencyIsolationPlugin) ID() string                         { return p.id }
func (p *dependencyIsolationPlugin) InitSchema(notetype.SchemaDB) error { return nil }
func (p *dependencyIsolationPlugin) Manifest() notetype.Manifest {
	return notetype.Manifest{ID: p.id, Label: p.id}
}
func (p *dependencyIsolationPlugin) CronJobs() []notetype.CronJob { return nil }

func TestNewWithDependenciesOwnsConfigAndPluginSnapshot(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Jobs.Workers = 2
	plugins := map[string]notetype.Plugin{
		"dependency_isolation_a": &dependencyIsolationPlugin{id: "dependency_isolation_a"},
	}
	d, err := db.OpenInMemory()
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer func() { _ = d.Close() }()
	s := NewWithDependencies(d, ":0", Dependencies{Config: &cfg, Plugins: plugins})

	cfg.Jobs.Workers = 99
	plugins["dependency_isolation_b"] = &dependencyIsolationPlugin{id: "dependency_isolation_b"}
	if got := s.jobManager.WorkerCount(); got != 2 {
		t.Fatalf("workers changed through caller config: got %d, want 2", got)
	}
	if _, exists := s.pluginRegistry()["dependency_isolation_b"]; exists {
		t.Fatal("server plugin map changed through caller map")
	}
	if _, exists := notetype.Registry["dependency_isolation_a"]; exists {
		t.Fatal("explicit plugin map was installed in the process global registry")
	}

	n, err := s.createNoteCore(context.Background(), createNoteInput{Title: "A", Type: "dependency_isolation_a"})
	if err != nil {
		t.Fatalf("create with injected plugin: %v", err)
	}
	if n.Plugin == nil || n.Plugin.Type != "dependency_isolation_a" {
		t.Fatalf("plugin detail = %#v, want injected type", n.Plugin)
	}

	otherDB, err := db.OpenInMemory()
	if err != nil {
		t.Fatalf("open other db: %v", err)
	}
	defer func() { _ = otherDB.Close() }()
	other := NewWithDependencies(otherDB, ":0", Dependencies{
		Config: &cfg, Plugins: map[string]notetype.Plugin{},
	})
	// §3.24: an unregistered type is refused even against an empty snapshot.
	if _, err := other.createNoteCore(context.Background(), createNoteInput{Title: "B", Type: "dependency_isolation_a"}); err == nil {
		t.Fatal("create with unregistered type succeeded against an empty plugin registry")
	} else {
		var badReq *notetype.BadRequestError
		if !errors.As(err, &badReq) {
			t.Fatalf("create with unregistered type: err = %v, want BadRequestError", err)
		}
	}
	// The synthetic standard type stays creatable and resolves no plugin.
	otherNote, err := other.createNoteCore(context.Background(), createNoteInput{Title: "B", Type: "standard"})
	if err != nil {
		t.Fatalf("create standard with empty plugin registry: %v", err)
	}
	if otherNote.Plugin != nil {
		t.Fatalf("empty registry resolved a plugin: %#v", otherNote.Plugin)
	}
}
