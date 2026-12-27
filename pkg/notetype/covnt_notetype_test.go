package notetype_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/i5heu/MentisEterna/pkg/notetype"
)

// Tests for the pkg/notetype root package: registry, manifest/capability
// validation, capability helpers, manifest listing and error types.

func TestCovntRegisterAndRegistry(t *testing.T) {
	p := covntNewBase("covntreg")
	covntRegister(t, p)

	got, ok := notetype.Registry["covntreg"]
	if !ok {
		t.Fatal("plugin not present in registry after Register")
	}
	if got != p {
		t.Fatal("registry entry is not the registered instance")
	}

	// Re-registering the same ID replaces the entry.
	replacement := covntNewBase("covntreg")
	notetype.Register(replacement)
	if notetype.Registry["covntreg"] != replacement {
		t.Fatal("expected re-registration to replace the registry entry")
	}
}

func TestCovntValidatePluginValid(t *testing.T) {
	t.Run("minimal base plugin", func(t *testing.T) {
		if err := notetype.ValidatePlugin(covntNewBase("covntvalidbase")); err != nil {
			t.Fatalf("expected valid base plugin, got %v", err)
		}
	})

	t.Run("full capabilities declared and implemented", func(t *testing.T) {
		p := &covntFull{covntBase: *covntNewBase("covntvalidfull")}
		p.manifest.HasConfig = true
		p.manifest.HasView = true
		p.manifest.HasActions = true
		p.manifest.Actions = []notetype.ActionMeta{{ID: "a", Label: "A", RefreshStrategy: "none"}}
		p.manifest.Editor = notetype.EditorMeta{Mode: "schema", Schema: json.RawMessage(`{"type":"object"}`)}
		if err := notetype.ValidatePlugin(p); err != nil {
			t.Fatalf("expected valid full plugin, got %v", err)
		}
	})
}

func TestCovntValidatePluginCapabilityMismatch(t *testing.T) {
	// Each case mutates the manifest directly on the concrete fake so the
	// optional capability interfaces stay exactly as the fake implements
	// them (embedding a Plugin interface would hide them).
	t.Run("HasConfig without ConfigValidator", func(t *testing.T) {
		p := covntNewBase("covntc1")
		p.manifest.HasConfig = true
		err := notetype.ValidatePlugin(p)
		if err == nil || !strings.Contains(err.Error(), "ConfigValidator") {
			t.Fatalf("expected ConfigValidator error, got %v", err)
		}
	})

	t.Run("HasConfig without ConfigSaver", func(t *testing.T) {
		p := &covntValidator{covntBase: *covntNewBase("covntc2")}
		p.manifest.HasConfig = true
		err := notetype.ValidatePlugin(p)
		if err == nil || !strings.Contains(err.Error(), "ConfigSaver") {
			t.Fatalf("expected ConfigSaver error, got %v", err)
		}
	})

	t.Run("HasConfig without ConfigLoader", func(t *testing.T) {
		p := &covntValidatorSaver{covntBase: *covntNewBase("covntc3")}
		p.manifest.HasConfig = true
		err := notetype.ValidatePlugin(p)
		if err == nil || !strings.Contains(err.Error(), "ConfigLoader") {
			t.Fatalf("expected ConfigLoader error, got %v", err)
		}
	})

	t.Run("HasView without ViewBuilder", func(t *testing.T) {
		p := covntNewBase("covntc4")
		p.manifest.HasView = true
		err := notetype.ValidatePlugin(p)
		if err == nil || !strings.Contains(err.Error(), "ViewBuilder") {
			t.Fatalf("expected ViewBuilder error, got %v", err)
		}
	})

	t.Run("HasActions without ActionHandler", func(t *testing.T) {
		p := covntNewBase("covntc5")
		p.manifest.HasActions = true
		p.manifest.Actions = []notetype.ActionMeta{{ID: "a", Label: "A"}}
		err := notetype.ValidatePlugin(p)
		if err == nil || !strings.Contains(err.Error(), "ActionHandler") {
			t.Fatalf("expected ActionHandler error, got %v", err)
		}
	})

	t.Run("HasActions with empty Actions list", func(t *testing.T) {
		p := &covntActions{covntBase: *covntNewBase("covntc6")}
		p.manifest.HasActions = true
		p.manifest.Actions = nil
		err := notetype.ValidatePlugin(p)
		if err == nil || !strings.Contains(err.Error(), "Actions list is empty") {
			t.Fatalf("expected empty-actions error, got %v", err)
		}
	})

	t.Run("Actions declared but HasActions false", func(t *testing.T) {
		p := &covntActions{covntBase: *covntNewBase("covntc7")}
		p.manifest.HasActions = false
		p.manifest.Actions = []notetype.ActionMeta{{ID: "a", Label: "A"}}
		err := notetype.ValidatePlugin(p)
		if err == nil || !strings.Contains(err.Error(), "HasActions=false but Actions list is non-empty") {
			t.Fatalf("expected HasActions mismatch error, got %v", err)
		}
	})

	t.Run("schema editor mode without schema", func(t *testing.T) {
		p := covntNewBase("covntc8")
		p.manifest.Editor = notetype.EditorMeta{Mode: "schema"}
		err := notetype.ValidatePlugin(p)
		if err == nil || !strings.Contains(err.Error(), "Editor.Schema is empty") {
			t.Fatalf("expected schema error, got %v", err)
		}
	})

	t.Run("error names the plugin ID", func(t *testing.T) {
		p := covntNewBase("covntc9")
		p.manifest.HasView = true
		err := notetype.ValidatePlugin(p)
		if err == nil {
			t.Fatal("expected error, got nil")
		}
		if !strings.Contains(err.Error(), `plugin "covntc9"`) {
			t.Fatalf("error %q does not name the plugin ID", err.Error())
		}
	})
}

func TestCovntCapabilityHelpers(t *testing.T) {
	base := covntNewBase("covntcap0")
	validatorOnly := &covntValidator{covntBase: *covntNewBase("covntcap1")}
	saverOnly := &covntSaver{covntBase: *covntNewBase("covntcap2")}
	validatorSaver := &covntValidatorSaver{covntBase: *covntNewBase("covntcap3")}
	fullConfig := &covntFullConfig{covntBase: *covntNewBase("covntcap4")}
	view := &covntView{covntBase: *covntNewBase("covntcap5")}
	actions := &covntActions{covntBase: *covntNewBase("covntcap6")}

	// HasConfig requires BOTH ConfigValidator and ConfigSaver.
	if notetype.HasConfig(base) {
		t.Error("HasConfig(base) = true, want false")
	}
	if notetype.HasConfig(validatorOnly) {
		t.Error("HasConfig(validatorOnly) = true, want false")
	}
	if notetype.HasConfig(saverOnly) {
		t.Error("HasConfig(saverOnly) = true, want false")
	}
	if !notetype.HasConfig(validatorSaver) {
		t.Error("HasConfig(validatorSaver) = false, want true")
	}
	if !notetype.HasConfig(fullConfig) {
		t.Error("HasConfig(fullConfig) = false, want true")
	}

	// HasView requires ViewBuilder.
	if notetype.HasView(base) {
		t.Error("HasView(base) = true, want false")
	}
	if !notetype.HasView(view) {
		t.Error("HasView(view) = false, want true")
	}

	// HasActions requires ActionHandler.
	if notetype.HasActions(base) {
		t.Error("HasActions(base) = true, want false")
	}
	if !notetype.HasActions(actions) {
		t.Error("HasActions(actions) = false, want true")
	}
}

func TestCovntListManifests(t *testing.T) {
	t.Run("empty registry", func(t *testing.T) {
		manifests := notetype.ListManifests()
		if len(manifests) != 0 {
			t.Fatalf("expected no manifests with empty registry, got %d", len(manifests))
		}
	})

	t.Run("sorted by SortOrder then Label then ID", func(t *testing.T) {
		mk := func(id, label string, sortOrder int) *covntBase {
			p := covntNewBase(id)
			p.manifest.Label = label
			p.manifest.SortOrder = sortOrder
			return p
		}
		pB := mk("covnt_b", "B", 2)
		pZ := mk("covnt_z", "Z", 1)
		pA2 := mk("covnt_a2", "A", 1)
		pA1 := mk("covnt_a1", "A", 1)
		for _, p := range []*covntBase{pB, pZ, pA2, pA1} {
			covntRegister(t, p)
		}

		manifests := notetype.ListManifests()
		got := make([]string, 0, len(manifests))
		for _, m := range manifests {
			got = append(got, m.ID)
		}
		want := []string{"covnt_a1", "covnt_a2", "covnt_z", "covnt_b"}
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Fatalf("manifest order = %v, want %v", got, want)
		}

		// The returned slice is freshly allocated: mutating it must not
		// affect subsequent calls.
		manifests[0].ID = "mutated"
		again := notetype.ListManifests()
		if again[0].ID != "covnt_a1" {
			t.Fatalf("ListManifests returned a shared slice: first ID = %q", again[0].ID)
		}
	})
}

func TestCovntBadRequestError(t *testing.T) {
	err := &notetype.BadRequestError{Message: "covnt bad input"}
	if err.Error() != "covnt bad input" {
		t.Fatalf("Error() = %q, want %q", err.Error(), "covnt bad input")
	}

	// Nil receiver must not panic and reports the generic message.
	var nilErr *notetype.BadRequestError
	if nilErr.Error() != "bad request" {
		t.Fatalf("nil Error() = %q, want %q", nilErr.Error(), "bad request")
	}

	// errors.As must unwrap to *BadRequestError for the server's 400 mapping.
	var target *notetype.BadRequestError
	if !errors.As(error(err), &target) || target.Message != "covnt bad input" {
		t.Fatal("errors.As did not unwrap *BadRequestError")
	}
}

func TestCovntErrUnknownAction(t *testing.T) {
	if notetype.ErrUnknownAction == nil {
		t.Fatal("ErrUnknownAction is nil")
	}
	if notetype.ErrUnknownAction.Error() != "unknown action" {
		t.Fatalf("ErrUnknownAction = %q", notetype.ErrUnknownAction.Error())
	}
	if !errors.Is(notetype.ErrUnknownAction, notetype.ErrUnknownAction) {
		t.Fatal("errors.Is(ErrUnknownAction, ErrUnknownAction) = false")
	}
}
