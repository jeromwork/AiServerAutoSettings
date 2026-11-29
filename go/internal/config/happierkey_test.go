package config

import (
	"encoding/json"
	"strings"
	"testing"
)

const testHappierKey = "ABCDE-FGHIJ-KLMNO-PQRST-UVWXY-23456-72ABC-DEFGH-IJKLM-NOPQR-SA"

func TestNormalizeHappierKey(t *testing.T) {
	good := []string{
		testHappierKey,
		strings.ToLower(testHappierKey),
		"  " + testHappierKey + "\n",
		strings.ReplaceAll(testHappierKey, "-", ""),
	}
	for _, g := range good {
		if got, ok := NormalizeHappierKey(g); !ok || got != testHappierKey {
			t.Errorf("%q: %q %v", g, got, ok)
		}
	}
	for _, b := range []string{"", "abc", testHappierKey + "-A", strings.Replace(testHappierKey, "SA", "SB", 1),
		strings.Replace(testHappierKey, "ABCDE", "ABCD1", 1), strings.Replace(testHappierKey, "-", "_", 1)} {
		if _, ok := NormalizeHappierKey(b); ok {
			t.Errorf("%q принят", b)
		}
	}
}

func TestHappierKeyFrom(t *testing.T) {
	raw, _ := json.Marshal(strings.ToLower(testHappierKey))
	if k, ok := HappierKeyFrom(raw); !ok || k != testHappierKey {
		t.Fatalf("%q %v", k, ok)
	}
	for _, r := range []string{``, `{"a":1}`, `"x"`, `5`} {
		if _, ok := HappierKeyFrom(json.RawMessage(r)); ok {
			t.Errorf("%s принят", r)
		}
	}
}
