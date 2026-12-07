// Package metrics computes DORA Core 4 plus trust metrics from the event log,
// split by actor (agent vs human) so the comparison is apples to apples.
package metrics

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/sushant-kadadi/tenure/internal/events"
)

// Report is the metric set for one actor.
type Report struct {
	Actor             string  `json:"actor"`
	ChangesStarted    int     `json:"changes_started"`
	ChangesMerged     int     `json:"changes_merged"`
	Deploys           int     `json:"deploys"`
	LeadTimeMedianHrs float64 `json:"lead_time_median_hours"`       // DORA: change started -> deployed
	DeploysPerDay     float64 `json:"deploys_per_day"`              // DORA: deployment frequency
	ChangeFailureRate float64 `json:"change_failure_rate"`          // DORA
	RestoreMedianHrs  float64 `json:"time_to_restore_median_hours"` // DORA
	ReworkRate        float64 `json:"rework_rate"`                  // trust: merged changes reworked/reverted
	ReviewAcceptance  float64 `json:"review_acceptance_rate"`       // trust: review comments accepted
	AbandonRate       float64 `json:"abandon_rate"`                 // trust: pipeline gave up
	TokensPerMerged   float64 `json:"tokens_per_merged_change"`
	CostPerMergedUSD  float64 `json:"cost_per_merged_change_usd"`
	AutoMerged        int     `json:"auto_merged"` // merged with no human in the loop
	WindowDays        float64 `json:"window_days"`
}

type change struct {
	actor                           string
	started, merged, deployed       time.Time
	failed, restored                []time.Time
	reworked, abandoned, autoMerged bool
	tokens                          float64
	cost                            float64
}

// Compute builds one report per actor seen in the log.
func Compute(evs []events.Event) []Report {
	changes := map[string]*change{}
	var first, last time.Time
	reviews := map[string][2]int{} // actor -> accepted,total
	get := func(e events.Event) *change {
		c, ok := changes[e.ChangeID]
		if !ok {
			c = &change{actor: e.Actor}
			changes[e.ChangeID] = c
		}
		if c.actor == "" {
			c.actor = e.Actor
		}
		return c
	}
	for _, e := range evs {
		if first.IsZero() || e.Time.Before(first) {
			first = e.Time
		}
		if e.Time.After(last) {
			last = e.Time
		}
		if e.ChangeID == "" {
			continue
		}
		c := get(e)
		switch e.Kind {
		case events.ChangeStarted:
			c.started = e.Time
		case events.StageCompleted:
			c.tokens += e.Float("tokens_in") + e.Float("tokens_out")
			c.cost += e.Float("cost_usd")
		case events.Merged:
			c.merged = e.Time
			c.autoMerged = e.Bool("auto")
		case events.Deployed:
			c.deployed = e.Time
		case events.ChangeFailed:
			c.failed = append(c.failed, e.Time)
		case events.Restored:
			c.restored = append(c.restored, e.Time)
		case events.Reworked:
			c.reworked = true
		case events.ChangeAbandoned:
			c.abandoned = true
		case events.ReviewComment:
			r := reviews[c.actor]
			r[1]++
			if e.Bool("accepted") {
				r[0]++
			}
			reviews[c.actor] = r
		}
	}
	window := last.Sub(first).Hours() / 24
	if window < 1 {
		window = 1
	}
	byActor := map[string][]*change{}
	for _, c := range changes {
		a := c.actor
		if a == "" {
			a = "unknown"
		}
		byActor[a] = append(byActor[a], c)
	}
	var out []Report
	for actor, cs := range byActor {
		r := Report{Actor: actor, WindowDays: round(window)}
		var leads, restores []float64
		var failedDeploys, reworked, abandoned int
		var tokens, cost float64
		for _, c := range cs {
			if !c.started.IsZero() {
				r.ChangesStarted++
			}
			if c.abandoned {
				abandoned++
			}
			if !c.merged.IsZero() {
				r.ChangesMerged++
				tokens += c.tokens
				cost += c.cost
				if c.reworked {
					reworked++
				}
				if c.autoMerged {
					r.AutoMerged++
				}
			}
			if !c.deployed.IsZero() {
				r.Deploys++
				if !c.started.IsZero() {
					leads = append(leads, c.deployed.Sub(c.started).Hours())
				}
				if len(c.failed) > 0 {
					failedDeploys++
				}
			}
			for i, f := range c.failed {
				if i < len(c.restored) {
					restores = append(restores, c.restored[i].Sub(f).Hours())
				}
			}
		}
		r.LeadTimeMedianHrs = round(median(leads))
		r.RestoreMedianHrs = round(median(restores))
		r.DeploysPerDay = round(float64(r.Deploys) / window)
		r.ChangeFailureRate = ratio(failedDeploys, r.Deploys)
		r.ReworkRate = ratio(reworked, r.ChangesMerged)
		r.AbandonRate = ratio(abandoned, r.ChangesStarted)
		rv := reviews[actor]
		r.ReviewAcceptance = ratio(rv[0], rv[1])
		if r.ChangesMerged > 0 {
			r.TokensPerMerged = round(tokens / float64(r.ChangesMerged))
			r.CostPerMergedUSD = round(cost / float64(r.ChangesMerged))
		}
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Actor < out[j].Actor })
	return out
}

func ratio(a, b int) float64 {
	if b == 0 {
		return 0
	}
	return round(float64(a) / float64(b))
}

func round(f float64) float64 { return float64(int64(f*1000+0.5)) / 1000 }

func median(xs []float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	s := append([]float64(nil), xs...)
	sort.Float64s(s)
	m := len(s) / 2
	if len(s)%2 == 0 {
		return (s[m-1] + s[m]) / 2
	}
	return s[m]
}

// Table renders reports side by side.
func Table(rs []Report) string {
	rows := []struct {
		name string
		f    func(Report) string
	}{
		{"Changes started", func(r Report) string { return fmt.Sprint(r.ChangesStarted) }},
		{"Changes merged", func(r Report) string { return fmt.Sprint(r.ChangesMerged) }},
		{"  of which auto-merged", func(r Report) string { return fmt.Sprint(r.AutoMerged) }},
		{"Lead time (median h)", func(r Report) string { return fmt.Sprintf("%.2f", r.LeadTimeMedianHrs) }},
		{"Deploys / day", func(r Report) string { return fmt.Sprintf("%.2f", r.DeploysPerDay) }},
		{"Change failure rate", pct},
		{"Time to restore (median h)", func(r Report) string { return fmt.Sprintf("%.2f", r.RestoreMedianHrs) }},
		{"Rework rate", func(r Report) string { return fmt.Sprintf("%.1f%%", r.ReworkRate*100) }},
		{"Review acceptance", func(r Report) string { return fmt.Sprintf("%.1f%%", r.ReviewAcceptance*100) }},
		{"Abandon rate", func(r Report) string { return fmt.Sprintf("%.1f%%", r.AbandonRate*100) }},
		{"Tokens / merged change", func(r Report) string { return fmt.Sprintf("%.0f", r.TokensPerMerged) }},
		{"Cost / merged change", func(r Report) string { return fmt.Sprintf("$%.2f", r.CostPerMergedUSD) }},
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%-28s", "Metric")
	for _, r := range rs {
		fmt.Fprintf(&b, "%14s", r.Actor)
	}
	b.WriteString("\n" + strings.Repeat("-", 28+14*len(rs)) + "\n")
	for _, row := range rows {
		fmt.Fprintf(&b, "%-28s", row.name)
		for _, r := range rs {
			fmt.Fprintf(&b, "%14s", row.f(r))
		}
		b.WriteString("\n")
	}
	return b.String()
}

func pct(r Report) string { return fmt.Sprintf("%.1f%%", r.ChangeFailureRate*100) }
