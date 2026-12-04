package session

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStateDirectory(t *testing.T) {
	home, state := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	for _, tt := range []struct {
		name, xdg, base string
	}{
		{"configured", state, state},
		{"default", "", filepath.Join(home, ".local", "state")},
		{"relative XDG path is ignored", "relative", filepath.Join(home, ".local", "state")},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("XDG_STATE_HOME", tt.xdg)
			store, err := NewStore()
			if err != nil {
				t.Fatal(err)
			}
			if want := filepath.Join(tt.base, "gamma", "sessions"); store.root != want {
				t.Fatalf("state directory = %q, want %q", store.root, want)
			}
		})
	}
}

func TestSessionMetadataAndJournalArePrivate(t *testing.T) {
	store, meta := newSession(t)
	if !filepath.IsAbs(meta.Workdir) || meta.CreatedAt.IsZero() {
		t.Fatalf("incomplete metadata: %+v", meta)
	}
	reopened, err := NewStore()
	if err != nil {
		t.Fatal(err)
	}
	saved, err := reopened.Load(meta.ID)
	if err != nil || saved != meta {
		t.Fatalf("loaded session = %+v, %v; want %+v", saved, err, meta)
	}
	sessionDir := filepath.Join(store.root, meta.ID)
	for path, mode := range map[string]os.FileMode{
		store.root: 0700,
		sessionDir: 0700,
		filepath.Join(sessionDir, "session.json"): 0600,
		filepath.Join(sessionDir, "branches"):     0700,
		branchPath(t, store, meta):                0600,
	} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if perm := info.Mode().Perm(); perm&^mode != 0 {
			t.Errorf("%s is too permissive: %o", path, perm)
		}
	}
	if files, err := os.ReadDir(meta.Workdir); err != nil || len(files) != 0 {
		t.Fatalf("working directory was touched: %v, %v", files, err)
	}
}

func TestInvalidIDsCannotAddressFilesOutsideStore(t *testing.T) {
	store, meta := newSession(t)
	for _, id := range []string{"", "..", "/ABSOLUTE", "PARENT/CHILD"} {
		if _, err := store.Load(id); !errors.Is(err, errInvalidID) {
			t.Errorf("Load(%q) = %v", id, err)
		}
		if _, err := store.Fork(id, meta.InitialBranchID, 1); !errors.Is(err, errInvalidID) {
			t.Errorf("Fork(%q) = %v", id, err)
		}
		if _, err := store.Read(id, meta.InitialBranchID); !errors.Is(err, errInvalidID) {
			t.Errorf("Read(%q) = %v", id, err)
		}
		writer, err := store.OpenWriter(meta.ID, id)
		if err == nil {
			_ = writer.Close()
		}
		if !errors.Is(err, errInvalidID) {
			t.Errorf("OpenWriter(%q) = %v", id, err)
		}
	}
}

func TestJournalKeepsIDsAndRepairsIncompleteTail(t *testing.T) {
	store, meta := newSession(t)
	writer, err := store.OpenWriter(meta.ID, meta.InitialBranchID)
	if err != nil {
		t.Fatal(err)
	}
	// Embedded newlines and a payload larger than a default Scanner buffer
	// must still round-trip as one event.
	first := strings.Repeat("файл\n", 20_000)
	appendEvent(t, writer, 1, first)
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}

	f, err := os.OpenFile(branchPath(t, store, meta), os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, writeErr := f.WriteString(`{"id":2,"kind":`)
	closeErr := f.Close()
	if err := errors.Join(writeErr, closeErr); err != nil {
		t.Fatal(err)
	}
	assertEntries(t, store, meta.ID, meta.InitialBranchID, first)

	writer, err = store.OpenWriter(meta.ID, meta.InitialBranchID)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	if _, err := writer.Append("message", make(chan int)); err == nil {
		t.Fatal("invalid payload was accepted")
	}
	appendEvent(t, writer, 2, "second")
	assertEntries(t, store, meta.ID, meta.InitialBranchID, first, "second")
}

func TestJournalRejectsCorruptCompleteRecord(t *testing.T) {
	store, meta := newSession(t)
	path := branchPath(t, store, meta)
	const bad = "{bad}\n"
	if err := os.WriteFile(path, []byte(bad), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Read(meta.ID, meta.InitialBranchID); err == nil {
		t.Fatal("reader ignored a corrupt complete record")
	}
	if writer, err := store.OpenWriter(meta.ID, meta.InitialBranchID); err == nil {
		_ = writer.Close()
		t.Fatal("writer accepted a corrupt complete record")
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != bad {
		t.Fatalf("corrupt record was modified: %q, %v", data, err)
	}
}

func newSession(t *testing.T) (Store, Session) {
	t.Helper()
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	store, err := NewStore()
	if err != nil {
		t.Fatal(err)
	}
	meta, err := store.Create(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return store, meta
}

func branchPath(t *testing.T, store Store, meta Session) string {
	t.Helper()
	path, err := store.journalPath(meta.ID, meta.InitialBranchID)
	if err != nil {
		t.Fatal(err)
	}
	return path
}

func appendEvent(t *testing.T, writer *Writer, wantID uint64, message string) {
	t.Helper()
	got, err := writer.Append("message", message)
	if err != nil || got != wantID {
		t.Fatalf("Append() = %d, %v; want ID %d", got, err, wantID)
	}
}

func assertEntries(t *testing.T, store Store, sessionID, branchID string, messages ...string) {
	t.Helper()
	entries, err := store.Read(sessionID, branchID)
	if err != nil || len(entries) != len(messages) {
		t.Fatalf("read %d entries, %v; want %d", len(entries), err, len(messages))
	}
	for i, entry := range entries {
		var got string
		err := json.Unmarshal(entry.Data, &got)
		if err != nil || entry.ID != uint64(i+1) || entry.Kind != "message" || got != messages[i] {
			t.Fatalf("entry %d did not match the saved message: %v", i+1, err)
		}
	}
}
