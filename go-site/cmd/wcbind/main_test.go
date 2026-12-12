package main

import (
	"testing"
	"time"
)

func TestPace(t *testing.T) {
	if n, d := pace(64, 100*time.Millisecond); n != 128 || d != 100*time.Millisecond {
		t.Fatal(n, d)
	}
	if n, _ := pace(128, 50*time.Millisecond); n != 128 {
		t.Fatal(n)
	}
	if n, d := pace(64, 700*time.Millisecond); n != 32 || d != 1400*time.Millisecond {
		t.Fatal(n, d)
	}
	if n, d := pace(1, 2500*time.Millisecond); n != 1 || d != 2*time.Second {
		t.Fatal(n, d)
	}
}
