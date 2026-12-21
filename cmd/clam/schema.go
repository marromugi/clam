package main

import (
	_ "embed"
	"errors"
	"io"
)

// configSchema is clam.json's JSON Schema, made from config by
// TestSchemaPinned. It helps an editor; readConfig is what decides.
//
//go:embed schema/clam.schema.json
var configSchema []byte

// runSchema writes clam.json's JSON Schema to w.
func runSchema(args []string, w io.Writer) error {
	if len(args) == 1 && isHelp(args[0]) {
		return commandHelp("schema", "")
	}
	if len(args) > 0 {
		return errors.New("schema takes no arguments")
	}
	_, err := w.Write(configSchema)
	return err
}
