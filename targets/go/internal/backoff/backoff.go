// Package backoff computes retry delays. It is internal to the rate limiter on
// purpose: its Bazel visibility lists the packages allowed to use it.
package backoff

import "time"

// Exponential returns base * 2^attempt, capped at max. attempt starts at 0.
func Exponential(attempt int, base, max time.Duration) time.Duration {
	if attempt < 0 || base <= 0 {
		return 0
	}
	d := base
	for i := 0; i < attempt; i++ {
		if d >= max/2 {
			return max
		}
		d *= 2
	}
	if d > max {
		return max
	}
	return d
}
