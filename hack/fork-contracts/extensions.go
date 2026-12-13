package forkcontracts

import (
	"bytes"
	"encoding/json"
	"fmt"
)

// CheckExtension round-trips a pinned wire document through the peer's real
// types. Strict decoding catches removed/renamed fields; equality catches
// changed encodings, zero values and unexpected required fields.
func CheckExtension(name string, dst any) error {
	raw, err := fixtureFS.ReadFile(fmt.Sprintf("extensions/v%d.json", CurrentVersion))
	if err != nil {
		return err
	}
	var fixtures map[string]json.RawMessage
	if err = json.Unmarshal(raw, &fixtures); err != nil {
		return err
	}
	expected, ok := fixtures[name]
	if !ok {
		return fmt.Errorf("missing extension contract %q", name)
	}
	dec := json.NewDecoder(bytes.NewReader(expected))
	dec.DisallowUnknownFields()
	if err = dec.Decode(dst); err != nil {
		return err
	}
	actual, err := json.Marshal(dst)
	if err != nil {
		return err
	}
	return CheckWire(expected, actual)
}
