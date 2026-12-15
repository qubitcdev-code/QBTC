package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestDailySensitivity(t *testing.T) {
	var buf bytes.Buffer
	if err := run(&buf); err != nil {
		t.Fatal(err)
	}
	rows := strings.Split(strings.TrimSuffix(buf.String(), "\n"), "\n")
	if len(rows) != 65 {
		t.Fatalf("got %d rows including header", len(rows))
	}
	// Before the cutoff, sum floor((floor(C*t/T)-floor(C*(t-1)/T))/4)
	// over the 86,400 seconds in each sample with T = 3,155,673,600.
	for i, want := range map[int]string{
		1:  "2000-02-29T00:00:01Z,0,3,41068886211805910400,0,0,1,41068886211805910399,10000000000000000,true",
		17: "2100-02-27T00:00:00Z,0,3,41068886211805910400,0,0,1,41068886211805910399,10000000000000000,true",
		33: "2100-02-28T00:00:00Z,0,3,0,0,0,0,0,10000000000000000,false",
		37: "2100-02-28T00:00:00Z,1,3,0,10800000000000000,54000000000000000,1,10799999999999999,10000000000000000,true",
		40: "2100-02-28T00:00:00Z,1,4,0,10800000000000000,43200000000000000,1,10799999999999999,100000000000000000,false",
		42: "2100-02-28T00:00:00Z,10,3,0,108000000000000000,540000000000000000,1,107999999999999999,100000000000000000,true",
		64: "2101-02-28T00:00:00Z,100,4,0,1080000000000000000,4320000000000000000,1,1079999999999999999,100000000000000000,true",
	} {
		if got := rows[i]; got != want {
			t.Errorf("row %d: got %q, want %q", i, got, want)
		}
	}
}
