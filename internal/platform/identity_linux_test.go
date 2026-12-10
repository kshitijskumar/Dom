package platform

import "testing"

func TestParseStartTimeAfterLastParen(t *testing.T) {
	// comm is "a b) (c" and field 22 is 98765.
	stat := "123 (a b) (c) S 1 123 123 0 -1 4194560 100 0 0 0 0 0 0 0 20 0 1 0 98765 1000 100 18446744073709551615"
	got, err := parseStartTime(stat)
	if err != nil || got != "98765" {
		t.Fatalf("got %q %v", got, err)
	}
	if _, err := parseStartTime("garbage"); err == nil {
		t.Fatal("garbage accepted")
	}
}
