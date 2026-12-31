package observer

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func newTestDisk(t *testing.T, path string) *StateStore {
	t.Helper()
	s, err := NewStateStore(path, "127.0.0.1:18765", "https://chatgpt.com/backend-api/codex")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	return s
}

func TestDiskCheckpointsAndReplay(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	s := newTestDisk(t, path)
	s.SetAppVersion("test")
	s.SetAlertPolicy(true)
	for i := 0; i < checkpointEvery*3+5; i++ {
		rec := benchmarkRecord((i / 7) % 3)
		rec.Timestamp = time.Now().UTC().Add(-time.Duration(400-i) * time.Second).Format(time.RFC3339)
		if i%7 < 4 {
			rec.Signal = SignalMissing
			rec.SignalValues = 0
		}
		if i%7 == 6 {
			rec.RequestedModel = "gpt-6-mini"
		}
		s.finishReply(rec, true)
		if i == 8 {
			s.SetSimulation("still")
		}
		if i == 18 {
			s.StartRetest()
		}
		if i%15 == 0 || i%checkpointEvery == 0 || i == checkpointEvery*3+4 {
			onDisk, err := LoadSnapshot(path)
			if err != nil {
				t.Fatalf("step %d: %v", i, err)
			}
			got := s.Snapshot()
			if !reflect.DeepEqual(*onDisk, got) {
				t.Fatalf("snapshot changed on replay at %d: totals %d/%d, alerts %s/%s", i, onDisk.TotalObservedTurns, got.TotalObservedTurns, onDisk.LastAlertKind, got.LastAlertKind)
			}
		}
	}
	old, err := os.ReadFile(path + ".turns")
	if err != nil || len(old) == 0 {
		t.Fatalf("journal: %v", err)
	}
	s.Clear()
	if _, err = os.Stat(path + ".turns"); !os.IsNotExist(err) {
		t.Fatal("clear did not remove the journal")
	}
	// Simulate interruption after checkpoint replacement and before unlink.
	if err = os.WriteFile(path+".turns", old, 0600); err != nil {
		t.Fatal(err)
	}
	reopened := newTestDisk(t, path)
	if got := reopened.Snapshot(); got.TotalObservedTurns != 0 || got.AccountCount != 1 || !got.ChangesOnly {
		t.Fatalf("stale turns restored after clear: %+v", got)
	}
}

func TestTruncatedLastAppendDoesNotLoseCompleteTurns(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	s := newTestDisk(t, path)
	for range 3 {
		s.finishReply(benchmarkRecord(0), false)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path+".turns", os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.WriteString(`{"checkpoint":"partial`)
	_ = f.Close()
	if err != nil {
		t.Fatal(err)
	}
	s = newTestDisk(t, path)
	if got := s.Snapshot(); got.StorageIssue != "" || got.TotalObservedTurns != 3 {
		t.Fatal(got)
	}
	s.finishReply(benchmarkRecord(0), false)
	snap, err := LoadSnapshot(path)
	if err != nil || snap.TotalObservedTurns != 4 {
		t.Fatal(err, snap)
	}
}

func TestDamagedStateIsNotOverwritten(t *testing.T) {
	for _, raw := range []string{`{"version":6,`, `null`, `{"version":123}`} {
		path := filepath.Join(t.TempDir(), "state.json")
		if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		s := newTestDisk(t, path)
		s.SetAppVersion("test")
		got := s.Record(benchmarkRecord(1))
		if got.StorageIssue == "" || got.TotalObservedTurns != 1 {
			t.Fatal(got)
		}
		check, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(check, []byte(raw)) {
			t.Fatal("original file replaced", err)
		}
	}
}

func TestRepeatedMissingEveryReplyAndSilentRecovery(t *testing.T) {
	s, _ := NewStateStore("", "", "")
	r := benchmarkRecord(1)
	r.Signal = SignalMissing
	r.SignalValues = 0
	if s.Snapshot().ChangesOnly {
		t.Fatal("new install must alert on every downgraded reply")
	}
	for i := 0; i < 11; i++ {
		got := s.finishReply(r, true)
		if (got != nil) != (i >= 1) || (got != nil && got.text != "\n\n⚠️ **已检测到降智**") {
			t.Fatalf("unexpected notice at %d", i)
		}
	}
	r.Signal = SignalOn
	if got := s.finishReply(r, true); got != nil {
		t.Fatal("default recovery must be silent")
	}
	if s.finishReply(r, true) != nil {
		t.Fatal("duplicate recovery")
	}
}
