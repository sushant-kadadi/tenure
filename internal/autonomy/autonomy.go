// Package autonomy implements the trust ladder: agents start with little
// autonomy and earn more per scope, from production evidence, the way an
// engineer earns trust. Autonomy is lost the same way.
package autonomy

import (
	"encoding/json"
	"fmt"
	"os"
	"sort"

	"github.com/sushant-kadadi/tenure/internal/events"
	"github.com/sushant-kadadi/tenure/internal/metrics"
)

// Level is a rung on the ladder.
type Level int

const (
	L0Suggest    Level = 0 // agent comments/suggests only
	L1Approve    Level = 1 // agent opens PR, a human must approve
	L2AutoMerge  Level = 2 // low-risk changes merge without a human
	L3AutoDeploy Level = 3 // low-risk changes merge and deploy
	MaxLevel     Level = L3AutoDeploy
)

func (l Level) String() string {
	switch l {
	case L0Suggest:
		return "L0 suggest-only"
	case L1Approve:
		return "L1 PR + human approval"
	case L2AutoMerge:
		return "L2 auto-merge low risk"
	case L3AutoDeploy:
		return "L3 auto-deploy low risk"
	}
	return fmt.Sprintf("L%d", int(l))
}

// Action is what the factory is allowed to do with a finished change.
type Action string

const (
	SuggestOnly   Action = "suggest_only"
	NeedsApproval Action = "needs_human_approval"
	AutoMerge     Action = "auto_merge"
	AutoDeploy    Action = "auto_deploy"
	Blocked       Action = "blocked" // a gate failed
)

// Decide combines the scope's earned level with the change's risk.
// Medium and high risk always need a human, whatever the level.
func Decide(level Level, riskLevel string, gatesPassed bool) Action {
	if !gatesPassed {
		return Blocked
	}
	if level <= L0Suggest {
		return SuggestOnly
	}
	if riskLevel != "low" {
		return NeedsApproval
	}
	switch level {
	case L1Approve:
		return NeedsApproval
	case L2AutoMerge:
		return AutoMerge
	default:
		return AutoDeploy
	}
}

// Thresholds gate promotion.
type Thresholds struct {
	MinChanges          int     `json:"min_changes"` // evidence window: last N agent changes
	MaxChangeFailure    float64 `json:"max_change_failure_rate"`
	MaxRework           float64 `json:"max_rework_rate"`
	MinReviewAcceptance float64 `json:"min_review_acceptance"`
	MaxAbandon          float64 `json:"max_abandon_rate"`
}

// Policy is the persisted ladder state and rules.
type Policy struct {
	DefaultLevel    Level            `json:"default_level"`
	Levels          map[string]Level `json:"levels"`   // scope -> current level
	Ceilings        map[string]Level `json:"ceilings"` // scope -> max level ever allowed (e.g. auth: 1)
	Promote         Thresholds       `json:"promote"`
	DemoteOnFailure bool             `json:"demote_on_failure"` // any change failure in the window drops one level
	DemoteAbove     float64          `json:"demote_change_failure_rate_above"`
}

// DefaultPolicy is conservative: everyone starts at L1.
func DefaultPolicy() Policy {
	return Policy{
		DefaultLevel: L1Approve,
		Levels:       map[string]Level{},
		Ceilings:     map[string]Level{},
		Promote: Thresholds{MinChanges: 20, MaxChangeFailure: 0.05, MaxRework: 0.10,
			MinReviewAcceptance: 0.60, MaxAbandon: 0.25},
		DemoteOnFailure: true,
		DemoteAbove:     0.15,
	}
}

// LoadPolicy reads JSON policy, falling back to defaults for a missing file.
func LoadPolicy(path string) (Policy, error) {
	p := DefaultPolicy()
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return p, nil
	}
	if err != nil {
		return p, err
	}
	if err := json.Unmarshal(b, &p); err != nil {
		return p, err
	}
	if p.Levels == nil {
		p.Levels = map[string]Level{}
	}
	if p.Ceilings == nil {
		p.Ceilings = map[string]Level{}
	}
	return p, nil
}

// Save writes the policy as indented JSON.
func (p Policy) Save(path string) error {
	b, _ := json.MarshalIndent(p, "", "  ")
	return os.WriteFile(path, append(b, '\n'), 0o644)
}

// LevelFor returns the current level for scope.
func (p Policy) LevelFor(scope string) Level {
	l, ok := p.Levels[scope]
	if !ok {
		l = p.DefaultLevel
	}
	if c, ok := p.Ceilings[scope]; ok && l > c {
		l = c
	}
	return l
}

// Verdict is the result of evaluating a scope.
type Verdict struct {
	Scope    string         `json:"scope"`
	From     Level          `json:"from"`
	To       Level          `json:"to"`
	Reason   string         `json:"reason"`
	Evidence metrics.Report `json:"evidence"`
}

// Evaluate looks at the last N agent changes in scope and promotes, demotes
// or holds.
func Evaluate(p Policy, scope string, evs []events.Event) Verdict {
	cur := p.LevelFor(scope)
	window := lastAgentChanges(evs, scope, p.Promote.MinChanges)
	var rep metrics.Report
	for _, r := range metrics.Compute(window) {
		if r.Actor == events.Agent {
			rep = r
		}
	}
	v := Verdict{Scope: scope, From: cur, To: cur, Evidence: rep}
	failures := 0
	for _, e := range window {
		if e.Kind == events.ChangeFailed {
			failures++
		}
	}
	ceiling := MaxLevel
	if c, ok := p.Ceilings[scope]; ok {
		ceiling = c
	}
	switch {
	case p.DemoteOnFailure && failures > 0 && cur > L0Suggest:
		v.To = cur - 1
		v.Reason = fmt.Sprintf("demoted: %d change failure(s) in the last %d agent changes", failures, rep.ChangesStarted)
	case rep.Deploys > 0 && rep.ChangeFailureRate > p.DemoteAbove && cur > L0Suggest:
		v.To = cur - 1
		v.Reason = fmt.Sprintf("demoted: change failure rate %.0f%% > %.0f%%", rep.ChangeFailureRate*100, p.DemoteAbove*100)
	case rep.ChangesStarted < p.Promote.MinChanges:
		v.Reason = fmt.Sprintf("holding: %d/%d agent changes of evidence", rep.ChangesStarted, p.Promote.MinChanges)
	case cur >= ceiling:
		v.Reason = fmt.Sprintf("holding: at ceiling %s for this scope", ceiling)
	default:
		var misses []string
		t := p.Promote
		if rep.ChangeFailureRate > t.MaxChangeFailure {
			misses = append(misses, fmt.Sprintf("CFR %.0f%% > %.0f%%", rep.ChangeFailureRate*100, t.MaxChangeFailure*100))
		}
		if rep.ReworkRate > t.MaxRework {
			misses = append(misses, fmt.Sprintf("rework %.0f%% > %.0f%%", rep.ReworkRate*100, t.MaxRework*100))
		}
		if rep.ReviewAcceptance < t.MinReviewAcceptance {
			misses = append(misses, fmt.Sprintf("review acceptance %.0f%% < %.0f%%", rep.ReviewAcceptance*100, t.MinReviewAcceptance*100))
		}
		if rep.AbandonRate > t.MaxAbandon {
			misses = append(misses, fmt.Sprintf("abandon %.0f%% > %.0f%%", rep.AbandonRate*100, t.MaxAbandon*100))
		}
		if len(misses) == 0 {
			v.To = cur + 1
			v.Reason = fmt.Sprintf("promoted: last %d agent changes met every threshold", rep.ChangesStarted)
		} else {
			v.Reason = "holding: " + join(misses)
		}
	}
	return v
}

func join(xs []string) string {
	out := ""
	for i, x := range xs {
		if i > 0 {
			out += "; "
		}
		out += x
	}
	return out
}

// lastAgentChanges returns all events belonging to the most recent n agent
// changes in scope.
func lastAgentChanges(evs []events.Event, scope string, n int) []events.Event {
	starts := map[string]events.Event{}
	for _, e := range evs {
		if e.Kind == events.ChangeStarted && e.Actor == events.Agent && e.Scope == scope {
			starts[e.ChangeID] = e
		}
	}
	ids := make([]string, 0, len(starts))
	for id := range starts {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return starts[ids[i]].Time.After(starts[ids[j]].Time) })
	if n > 0 && len(ids) > n {
		ids = ids[:n]
	}
	keep := map[string]bool{}
	for _, id := range ids {
		keep[id] = true
	}
	var out []events.Event
	for _, e := range evs {
		if keep[e.ChangeID] {
			e.Actor = events.Agent
			out = append(out, e)
		}
	}
	return out
}

// Scopes lists every scope seen in the log plus those in the policy.
func Scopes(p Policy, evs []events.Event) []string {
	seen := map[string]bool{}
	for s := range p.Levels {
		seen[s] = true
	}
	for _, e := range evs {
		if e.Scope != "" {
			seen[e.Scope] = true
		}
	}
	var out []string
	for s := range seen {
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}
