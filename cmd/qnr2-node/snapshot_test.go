package main

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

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
