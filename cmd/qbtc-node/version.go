package main

import (
	"encoding/json"
	"errors"
	"io"
)

// The package build sets both values through the Go linker.
var (
	buildVersion  = "development"
	buildRevision = "unknown"
)

func showVersion(args []string, stdout io.Writer) error {
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") {
		_, err := io.WriteString(stdout, usage)
		return err
	}
	if len(args) != 0 {
		return errors.New("version takes no arguments")
	}
	return json.NewEncoder(stdout).Encode(struct {
		Version  string `json:"version"`
		Revision string `json:"revision"`
	}{Version: buildVersion, Revision: buildRevision})
}
