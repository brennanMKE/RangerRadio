package main

import (
	"strings"
	"testing"
)

func TestNewer(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"0.3.0", "0.2.2", true},
		{"0.2.10", "0.2.9", true},
		{"v1.0.0", "0.9.9", true},
		{"0.10.0", "0.9.3", true},
		{"0.11.0", "0.10.4", true},
		{"0.2.2", "0.2.2", false},
		{"0.2.1", "0.2.2", false},
		{"dev", "0.2.2", false},
		{"0.3", "0.2.2", false},
	} {
		if got := newer(c.a, c.b); got != c.want {
			t.Errorf("newer(%q, %q) = %v", c.a, c.b, got)
		}
	}
}

func TestFindSum(t *testing.T) {
	sums := strings.Repeat("a", 64) + "  RangerRadio-0.3.0-linux-arm64.tar.gz\n" +
		strings.Repeat("B", 64) + "  RangerRadio-0.3.0-macos-universal.dmg\n"
	got, err := findSum(strings.NewReader(sums), "RangerRadio-0.3.0-macos-universal.dmg")
	if err != nil || got != strings.Repeat("b", 64) {
		t.Fatalf("got %q %v", got, err)
	}
	if _, err := findSum(strings.NewReader(sums), "missing.exe"); err == nil {
		t.Error("a missing file should be an error")
	}
}
