// Package session stores local session metadata and per-branch journals.
package session

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

var errInvalidID = errors.New("invalid session or branch ID")

type Store struct {
	root string
}

type Session struct {
	ID              string    `json:"id"`
	InitialBranchID string    `json:"initial_branch_id"`
	Workdir         string    `json:"workdir"`
	CreatedAt       time.Time `json:"created_at"`
}

func NewStore() (Store, error) {
	state := os.Getenv("XDG_STATE_HOME")
	if !filepath.IsAbs(state) {
		home, err := os.UserHomeDir()
		if err != nil {
			return Store{}, err
		}
		if !filepath.IsAbs(home) {
			return Store{}, errors.New("home directory must be absolute")
		}
		state = filepath.Join(home, ".local", "state")
	}
	return Store{root: filepath.Join(state, "gamma", "sessions")}, nil
}

func (s Store) Create(workdir string) (Session, error) {
	dir, err := filepath.Abs(workdir)
	if err != nil {
		return Session{}, err
	}
	meta := Session{
		ID: rand.Text(), InitialBranchID: rand.Text(), Workdir: dir, CreatedAt: time.Now().UTC(),
	}
	data, err := json.Marshal(meta)
	if err != nil {
		return Session{}, err
	}
	if err := os.MkdirAll(s.root, 0700); err != nil {
		return Session{}, err
	}
	staging, err := os.MkdirTemp(s.root, ".new-session-")
	if err != nil {
		return Session{}, err
	}
	defer func() { _ = os.RemoveAll(staging) }()
	branches := filepath.Join(staging, "branches")
	if err := os.Mkdir(branches, 0700); err != nil {
		return Session{}, err
	}
	if err := createJournal(filepath.Join(branches, meta.InitialBranchID+".jsonl")); err != nil {
		return Session{}, err
	}
	if err := os.WriteFile(filepath.Join(staging, "session.json"), data, 0600); err != nil {
		return Session{}, err
	}
	if err := os.Rename(staging, filepath.Join(s.root, meta.ID)); err != nil {
		return Session{}, err
	}
	return meta, nil
}

func (s Store) Load(id string) (Session, error) {
	if !validID(id) {
		return Session{}, errInvalidID
	}
	data, err := os.ReadFile(filepath.Join(s.root, id, "session.json"))
	if err != nil {
		return Session{}, err
	}
	var meta Session
	if err := json.Unmarshal(data, &meta); err != nil {
		return Session{}, fmt.Errorf("decode session: %w", err)
	}
	if meta.ID != id || !validID(meta.InitialBranchID) {
		return Session{}, errors.New("invalid session metadata")
	}
	return meta, nil
}

func (s Store) CreateBranch(sessionID string) (string, error) {
	id := rand.Text()
	path, err := s.journalPath(sessionID, id)
	if err != nil {
		return "", err
	}
	if err := createJournal(path); err != nil {
		return "", err
	}
	return id, nil
}

func (s Store) journalPath(sessionID, branchID string) (string, error) {
	if !validID(sessionID) || !validID(branchID) {
		return "", errInvalidID
	}
	return filepath.Join(s.root, sessionID, "branches", branchID+".jsonl"), nil
}

func createJournal(path string) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	return file.Close()
}

func validID(id string) bool {
	return id != "" && strings.IndexFunc(id, func(r rune) bool {
		return !(r >= 'A' && r <= 'Z' || r >= '2' && r <= '7')
	}) == -1
}
