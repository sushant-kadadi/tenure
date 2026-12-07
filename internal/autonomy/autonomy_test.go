package autonomy

import (
	"fmt"
	"testing"
	"time"

	"github.com/sushant-kadadi/tenure/internal/events"
)

func TestDecide(t *testing.T) {
	cases := []struct {
		l     Level
		risk  string
		gates bool
		want  Action
	}{
		{L3AutoDeploy, "low", false, Blocked},
		{L0Suggest, "low", true, SuggestOnly},
		{L3AutoDeploy, "high", true, NeedsApproval},
		{L2AutoMerge, "medium", true, NeedsApproval},
		{L1Approve, "low", true, NeedsApproval},
		{L2AutoMerge, "low", true, AutoMerge},
		{L3AutoDeploy, "low", true, AutoDeploy},
	}
	for _, c := range cases {
		if got := Decide(c.l, c.risk, c.gates); got != c.want {
			t.Errorf("Decide(%v,%s,%v)=%s want %s", c.l, c.risk, c.gates, got, c.want)
		}
	}
}

func history(n int, failAt int, acceptAll bool) []events.Event {
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	var evs []events.Event
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("c%d", i)
		at := t0.Add(time.Duration(i) * time.Hour)
		evs = append(evs,
			events.Event{Time: at, Kind: events.ChangeStarted, ChangeID: id, Actor: "agent", Scope: "targets/go"},
			events.Event{Time: at, Kind: events.ReviewComment, ChangeID: id, Actor: "agent", Data: map[string]any{"accepted": acceptAll}},
			events.Event{Time: at.Add(10 * time.Minute), Kind: events.Merged, ChangeID: id, Actor: "agent"},
			events.Event{Time: at.Add(20 * time.Minute), Kind: events.Deployed, ChangeID: id, Actor: "agent"},
		)
		if i == failAt {
			evs = append(evs, events.Event{Time: at.Add(30 * time.Minute), Kind: events.ChangeFailed, ChangeID: id, Actor: "agent"})
		}
	}
	return evs
}

func TestEvaluate(t *testing.T) {
	p := DefaultPolicy()
	if v := Evaluate(p, "targets/go", history(5, -1, true)); v.To != v.From {
		t.Fatalf("should hold with little evidence: %+v", v)
	}
	if v := Evaluate(p, "targets/go", history(25, -1, true)); v.To != L2AutoMerge {
		t.Fatalf("should promote: %+v", v)
	}
	if v := Evaluate(p, "targets/go", history(25, -1, false)); v.To != L1Approve {
		t.Fatalf("low review acceptance should hold: %+v", v)
	}
	if v := Evaluate(p, "targets/go", history(25, 24, true)); v.To != L0Suggest {
		t.Fatalf("recent failure should demote: %+v", v)
	}
	p.Ceilings["targets/go"] = L1Approve
	if v := Evaluate(p, "targets/go", history(25, -1, true)); v.To != L1Approve {
		t.Fatalf("ceiling should cap: %+v", v)
	}
}
