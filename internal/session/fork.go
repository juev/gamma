package session

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

const forkEntryKind = "fork"

type branchPoint struct {
	BranchID string `json:"branch_id"`
	EntryID  uint64 `json:"entry_id"`
}

// HistoryEntry identifies the journal an entry came from.
type HistoryEntry struct {
	BranchID string `json:"branch_id"`
	Entry
}

// Fork publishes a branch with a reference to a complete parent record.
// The parent journal can still have an active writer.
func (s Store) Fork(sessionID, parentID string, entryID uint64) (string, error) {
	if entryID == 0 {
		return "", errors.New("a fork requires a parent entry")
	}
	entries, err := s.readThrough(sessionID, parentID, entryID)
	if err != nil {
		return "", err
	}
	if entries[len(entries)-1].Kind == forkEntryKind {
		return "", errors.New("fork metadata is not a history event")
	}
	id := rand.Text()
	path, err := s.journalPath(sessionID, id)
	if err != nil {
		return "", err
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".new-branch-")
	if err != nil {
		return "", err
	}
	defer os.Remove(file.Name())
	writer := Writer{file: file}
	_, writeErr := writer.append(forkEntryKind, branchPoint{BranchID: parentID, EntryID: entryID})
	if err := errors.Join(writeErr, writer.Close()); err != nil {
		return "", err
	}
	if err := os.Link(file.Name(), path); err != nil {
		return "", err
	}
	return id, nil
}

// History reads each ancestor only through the entry captured when it was forked.
func (s Store) History(sessionID, branchID string) ([]HistoryEntry, error) {
	type segment struct {
		branchID string
		entries  []Entry
	}
	var lineage []segment
	seen := make(map[string]bool)
	point := branchPoint{BranchID: branchID}
	for {
		if seen[point.BranchID] {
			return nil, errors.New("session branch ancestry contains a cycle")
		}
		seen[point.BranchID] = true
		entries, err := s.readThrough(sessionID, point.BranchID, point.EntryID)
		if err != nil {
			return nil, err
		}
		if len(entries) == 0 || entries[0].Kind != forkEntryKind {
			lineage = append(lineage, segment{point.BranchID, entries})
			break
		}
		if point.EntryID == 1 {
			return nil, errors.New("fork references branch metadata")
		}
		header := entries[0]
		lineage = append(lineage, segment{point.BranchID, entries[1:]})
		var parent branchPoint
		if err := json.Unmarshal(header.Data, &parent); err != nil {
			return nil, fmt.Errorf("decode branch parent: %w", err)
		}
		if parent.EntryID == 0 {
			return nil, errors.New("invalid fork entry ID")
		}
		point = parent
	}
	var history []HistoryEntry
	for i := len(lineage) - 1; i >= 0; i-- {
		for _, entry := range lineage[i].entries {
			history = append(history, HistoryEntry{BranchID: lineage[i].branchID, Entry: entry})
		}
	}
	return history, nil
}
