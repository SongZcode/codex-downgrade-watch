package observer

import "testing"

func TestPreviousRouteCannotClaimNotification(t *testing.T) {
	s, _ := NewStateStore("", "", "")
	defer s.Close()
	s.SelectRoute("a", "gen-a", "https://a.example/v1", false)
	previous := benchmarkRecord(1)
	previous.routeID = "gen-a"
	previous.Signal = SignalMissing
	previous.SignalValues = 0
	if s.finishReply(previous, true) != nil {
		t.Fatal("early alert")
	}
	s.SelectRoute("b", "gen-b", "https://b.example/v1", false)
	if s.finishReply(previous, true) != nil {
		t.Fatal("old response generated alert")
	}
	next := previous
	next.routeID = "gen-b"
	if s.finishReply(next, true) != nil {
		t.Fatal("shared a miss across destinations")
	}
	if r := s.finishReply(next, true); r == nil || r.kind != AlertMissing {
		t.Fatal("missed new route incident")
	}
	if n := s.finishReply(next, true); n == nil || n.text != downgradeFooter {
		t.Fatal("new route did not keep warning")
	}
	s.SelectRoute("a", "gen-a2", "https://a.example/v1", false)
	if s.finishReply(previous, true) != nil {
		t.Fatal("reused stale generation")
	}
	snap := s.Snapshot()
	if snap.Outcome().State != "waiting" || snap.LastCheckedAt != "" {
		t.Fatal("exposed old outcome")
	}
}
