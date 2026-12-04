package session

import (
	"os"
	"reflect"
	"testing"
)

func TestForkReadsOnlyItsCapturedPrefixes(t *testing.T) {
	store, meta := newSession(t)
	parent, err := store.OpenWriter(meta.ID, meta.InitialBranchID)
	if err != nil {
		t.Fatal(err)
	}
	appendEvent(t, parent, 1, "shared")
	appendEvent(t, parent, 2, "parent only")

	fork, err := store.Fork(meta.ID, meta.InitialBranchID, 1)
	if err != nil {
		t.Fatal(err)
	}
	entries, err := store.Read(meta.ID, fork)
	if err != nil || len(entries) != 1 || entries[0].Kind != forkEntryKind {
		t.Fatalf("fork copied history instead of referencing it: %v, %v", entries, err)
	}
	child, err := store.OpenWriter(meta.ID, fork)
	if err != nil {
		t.Fatal(err)
	}
	defer child.Close()
	appendEvent(t, child, 2, "child")
	grandchild, err := store.Fork(meta.ID, fork, 2)
	if err != nil {
		t.Fatal(err)
	}
	appendEvent(t, child, 3, "later child")
	appendEvent(t, parent, 3, "later parent")
	if err := parent.Close(); err != nil {
		t.Fatal(err)
	}

	// A later corrupt record is outside the saved parent prefix and must not
	// make either descendant unreadable.
	file, err := os.OpenFile(branchPath(t, store, meta), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, writeErr := file.WriteString("{corrupt}\n")
	closeErr := file.Close()
	if writeErr != nil || closeErr != nil {
		t.Fatalf("append corrupt fixture: %v, %v", writeErr, closeErr)
	}
	history, err := store.History(meta.ID, grandchild)
	if err != nil {
		t.Fatal(err)
	}
	var points []branchPoint
	for _, entry := range history {
		points = append(points, branchPoint{BranchID: entry.BranchID, EntryID: entry.ID})
	}
	want := []branchPoint{{meta.InitialBranchID, 1}, {fork, 2}}
	if !reflect.DeepEqual(points, want) || string(history[0].Data) != `"shared"` || string(history[1].Data) != `"child"` {
		t.Fatalf("unexpected inherited history: %v", history)
	}
}

func TestForkRejectsMissingEntryAndBranchMetadata(t *testing.T) {
	store, meta := newSession(t)
	writer, err := store.OpenWriter(meta.ID, meta.InitialBranchID)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	appendEvent(t, writer, 1, "message")
	if _, err := store.Fork(meta.ID, meta.InitialBranchID, 2); err == nil {
		t.Fatal("missing parent entry was accepted")
	}
	branchID, err := store.Fork(meta.ID, meta.InitialBranchID, 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Fork(meta.ID, branchID, 1); err == nil {
		t.Fatal("branch metadata was accepted as a fork point")
	}
}
