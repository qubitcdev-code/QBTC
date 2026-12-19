package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestInspectSnapshotOptions(t *testing.T) {
	// A canceled context distinguishes valid flags from failures before input reads.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	digest := strings.Repeat("ab", 32)
	args := []string{"--experimental", "--manifest=manifest.bin", "--manifest-pin=" + digest, "--file=file.snap", "--snapshot-pin=" + digest}
	var output bytes.Buffer
	if err := inspectSnapshotCommand(ctx, args, &output); !errors.Is(err, context.Canceled) || output.Len() != 0 {
		t.Fatalf("expected validated options followed by cancellation: %v", err)
	}
	fail := func(args []string) {
		t.Helper()
		if err := inspectSnapshotCommand(ctx, args, &output); err == nil || errors.Is(err, context.Canceled) || output.Len() != 0 {
			t.Fatal("accepted invalid flags", args)
		}
	}
	for i, option := range args {
		fail(slices.Delete(slices.Clone(args), i, i+1))
		fail(append(slices.Clone(args), option))
		k, _, _ := strings.Cut(option, "=")
		fail(slices.Replace(slices.Clone(args), i, i+1, k+"="))
	}
	fail(append(slices.Clone(args), "extra"))
	fail(append(slices.Clone(args), "--home=home"))
	fail(slices.Replace(slices.Clone(args), 0, 1, "--experimental=false"))
	for _, i := range []int{2, 4} {
		k, _, _ := strings.Cut(args[i], "=")
		for _, bad := range []string{strings.ToUpper(digest), strings.Repeat("0", 64), digest[:63], " " + digest, digest + "aa", strings.Repeat("q", 64)} {
			fail(slices.Replace(slices.Clone(args), i, i+1, k+"="+bad))
		}
	}
}

func TestInspectSnapshotNoPartialOutput(t *testing.T) {
	dir := t.TempDir()
	source, file := filepath.Join(dir, "manifest.bin"), filepath.Join(dir, "file.snap")
	data := []byte("invalid public input")
	for _, p := range []string{source, file} {
		if err := os.WriteFile(p, data, 0400); err != nil {
			t.Fatal(err)
		}
	}
	pin := fmt.Sprintf("%x", sha256.Sum256(data))
	args := []string{"--experimental", "--manifest", source, "--manifest-pin", pin, "--file", file, "--snapshot-pin", pin}
	var output bytes.Buffer
	if err := inspectSnapshotCommand(t.Context(), args, &output); err == nil || output.Len() != 0 {
		t.Fatalf("unexpected result on invalid inputs: %v %s", err, output.Bytes())
	}
	for _, p := range []string{source, file} {
		if raw, err := os.ReadFile(p); err != nil || !bytes.Equal(raw, data) {
			t.Fatal("changed input", p)
		}
	}
}
