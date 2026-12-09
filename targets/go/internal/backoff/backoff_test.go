package backoff

import (
	"testing"
	"time"
)

func TestExponential(t *testing.T) {
	ms := time.Millisecond
	for _, tc := range []struct {
		name    string
		attempt int
		want    time.Duration
	}{
		{"first", 0, 10 * ms},
		{"doubles", 3, 80 * ms},
		{"capped", 10, 500 * ms},
		{"negative", -1, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Exponential(tc.attempt, 10*ms, 500*ms); got != tc.want {
				t.Fatalf("Exponential(%d) = %v, want %v", tc.attempt, got, tc.want)
			}
		})
	}
}
