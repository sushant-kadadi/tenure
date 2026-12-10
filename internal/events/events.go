// Package events is the append-only event log every stage writes to. DORA and
// trust metrics are computed from it, so agents and humans are measured the
// same way.
package events

import (
	"bufio"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Kinds of events.
const (
	ChangeStarted   = "change_started"   // ticket picked up / branch created
	StageCompleted  = "stage_completed"  // data: stage, tokens_in, tokens_out, cost_usd, duration_ms
	ReviewComment   = "review_comment"   // data: accepted(bool), exemplar
	GateResult      = "gate_result"      // data: gate, pass, findings
	Decision        = "decision"         // data: risk_score, risk_level, autonomy_level, action
	Merged          = "merged"           //
	Deployed        = "deployed"         //
	ChangeFailed    = "change_failed"    // a deployed change caused a failure (incident/rollback)
	Restored        = "restored"         // service restored after a change_failed
	Reworked        = "reworked"         // change had to be modified/reverted within the rework window
	AutonomyChanged = "autonomy_changed" // data: from, to, reason
	ChangeAbandoned = "change_abandoned" // pipeline gave up
	TestFeedback    = "test_feedback"    // data: stage, raw_bytes, sent_bytes, distilled(bool), bep_failures
)

// Actors.
const (
	Agent = "agent"
	Human = "human"
)

// Event is one line in the log.
type Event struct {
	Time     time.Time      `json:"time"`
	Kind     string         `json:"kind"`
	ChangeID string         `json:"change_id,omitempty"`
	Actor    string         `json:"actor,omitempty"`
	Scope    string         `json:"scope,omitempty"`
	Data     map[string]any `json:"data,omitempty"`
}

// Log is a JSONL file.
type Log struct {
	Path string
	mu   sync.Mutex
	Now  func() time.Time
}

// Open returns a log at path, creating parent dirs.
func Open(path string) (*Log, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	return &Log{Path: path, Now: time.Now}, nil
}

// Append writes an event, stamping the time if unset.
func (l *Log) Append(e Event) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if e.Time.IsZero() {
		e.Time = l.Now().UTC()
	}
	f, err := os.OpenFile(l.Path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	b, err := json.Marshal(e)
	if err != nil {
		return err
	}
	_, err = f.Write(append(b, '\n'))
	return err
}

// Load reads all events from path. A missing file is an empty log.
func Load(path string) ([]Event, error) {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []Event
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1024*1024), 16*1024*1024)
	for sc.Scan() {
		if len(sc.Bytes()) == 0 {
			continue
		}
		var e Event
		if err := json.Unmarshal(sc.Bytes(), &e); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, sc.Err()
}

// Bool reads a boolean data field.
func (e Event) Bool(k string) bool {
	v, _ := e.Data[k].(bool)
	return v
}

// Float reads a numeric data field.
func (e Event) Float(k string) float64 {
	switch v := e.Data[k].(type) {
	case float64:
		return v
	case int:
		return float64(v)
	}
	return 0
}

// Str reads a string data field.
func (e Event) Str(k string) string {
	v, _ := e.Data[k].(string)
	return v
}
