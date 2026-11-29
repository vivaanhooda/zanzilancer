// Command unittool exposes core/ir's typechecker and unit-id derivation to
// scripts (scripts/migrate_units_v3.py). It reads one unit document on stdin
// and prints one JSON object:
//
//	unittool inspect  -> {"features":[...], "violations":[...]}
//	                     Typecheck(module, Extended) + CheckTuples(tuples, opseq tuples)
//	unittool unitid   -> {"unit_id":"u_..."}   (v3 canonical form)
package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"

	"github.com/VivaanHooda/zanzilancer/core/ir"
)

type unitDoc struct {
	Module ir.Module  `json:"module"`
	Tuples []ir.Tuple `json:"tuples"`
	Opseq  []ir.Op    `json:"opseq"`
}

func main() {
	if err := run(os.Args[1:], os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "unittool:", err)
		os.Exit(1)
	}
}

func run(args []string, in io.Reader, out io.Writer) error {
	if len(args) != 1 {
		return fmt.Errorf("usage: unittool inspect|unitid < unit.json")
	}
	raw, err := io.ReadAll(in)
	if err != nil {
		return err
	}
	var res any
	switch args[0] {
	case "inspect":
		var u unitDoc
		if err := json.Unmarshal(raw, &u); err != nil {
			return err
		}
		vs, fs := ir.Typecheck(u.Module, ir.Extended)
		vs = append(vs, ir.CheckTuples(u.Module, u.Tuples)...)
		for _, op := range u.Opseq {
			vs = append(vs, ir.CheckTuples(u.Module, op.Tuples)...)
		}
		msgs := []string{}
		for _, v := range vs {
			msgs = append(msgs, v.String())
		}
		feats := []string{}
		for _, f := range fs {
			feats = append(feats, string(f))
		}
		res = map[string]any{"features": feats, "violations": msgs}
	case "unitid":
		id, err := ir.UnitIDFromJSON(raw)
		if err != nil {
			return err
		}
		res = map[string]string{"unit_id": id}
	default:
		return fmt.Errorf("unknown command %q", args[0])
	}
	return json.NewEncoder(out).Encode(res)
}
