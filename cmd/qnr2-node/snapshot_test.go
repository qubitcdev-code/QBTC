package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/qubitcdev-code/QBTC/internal/qledger"
)

func TestSnapshotWindowRejectsUnverifiedSources(t *testing.T) {
	if historyWindow+pruneInterval-1 != qledger.MaxSnapshotWindow {
		t.Fatal("different application and engine window limits")
	}
	root := filepath.Join(t.TempDir(), "net")
	if _, err := initialize(root, 28656, 1, true); err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(root, "node0")
	h, err := (labNetwork{}).openHome(home)
	if err != nil {
		t.Fatal(err)
	}
	pin := fmt.Sprintf("%x", sha256.Sum256(h.manifest))
	args := []string{"--experimental", "--home", home, "--manifest-pin", pin, "--height", "1"}
	reject := func(ctx context.Context, flags []string, message string) {
		t.Helper()
		var out bytes.Buffer
		err := snapshotWindowCommand(ctx, flags, &out)
		if err == nil || out.Len() != 0 || !strings.Contains(err.Error(), message) {
			t.Fatalf("window flags %v: %v, %s", flags, err, out.String())
		}
	}
	reject(t.Context(), args, "exclusive QNR2 home lock")
	if err := h.lock.Close(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	reject(ctx, args, "canceled")
	reject(t.Context(), args, "") // No committed successor.
	reject(t.Context(), args[1:], "requires")
	reject(t.Context(), args[:5], "requires")
	reject(t.Context(), append(args, "unexpected"), "requires")
	for _, value := range []string{"0", "-1", "01", "9223372036854775808"} {
		reject(t.Context(), append(args[:6:6], value), "positive decimal")
	}
	for _, opt := range [][]string{{"--experimental"}, {"--home", home}, {"--height", "1"},
		{"--manifest-pin", pin}, {"--source-pin", pin, "--source-pin", pin}} {
		reject(t.Context(), append(args, opt...), "specify")
	}
	reject(t.Context(), append(args, "--file", "unwanted"), "flag provided but not defined")
	reject(t.Context(), append(args, "--snapshot-pin", pin), "flag provided but not defined")
	for _, opts := range [][]string{{"--paged", "--paged"}, {"--paged=false"}} {
		reject(t.Context(), append(args, opts...), "specify --paged")
		if err := snapshotCommand(t.Context(), append([]string{"snapshot"}, opts...)); err == nil || !strings.Contains(err.Error(), "specify --paged") {
			t.Fatal("accepted invalid export selection", err)
		}
	}
	if err := snapshotCommand(t.Context(), []string{"restore", "--paged"}); err == nil || !strings.Contains(err.Error(), "flag provided but not defined") {
		t.Fatal("accepted export option on restore", err)
	}
	reject(t.Context(), append(args, "--source-pin", "bad"), "SHA-256")
	other := strings.Repeat("ab", 32)
	reject(t.Context(), append(args[:4:4], other, "--height", "1"), "unexpected manifest pin")
	reject(t.Context(), append(args, "--source-pin", other), "no such file")
	if _, err := os.Stat(filepath.Join(home, "data", "qnr2-"+other+".db")); !os.IsNotExist(err) {
		t.Fatal("window created a candidate database")
	}
}

func TestSnapshotHomeLockAndSelection(t *testing.T) {
	root := filepath.Join(t.TempDir(), "net")
	if _, err := initialize(root, 28656, 1, true); err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(root, "node0")
	n := labNetwork{}
	h, err := n.openHome(home)
	if err != nil {
		t.Fatal(err)
	}
	defer h.lock.Close()
	pin := strings.Repeat("12", 32)
	if _, err := n.openHome(home); err == nil {
		t.Fatal("duplicate start acquired the home")
	}
	if _, err := h.openApplication(pin, false); !os.IsNotExist(err) {
		t.Fatalf("missing candidate: %v", err)
	}
	path, err := h.database(pin)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = os.Lstat(path); !os.IsNotExist(err) {
		t.Fatal("created an unverified database")
	}
	if err = h.lock.Close(); err != nil {
		t.Fatal(err)
	}
	h, err = n.openHome(home)
	if err != nil {
		t.Fatal(err)
	}
	defer h.lock.Close()
	digest := fmt.Sprintf("%x", sha256.Sum256(h.manifest))
	if _, err = h.checkpoint(t.Context(), checkpointOptions{height: 1, file: filepath.Join(root, "state")}); err == nil {
		t.Fatal("created a snapshot without a successor")
	}
	archive, err := n.openHome(filepath.Join(root, "node4"))
	if err != nil {
		t.Fatal(err)
	}
	defer archive.lock.Close()
	if _, err = archive.database(pin); err == nil {
		t.Fatal("observer accepted snapshot selection")
	}
	for _, v := range []string{"", digest + "0", strings.ToUpper(digest), strings.Repeat("0", 64), strings.Repeat("z", 64), "/" + pin[1:]} {
		if _, err := parsePin(v); err == nil {
			t.Fatalf("accepted malformed pin %q", v)
		}
	}
	if err = h.lock.Close(); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"--manifest-pin", "--snapshot-pin", "--source-pin"} {
		mode := "snapshot"
		if name == "--snapshot-pin" {
			mode = "restore"
		}
		err := run(t.Context(), []string{mode, name, digest, name, pin})
		if err == nil || !strings.Contains(err.Error(), "only once") {
			t.Fatalf("duplicate %s: %v", name, err)
		}
	}
	for _, args := range [][]string{
		{"snapshot", "--experimental", "--home", home, "--height", "1", "--file", path, "--manifest-pin", pin},
		{"snapshot", "--experimental", "--home", home, "--height", "0", "--file", path, "--manifest-pin", digest},
		{"snapshot", "--home", home, "--height", "1", "--file", path, "--manifest-pin", digest},
		{"restore", "--experimental", "--home", home, "--height", "1", "--file", path, "--manifest-pin", digest},
		{"restore", "--experimental", "--home", home, "--height", "1", "--file", path, "--snapshot-pin", pin},
		{"start", "--experimental", "--home", home, "--snapshot-pin", ""},
		{"start", "--experimental", "--home", home, "--snapshot-pin", pin, "--snapshot-pin", pin},
	} {
		if err := run(t.Context(), args); err == nil {
			t.Fatal("accepted incomplete or wrong trust arguments", args)
		}
	}
	if _, err = os.Lstat(path); !os.IsNotExist(err) {
		t.Fatal("created a file on failure")
	}
}
