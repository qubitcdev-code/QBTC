package main

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"

	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/internal/qledger"
)

type replicaCheckpoint struct {
	height        int64
	root, journal string
}

func checkpointHash(value string) bool {
	raw, err := hex.DecodeString(value)
	return err == nil && len(raw) == 32 && hex.EncodeToString(raw) == value
}

// Report keys must be unique even for legacy Python output with arbitrary
// whitespace and field order. Physical storage flags belong to the replica
// evidence. The independent replay always writes a plain journal.
func checkpointFields(data []byte) map[string]json.RawMessage {
	d := json.NewDecoder(bytes.NewReader(data))
	if tok, err := d.Token(); err != nil || tok != json.Delim('{') {
		return nil
	}
	fields := make(map[string]json.RawMessage)
	for d.More() {
		tok, err := d.Token()
		key, ok := tok.(string)
		if err != nil || !ok {
			return nil
		}
		switch key {
		case "resident_index", "packed_journal", "height_journal", "trim_observer_wal":
			return nil
		}
		if _, duplicate := fields[key]; duplicate {
			return nil
		}
		var value json.RawMessage
		if d.Decode(&value) != nil {
			return nil
		}
		fields[key] = value
	}
	if tok, err := d.Token(); err != nil || tok != json.Delim('}') {
		return nil
	}
	if _, err := d.Token(); err != io.EOF {
		return nil
	}
	return fields
}

// The controller first compares the report with the independent signed
// replay. Do not fall back to a root-only receipt on missing fields.
func readCheckpoint(dir string, ordered bool) (replicaCheckpoint, error) {
	var c replicaCheckpoint
	f, err := os.Open(filepath.Join(dir, "report.json"))
	if err != nil {
		return c, err
	}
	defer f.Close()
	const limit = 1 << 20
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return c, err
	}
	if len(data) > limit {
		return c, mismatch
	}
	fields := checkpointFields(data)
	if fields == nil ||
		json.Unmarshal(fields["height"], &c.height) != nil || c.height <= 0 ||
		json.Unmarshal(fields["app_hash"], &c.root) != nil || !checkpointHash(c.root) {
		return c, mismatch
	}
	raw, present := fields["journal_chain"]
	if ordered != present {
		return c, mismatch
	}
	if ordered {
		// Ordered receipts also require the exact replay serialization.
		canonical, err := json.Marshal(fields)
		if err != nil || !bytes.Equal(canonical, data) ||
			json.Unmarshal(raw, &c.journal) != nil || !checkpointHash(c.journal) {
			return c, mismatch
		}
	}
	return c, nil
}

func (c replicaCheckpoint) check(db *qledger.Store, out io.Writer) error {
	var root, chain utxo.Hash
	var err error
	var suffix string
	if c.journal != "" {
		root, chain, err = db.JournalCheckpoint(c.height)
		if err == nil && hex.EncodeToString(chain[:]) != c.journal {
			return fmt.Errorf("%w: ordered journal at height %d", mismatch, c.height)
		}
		suffix = " journal=" + c.journal
	} else {
		root, err = db.HistoricalRoot(c.height)
	}
	if err != nil {
		return err
	}
	if hex.EncodeToString(root[:]) != c.root {
		return mismatch
	}
	tip, _ := db.Tip()
	_, err = fmt.Fprintf(out, "durable=%d verified=%d root=%x%s\n", tip.Height(), c.height, root[:], suffix)
	return err
}
