//go:build darwin

package resources

import (
	"testing"
	"time"
)

func TestDarwinNumericCPU(t *testing.T) {
	if n, ok := parseCPU("1:02:03.50"); !ok || n != time.Hour+2*time.Minute+3500*time.Millisecond {
		t.Fatal(n, ok)
	}
	if _, ok := parseCPU("-"); ok {
		t.Fatal("unavailable time accepted")
	}
}
