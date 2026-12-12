package main

import (
	"bytes"
	"os"
	"testing"
)

func TestAssetVectors(t *testing.T) {
	want, err := os.ReadFile("../testdata/asset-v1/vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile("../../../genesis/testdata/devnet-v2.json")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(generate(raw), want) {
		t.Fatal("asset fixtures differ from the reviewed QIP 144 vectors")
	}
}
