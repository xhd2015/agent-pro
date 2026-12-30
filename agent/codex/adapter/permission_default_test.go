package adapter

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

func codexDefaultPermissionAdapter(t *testing.T, home string) *Adapter {
	t.Helper()
	adapter, err := NewFactory().Open(sessiondata.Source{ID: "codex", Runner: RunnerKind, Home: home})
	if err != nil {
		t.Fatal(err)
	}
	return adapter.(*Adapter)
}

// The capability set names all four bits, and the default read answers from the
// home's config.toml when no app-server serves it.
func TestCodexPermissionDefaultReadsConfigAndDeclaresBothBits(t *testing.T) {
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "config.toml"),
		[]byte("approval_policy = \"on-request\"\nsandbox_mode = \"workspace-write\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	a := codexDefaultPermissionAdapter(t, home)
	if caps := a.SupportedPermission(); !caps.DefaultRead || !caps.DefaultWrite {
		t.Fatalf("declared caps = %+v, want both default bits", caps)
	}
	if caps := sessionadapter.PermissionCapabilitiesOf(a); !caps.DefaultRead || !caps.DefaultWrite || !caps.Read || !caps.Write {
		t.Fatalf("caps = %+v", caps)
	}
	read, err := a.PermissionDefault(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if read.Facts.Current != "workspace-write" || !read.Facts.Writable || len(read.Facts.Options) != 3 {
		t.Fatalf("facts = %+v", read.Facts)
	}
}

func TestCodexPermissionDefaultWriteRefusals(t *testing.T) {
	home := t.TempDir()
	a := codexDefaultPermissionAdapter(t, home)
	if _, err := a.SetPermissionDefault(context.Background(), "writable-everywhere", sessiondata.PermissionOptions{}); !errors.Is(err, sessiondata.ErrPermissionPresetUnknown) {
		t.Fatalf("unknown preset = %v, want ErrPermissionPresetUnknown", err)
	}
	// No app-server serves this home and the caller did not allow one to be
	// started: the write is unavailable, not silently skipped.
	if _, err := a.SetPermissionDefault(context.Background(), "read-only", sessiondata.PermissionOptions{}); !errors.Is(err, sessiondata.ErrPermissionUnavailable) {
		t.Fatalf("write without a service = %v, want ErrPermissionUnavailable", err)
	}
}
