package models

import (
	"os"
	"path/filepath"
	"testing"
)

func TestListEmptyHomeStillOffersAliases(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	cat, err := List(home)
	if err != nil {
		t.Fatal(err)
	}
	if cat.FromSettings || cat.Default != "" {
		t.Fatalf("empty home: %+v", cat)
	}
	if len(cat.Models) != 3 {
		t.Fatalf("Models=%+v", cat.Models)
	}
	for i, id := range NativeAliases {
		if cat.Models[i].ID != id || cat.Models[i].Source != "builtin" {
			t.Fatalf("Models[%d]=%+v", i, cat.Models[i])
		}
	}
}

func TestListSettingsDefaultIsAliasNotDuplicated(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, DefaultSettingsFile), []byte(`{"model":"sonnet"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	cat, err := List(home)
	if err != nil {
		t.Fatal(err)
	}
	if !cat.FromSettings || cat.Default != "sonnet" {
		t.Fatalf("catalog=%+v", cat)
	}
	if len(cat.Models) != 3 {
		t.Fatalf("sonnet duplicated: %+v", cat.Models)
	}
}

func TestListSettingsModelOutsideAliasesIsAppended(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, DefaultSettingsFile), []byte(`{"model":"claude-sonnet-4-5"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	cat, err := List(home)
	if err != nil {
		t.Fatal(err)
	}
	if cat.Default != "claude-sonnet-4-5" {
		t.Fatalf("Default=%q", cat.Default)
	}
	last := cat.Models[len(cat.Models)-1]
	if last.ID != "claude-sonnet-4-5" || last.Source != DefaultSettingsFile {
		t.Fatalf("extra=%+v", last)
	}
}

func TestListInvalidSettingsIsError(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, DefaultSettingsFile), []byte(`{`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := List(home); err == nil {
		t.Fatal("expected parse error")
	}
}

func TestDefaultHomeUsesCLAUDEHOME(t *testing.T) {
	t.Setenv("CLAUDE_HOME", "/tmp/claude-home-fixture")
	if got := DefaultHome(); got != "/tmp/claude-home-fixture" {
		t.Fatalf("DefaultHome=%q", got)
	}
}
