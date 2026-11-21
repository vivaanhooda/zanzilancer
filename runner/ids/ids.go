// Package ids computes the contracts/v3 identifiers of campaign records:
// prefix + first 16 hex digits of the sha256 of the canonical document.
package ids

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/VivaanHooda/zanzilancer/adapters/profile/contract"
	"github.com/VivaanHooda/zanzilancer/core/ir"
)

// Canonical encodes v as canonical JSON: sorted keys, no whitespace, no HTML
// escaping, numbers as written.
func Canonical(v any) ([]byte, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return CanonicalRaw(b)
}

// CanonicalRaw is Canonical on a JSON document.
func CanonicalRaw(raw []byte) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var g any
	if err := dec.Decode(&g); err != nil {
		return nil, err
	}
	if dec.More() {
		return nil, errors.New("ids: trailing data after JSON document")
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(g); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

// Sum is the hex sha256 of b.
func Sum(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// SHA is the hex sha256 of the canonical form of v.
func SHA(v any) (string, error) {
	b, err := Canonical(v)
	if err != nil {
		return "", err
	}
	return Sum(b), nil
}

// Config returns the config_id of c.
func Config(c contract.Config) (string, error) {
	s, err := SHA(c)
	if err != nil {
		return "", err
	}
	return "k_" + s[:16], nil
}

// EngineBuild names one engine build: everything in the manifest entry that
// decides which code answered.
func EngineBuild(e ir.EngineRef) string {
	s := fmt.Sprintf("%s@%s|%s|%s", e.Name, e.Version, e.Source, e.Mode)
	if e.Arch != "" {
		s += "|" + e.Arch
	}
	if e.Backend != "" {
		s += "|" + e.Backend + e.BackendVersion
	}
	if e.BuildRecipeSHA != "" {
		s += "|recipe:" + e.BuildRecipeSHA
	}
	return s
}

// Campaign returns the campaign_id of a raw manifest document (the
// campaign_id field itself is left out of the hash).
func Campaign(raw []byte) (string, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var g map[string]any
	if err := dec.Decode(&g); err != nil {
		return "", err
	}
	delete(g, "campaign_id")
	s, err := SHA(g)
	if err != nil {
		return "", err
	}
	return "c_" + s[:16], nil
}

// Observation returns the obs_id of o. The hashed document is the object of
// the nine fields named by contracts/v3/README.md, with their schema names and
// null for an absent batch_item_index.
func Observation(o ir.Observation) (string, error) {
	s, err := SHA(map[string]any{
		"campaign_id": o.CampaignID, "unit_id": o.UnitID, "engine_build_id": o.EngineBuildID, "config_id": o.ConfigID,
		"query_source": o.QuerySource, "query_index": o.QueryIndex, "batch_item_index": o.BatchItemIndex,
		"repeat_index": o.RepeatIndex, "op_cursor": o.OpCursor,
	})
	if err != nil {
		return "", err
	}
	return "o_" + s[:16], nil
}
