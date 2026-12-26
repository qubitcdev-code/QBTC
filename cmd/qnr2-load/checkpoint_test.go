package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/qubitcdev-code/QBTC/internal/qledger"
)

func checkOrderedReceipt(t *testing.T, dir, path, mode string, bound []byte) {
	t.Helper()
	name := filepath.Join(dir, "report.json")
	legacy, err := os.ReadFile(name)
	must(t, err)
	defer func() { must(t, os.WriteFile(name, legacy, 0600)) }()
	if run([]string{mode + "-ordered", dir, path}) == nil {
		t.Fatal("accepted a root-only report in ordered mode")
	}
	must(t, os.WriteFile(name, bound, 0600))
	checkReplicaModes(t, dir, path, mode, "-ordered")
	if run([]string{mode, dir, path}) == nil || run([]string{mode + "-ordered", dir, path, strings.Repeat("f", 64)}) == nil {
		t.Fatal("accepted a downgraded verification or a snapshot pin")
	}
	manifest, err := os.ReadFile(filepath.Join(dir, "manifest.bin"))
	must(t, err)
	c, err := readCheckpoint(dir, true)
	must(t, err)
	db, err := qledger.OpenReplica(path, manifest, [32]byte{})
	must(t, err)
	defer db.Close()
	var output bytes.Buffer
	must(t, c.check(db, &output))
	if want := fmt.Sprintf("durable=5 verified=5 root=%s journal=%s\n", c.root, c.journal); output.String() != want {
		t.Fatalf("wrong ordered receipt %q", output.String())
	}
	// A replica may keep advancing after the driver observed the signed
	// successor. Bind the two fields to the same reported height.
	root, chain, err := db.JournalCheckpoint(4)
	must(t, err)
	c.height, c.root = 4, fmt.Sprintf("%x", root[:])
	output.Reset()
	if c.check(db, &output) == nil || output.Len() != 0 {
		t.Fatal("accepted the tip journal for an older checkpoint")
	}
	c.journal = fmt.Sprintf("%x", chain[:])
	must(t, c.check(db, &output))
	if !strings.HasPrefix(output.String(), "durable=5 verified=4 ") {
		t.Fatal("wrong historical checkpoint")
	}
	c.root = strings.Repeat("0", 64)
	output.Reset()
	if c.check(db, &output) == nil || output.Len() != 0 {
		t.Fatal("accepted the wrong root with the correct journal")
	}
}

func TestCheckpointEvidenceBoundaries(t *testing.T) {
	dir := t.TempDir()
	name := filepath.Join(dir, "report.json")
	write := func(data string) { must(t, os.WriteFile(name, []byte(data), 0600)) }
	root, chain := strings.Repeat("b", 64), strings.Repeat("c", 64)
	for _, ordered := range []bool{false, true} {
		fields := map[string]any{"height": 1, "app_hash": root, "fees": []string{"1", "2"}}
		if ordered {
			fields["journal_chain"] = chain
		}
		marshal := func() string {
			data, err := json.Marshal(fields)
			must(t, err)
			return string(data)
		}
		reject := func(data string) {
			t.Helper()
			write(data)
			if _, err := readCheckpoint(dir, ordered); err == nil {
				t.Fatalf("accepted invalid report (ordered=%t): %q", ordered, data)
			}
		}
		good := marshal()
		write(good)
		_, err := readCheckpoint(dir, ordered)
		must(t, err)
		for _, key := range []string{"height_journal", "packed_journal", "resident_index", "trim_observer_wal"} {
			for _, value := range []any{true, false, nil} {
				fields[key] = value
				reject(marshal())
			}
			delete(fields, key)
		}
		// A duplicate outside the checkpoint fields is ambiguous too.
		for _, prefix := range []string{
			`"height":2,`, `"\u0068eight":1,`, `"app_hash":null,`,
			`"fees":[],`, `"height\u005fjournal":false,`, `"packed\u005fjournal":null,`,
		} {
			reject("{" + prefix + good[1:])
		}
		reject(good + " {}")
		reject(good + " garbage")
		reject(good[:len(good)-1])
		reject("[" + good + "]")
		if ordered {
			reject(good + "\n")
			reject(fmt.Sprintf(`{"height":1,"app_hash":%q,"journal_chain":%q}`, root, chain))
		}
	}
	write(fmt.Sprintf(`  { "height": 1, "fees": ["1", "2"], "app_hash": %q }`, root) + "\n")
	if c, err := readCheckpoint(dir, false); err != nil || c.height != 1 || c.root != root || c.journal != "" {
		t.Fatal("rejected a legacy Python checkpoint", err)
	}
}

func TestReadOrderedCheckpoint(t *testing.T) {
	dir := t.TempDir()
	name := filepath.Join(dir, "report.json")
	write := func(s string) { must(t, os.WriteFile(name, []byte(s), 0600)) }
	root, chain := strings.Repeat("b", 64), strings.Repeat("c", 64)
	record, err := json.Marshal(map[string]any{"app_hash": root, "journal_chain": chain, "height": 1})
	must(t, err)
	good := string(record)
	write(good)
	if c, err := readCheckpoint(dir, true); err != nil || c.height != 1 || c.root != root || c.journal != chain {
		t.Fatal("failed to read the ordered checkpoint", err)
	}
	for i, value := range []string{
		"{}", strings.Replace(good, "1", "0", 1), strings.Replace(good, root, strings.ToUpper(root), 1),
		strings.Replace(good, chain, chain[1:], 1), strings.Replace(good, chain, strings.ToUpper(chain), 1),
		strings.Replace(good, chain, strings.Repeat("x", 64), 1),
		strings.Replace(good, `"`+chain+`"`, "null", 1), `{"journal_chain":null,` + good[1:],
		good + strings.Repeat(" ", 1<<20),
	} {
		write(value)
		if _, err := readCheckpoint(dir, true); err == nil {
			t.Fatalf("accepted malformed checkpoint %d", i)
		}
	}
}
