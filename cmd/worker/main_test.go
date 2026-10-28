package main

import (
	"testing"
	"time"
)

func TestStepPause(t *testing.T) {
	cases := map[string]time.Duration{"": 2 * time.Second, "2s": 2 * time.Second, "150ms": 150 * time.Millisecond, "0s": 0}
	for value, want := range cases {
		got, err := stepPause(value)
		if err != nil || got != want {
			t.Errorf("stepPause(%q) = %s, %v; want %s", value, got, err, want)
		}
	}
	for _, value := range []string{"two seconds", "2", "-1s"} {
		if _, err := stepPause(value); err == nil {
			t.Errorf("stepPause(%q) did not fail", value)
		}
	}
}
