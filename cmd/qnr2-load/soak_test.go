package main

import (
	"bytes"
	"encoding/json"
	"testing"
	"time"
)

func TestSoakSeparation(t *testing.T) {
	for _, tc := range []struct {
		d          time.Duration
		live, soak bool
	}{
		{9 * time.Second, false, false}, {10 * time.Second, true, false}, {90 * time.Second, true, true},
		{2 * time.Hour, true, false}, {24*time.Hour - time.Nanosecond, false, false}, {24 * time.Hour, false, true}, {24*time.Hour + time.Second, false, false},
	} {
		if validDuration(tc.d, false) != tc.live || validDuration(tc.d, true) != tc.soak {
			t.Fatal(tc.d)
		}
	}
	var zero int64
	a, _ := json.Marshal(sample{})
	b, _ := json.Marshal(sample{SentMS: &zero, SignedAfter: 1})
	if bytes.Contains(a, []byte("SignedAfter")) || bytes.Contains(a, []byte("SentMS")) || !bytes.Contains(b, []byte(`"SentMS":0`)) || !bytes.Contains(b, []byte(`"SignedAfter":1`)) {
		t.Fatalf("unexpected profiles %s %s", a, b)
	}
}
