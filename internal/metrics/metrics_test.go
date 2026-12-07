package metrics

import (
	"testing"
	"time"

	"github.com/sushant-kadadi/tenure/internal/events"
)

func TestCompute(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	h := func(n int) time.Time { return t0.Add(time.Duration(n) * time.Hour) }
	ev := func(at time.Time, kind, id, actor string, data map[string]any) events.Event {
		return events.Event{Time: at, Kind: kind, ChangeID: id, Actor: actor, Data: data}
	}
	evs := []events.Event{
		ev(h(0), events.ChangeStarted, "a1", "agent", nil),
		ev(h(1), events.StageCompleted, "a1", "agent", map[string]any{"tokens_in": 1000.0, "tokens_out": 500.0, "cost_usd": 0.5}),
		ev(h(1), events.ReviewComment, "a1", "agent", map[string]any{"accepted": true}),
		ev(h(1), events.ReviewComment, "a1", "agent", map[string]any{"accepted": false}),
		ev(h(2), events.Merged, "a1", "agent", map[string]any{"auto": true}),
		ev(h(4), events.Deployed, "a1", "agent", nil),
		ev(h(0), events.ChangeStarted, "a2", "agent", nil),
		ev(h(3), events.Merged, "a2", "agent", nil),
		ev(h(6), events.Deployed, "a2", "agent", nil),
		ev(h(7), events.ChangeFailed, "a2", "agent", nil),
		ev(h(9), events.Restored, "a2", "agent", nil),
		ev(h(10), events.Reworked, "a2", "agent", nil),
		ev(h(0), events.ChangeStarted, "h1", "human", nil),
		ev(h(48), events.Merged, "h1", "human", nil),
		ev(h(50), events.Deployed, "h1", "human", nil),
	}
	rs := Compute(evs)
	if len(rs) != 2 {
		t.Fatalf("want 2 actors, got %d", len(rs))
	}
	a := rs[0]
	if a.Actor != "agent" || a.Deploys != 2 || a.ChangeFailureRate != 0.5 || a.LeadTimeMedianHrs != 5 ||
		a.RestoreMedianHrs != 2 || a.ReworkRate != 0.5 || a.ReviewAcceptance != 0.5 || a.AutoMerged != 1 {
		t.Fatalf("agent report wrong: %+v", a)
	}
	if rs[1].LeadTimeMedianHrs != 50 {
		t.Fatalf("human lead time: %+v", rs[1])
	}
	if Table(rs) == "" {
		t.Fatal("empty table")
	}
}
