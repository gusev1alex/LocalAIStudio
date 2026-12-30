//go:build darwin

package main

import "testing"

func TestSwapParsing(t *testing.T) {
	for in, want := range map[string]int{"total = 10240.00M  used = 9160.50M  free = 1079.50M": 9160, "used = 1.50G": 1536, "used = 0.00M": 0, "missing": -1} {
		if got := parseSwapUsage(in); got != want {
			t.Fatalf("%q = %d, want %d", in, got, want)
		}
	}
}
