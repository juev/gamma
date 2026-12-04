package session

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"syscall"
)

var ErrBranchBusy = errors.New("session branch already has a writer")

// Entry IDs are stable within a branch.
type Entry struct {
	ID   uint64          `json:"id"`
	Kind string          `json:"kind"`
	Data json.RawMessage `json:"data"`
}

// Writer holds the branch's OS lock until Close. Calls are serial.
type Writer struct {
	file   *os.File
	lastID uint64
	failed error
}

// OpenWriter acquires exclusive write access without waiting for another process.
func (s Store) OpenWriter(sessionID, branchID string) (*Writer, error) {
	path, err := s.journalPath(sessionID, branchID)
	if err != nil {
		return nil, err
	}
	file, err := os.OpenFile(path, os.O_RDWR|os.O_APPEND, 0)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = file.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, ErrBranchBusy
		}
		return nil, fmt.Errorf("lock branch: %w", err)
	}
	info, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return nil, err
	}
	lastID, end, err := readJournal(file, info.Size(), 0, nil)
	if err == nil && end != info.Size() {
		err = file.Truncate(end)
	}
	if err != nil {
		_ = file.Close()
		return nil, err
	}
	return &Writer{file: file, lastID: lastID}, nil
}

func (w *Writer) Append(kind string, data any) (uint64, error) {
	if kind == forkEntryKind {
		return 0, errors.New("fork records are written only when creating a branch")
	}
	return w.append(kind, data)
}

func (w *Writer) append(kind string, data any) (uint64, error) {
	if w.failed != nil {
		return 0, w.failed
	}
	if kind == "" {
		return 0, errors.New("journal entry kind must not be empty")
	}
	payload, err := json.Marshal(data)
	if err != nil {
		return 0, err
	}
	entry := Entry{ID: w.lastID + 1, Kind: kind, Data: payload}
	line, err := json.Marshal(entry)
	if err != nil {
		return 0, err
	}
	if _, err := w.file.Write(append(line, '\n')); err != nil {
		w.failed = fmt.Errorf("append to branch: %w", err)
		return 0, w.failed
	}
	if err := w.file.Sync(); err != nil {
		w.failed = fmt.Errorf("sync branch: %w", err)
		return 0, w.failed
	}
	w.lastID = entry.ID
	return entry.ID, nil
}

func (w *Writer) Close() error {
	return w.file.Close()
}

// Read takes a snapshot of the complete records visible when the journal is opened.
func (s Store) Read(sessionID, branchID string) ([]Entry, error) {
	return s.readThrough(sessionID, branchID, 0)
}

func (s Store) readThrough(sessionID, branchID string, through uint64) ([]Entry, error) {
	path, err := s.journalPath(sessionID, branchID)
	if err != nil {
		return nil, err
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	var entries []Entry
	lastID, _, err := readJournal(file, info.Size(), through, func(entry Entry) {
		entries = append(entries, entry)
	})
	if err != nil {
		return nil, err
	}
	if through != 0 && lastID != through {
		return nil, fmt.Errorf("branch %s has no complete entry %d", branchID, through)
	}
	return entries, nil
}

func readJournal(file *os.File, size int64, through uint64, visit func(Entry)) (lastID uint64, end int64, err error) {
	reader := bufio.NewReader(io.NewSectionReader(file, 0, size))
	for {
		line, err := reader.ReadBytes('\n')
		if errors.Is(err, io.EOF) {
			// A crash or a concurrent append can leave an unterminated tail.
			return lastID, end, nil
		}
		if err != nil {
			return 0, 0, err
		}
		var entry Entry
		if err := json.Unmarshal(line, &entry); err != nil {
			return 0, 0, fmt.Errorf("decode journal entry %d: %w", lastID+1, err)
		}
		if entry.ID != lastID+1 || entry.Kind == "" || entry.Data == nil {
			return 0, 0, fmt.Errorf("invalid journal entry %d", lastID+1)
		}
		lastID = entry.ID
		end += int64(len(line))
		if visit != nil {
			visit(entry)
		}
		if lastID == through {
			return lastID, end, nil
		}
	}
}
