package observer

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"time"
)

// A checkpoint is a complete v6 snapshot, still readable by older clients.
// Between checkpoints append one complete, classified turn per line. No
// asynchronous write queue is lost when Windows terminates a background proxy.
const (
	checkpointEvery = 64
	maxEntrySize    = 32 << 10
)

type stateDisk struct {
	checkpoint string
	entries    int
	readOnly   bool
	tail       *os.File
}

type checkpointFile struct {
	StateSnapshot
	Checkpoint string `json:"checkpoint,omitempty"`
	// The pre-1.7.3 default was changes_only=true. This marker separates
	// old defaults from users explicitly choosing that policy after upgrade.
	// Version 2 also records one pending recovery per affected account.
	ReplyPolicyVersion int `json:"reply_policy_version,omitempty"`
}

type turnEntry struct {
	Checkpoint string     `json:"checkpoint"`
	Record     TurnRecord `json:"record"`
}

func LoadSnapshot(path string) (*StateSnapshot, error) {
	if path == "" {
		return nil, os.ErrNotExist
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var disk checkpointFile
	if err = json.Unmarshal(raw, &disk); err != nil {
		return nil, err
	}
	if disk.Version > 6 || disk.Version < 0 || (disk.Version == 0 && disk.RecentTurns == nil && disk.Accounts == nil) {
		return nil, errors.New("unsupported state file")
	}
	if disk.ReplyPolicyVersion == 0 {
		disk.ChangesOnly = false
	}
	s := &StateStore{snapshot: disk.StateSnapshot}
	s.ensureMapsLocked()
	if s.snapshot.RecentTurns == nil {
		s.snapshot.RecentTurns = []TurnRecord{}
	}
	if disk.Checkpoint != "" {
		if err = s.replay(path+".turns", disk.Checkpoint); err != nil {
			return nil, err
		}
	}
	if disk.ReplyPolicyVersion < 2 {
		// Old journals never recorded a recovery delivery. Carry only a
		// downgrade still active at upgrade, never an already ended one.
		for _, a := range s.snapshot.Accounts {
			if a == nil {
				continue
			}
			a.RecoveryPendingAt = ""
			if last := lastEvaluation(a); s.snapshot.Version == 6 && !s.snapshot.RoutePending && !s.snapshot.InlineAlertsDisabled && !a.Retesting && last.downgraded() {
				a.RecoveryPendingAt = last.Timestamp
			}
		}
	}
	return &s.snapshot, nil
}

func (s *StateStore) replay(path, checkpoint string) error {
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	const limit = checkpointEvery * maxEntrySize
	buf, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return err
	}
	if len(buf) > limit {
		return errors.New("oversized history tail")
	}
	for len(buf) > 0 {
		line, rest, ok := bytes.Cut(buf, []byte{'\n'})
		if !ok {
			break
		} // Abrupt shutdown in the middle of the final append.
		buf = rest
		var e turnEntry
		if err = json.Unmarshal(line, &e); err != nil {
			return err
		}
		// Crash between replacing a checkpoint and removing its old tail.
		// Replaying that old tail would duplicate turns or undo Clear.
		if e.Checkpoint != checkpoint {
			continue
		}
		r := e.Record
		stamp, err := time.Parse(time.RFC3339, r.Timestamp)
		if err != nil || r.AccountKey == "" || r.Verdict == "" {
			return errors.New("invalid history entry")
		}
		acct := s.getOrCreateAccountLocked(r.AccountKey)
		prev := lastEvaluation(acct)
		s.applyRecordLocked(acct, prev, sameWindow(prev, r, stamp), r)
	}
	return nil
}

// Close releases the unbuffered append handle. Each turn has already been
// written to the OS before it becomes visible to the client.
func (s *StateStore) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.disk.closeTail()
}

func (d *stateDisk) closeTail() error {
	if d.tail == nil {
		return nil
	}
	f := d.tail
	d.tail = nil
	return f.Close()
}

func (s *StateStore) persistTurnLocked(r TurnRecord) {
	if s.path == "" || s.disk.checkpoint == "" || s.disk.entries >= checkpointEvery-1 {
		_ = s.persistLocked()
		return
	}
	data, err := json.Marshal(turnEntry{Checkpoint: s.disk.checkpoint, Record: r})
	if err == nil && len(data) < maxEntrySize {
		if s.disk.tail == nil {
			s.disk.tail, err = os.OpenFile(s.path+".turns", os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0600)
		}
		if err == nil {
			if _, err = s.disk.tail.Write(append(data, '\n')); err == nil {
				s.disk.entries++
				s.invalidateLocked()
				return
			}
		}
	}
	// Repair a possible short append by replacing the checkpoint. Never
	// append another record to the tail until this replacement succeeds.
	_ = s.persistLocked()
}

func (s *StateStore) persistLocked() (err error) {
	s.invalidateLocked()
	if s.path == "" {
		return nil
	}
	if s.disk.readOnly {
		s.snapshot.StorageIssue = "历史文件无法读取，已保留原文件。本次记录仅在内存中，修复文件后请重启代理。"
		return errors.New("history is read-only")
	}
	_ = s.disk.closeTail()
	s.disk = stateDisk{}
	s.snapshot.StorageIssue = ""
	defer func() {
		if err != nil {
			s.snapshot.StorageIssue = "本地记录保存失败。对话仍可继续，请检查磁盘空间和写入权限。"
		}
	}()
	if err = os.MkdirAll(filepath.Dir(s.path), 0700); err != nil {
		return err
	}
	id := rand.Text()
	raw, err := json.Marshal(checkpointFile{StateSnapshot: s.snapshot, Checkpoint: id, ReplyPolicyVersion: 2})
	if err != nil {
		return err
	}
	if err = replaceStateFile(s.path, raw); err != nil {
		return err
	}
	if err = os.Remove(s.path + ".turns"); err != nil && !os.IsNotExist(err) {
		return err
	}
	s.disk.checkpoint = id
	return nil
}

func replaceStateFile(path string, raw []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer func() {
		if tmp != "" {
			_ = os.Remove(tmp)
		}
	}()
	_, err = f.Write(raw)
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	// A Windows reader can briefly deny replacement.
	for attempt := 0; ; attempt++ {
		if err = os.Rename(tmp, path); err == nil {
			tmp = ""
			return nil
		}
		if runtime.GOOS != "windows" || attempt >= 4 {
			return fmt.Errorf("replace history: %w", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
