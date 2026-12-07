package ratelimit

import (
	"testing"
	"time"
)

func TestNewValidates(t *testing.T) {
	for _, c := range []struct {
		rate  float64
		burst int
	}{{0, 1}, {-1, 1}, {1, 0}} {
		if _, err := New(c.rate, c.burst); err == nil {
			t.Errorf("New(%v,%d) should fail", c.rate, c.burst)
		}
	}
}

func TestBurstThenRefill(t *testing.T) {
	l, err := New(2, 3)
	if err != nil {
		t.Fatal(err)
	}
	clock := time.Unix(0, 0)
	l.now = func() time.Time { return clock }
	l.last = clock
	for i := 0; i < 3; i++ {
		if !l.Allow() {
			t.Fatalf("burst event %d denied", i)
		}
	}
	if l.Allow() {
		t.Fatal("4th event should be denied")
	}
	clock = clock.Add(500 * time.Millisecond) // 2/s -> 1 token
	if !l.Allow() {
		t.Fatal("refilled token denied")
	}
}
