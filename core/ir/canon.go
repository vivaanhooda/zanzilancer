package ir

// Canonical form, unit ids and shape hashes (contracts/v3/README.md
// "Canonical form" and "IDs", D15).
//
// There is exactly one implementation of the canonical form. It works on
// generic JSON (map[string]any, json.Number), so it also applies to documents
// that the typed structs cannot represent losslessly (for example the zl-unit/1
// Stage-0 units, which have no ir_tier). The typed entry points (Canonicalize,
// UnitID, ShapeHash) marshal to JSON and call the generic code.
//
// Rules (v3):
//   - A union/intersect left with a single argument after flattening and
//     dedup is replaced by that argument.
//   - tuples, opseq and queries are NEVER reordered: tuple order is semantics
//     (duplicate/contradictory writes resolve differently per engine). Only
//     the shape hash sorts tuples, as a multiset, for the hash.
//   - Modules inside opseq update_model ops are canonicalised too (their
//     position in opseq is unchanged).
//   - Conditions are sorted by name. Names are unique (rule 1), so order
//     carries no meaning. (Not stated by the README; harmless and matches the
//     Stage-0 tools.)
//   - The encoder never escapes HTML (<, >, &), as the README requires.

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"sort"
	"strconv"
)

// decodeGeneric decodes JSON into map[string]any / []any / json.Number.
func decodeGeneric(b []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	if dec.More() {
		return nil, errors.New("ir: trailing data after JSON document")
	}
	return v, nil
}

// encodeCanonical emits JSON with sorted keys, no whitespace, no HTML escaping.
func encodeCanonical(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

func mustCanonString(v any) string {
	b, err := encodeCanonical(v)
	if err != nil {
		// Values here came out of decodeGeneric, so they always re-encode.
		panic(err)
	}
	return string(b)
}

func asMap(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

func asSlice(v any) []any {
	s, _ := v.([]any)
	return s
}

func asString(v any) string {
	s, _ := v.(string)
	return s
}

func asBool(v any) bool {
	b, _ := v.(bool)
	return b
}

func copyMap(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func canonExprG(v any) any {
	m := asMap(v)
	if m == nil {
		return v
	}
	out := copyMap(m)
	switch asString(m["op"]) {
	case string(OpUnion), string(OpIntersect):
		op := asString(m["op"])
		var flat []any
		for _, a := range asSlice(m["args"]) {
			ca := canonExprG(a)
			if cm := asMap(ca); cm != nil && asString(cm["op"]) == op {
				flat = append(flat, asSlice(cm["args"])...)
			} else {
				flat = append(flat, ca)
			}
		}
		byKey := make(map[string]any, len(flat))
		keys := make([]string, 0, len(flat))
		for _, a := range flat {
			k := mustCanonString(a)
			if _, dup := byKey[k]; !dup {
				byKey[k] = a
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		args := make([]any, len(keys))
		for i, k := range keys {
			args[i] = byKey[k]
		}
		if len(args) == 1 {
			return args[0]
		}
		out["args"] = args
	case string(OpExclude):
		out["base"] = canonExprG(m["base"])
		out["subtract"] = canonExprG(m["subtract"])
	}
	return out
}

func allowedLess(a, b map[string]any) bool {
	if x, y := asString(a["type"]), asString(b["type"]); x != y {
		return x < y
	}
	if x, y := asString(a["relation"]), asString(b["relation"]); x != y {
		return x < y
	}
	if x, y := asBool(a["wildcard"]), asBool(b["wildcard"]); x != y {
		return !x
	}
	return asString(a["condition"]) < asString(b["condition"])
}

// cloneSlice copies s and never returns nil, so an explicit [] stays [].
func cloneSlice(s []any) []any {
	return append(make([]any, 0, len(s)), s...)
}

func sortByName(s []any) {
	sort.SliceStable(s, func(i, j int) bool {
		return asString(asMap(s[i])["name"]) < asString(asMap(s[j])["name"])
	})
}

func canonModuleG(v any) any {
	m := asMap(v)
	if m == nil {
		return v
	}
	out := copyMap(m)
	var types []any
	for _, tv := range asSlice(m["types"]) {
		t := copyMap(asMap(tv))
		var rels []any
		for _, rv := range asSlice(t["relations"]) {
			r := copyMap(asMap(rv))
			allowed := cloneSlice(asSlice(r["allowed"]))
			sort.SliceStable(allowed, func(i, j int) bool { return allowedLess(asMap(allowed[i]), asMap(allowed[j])) })
			if r["allowed"] != nil {
				r["allowed"] = allowed
			}
			if e, ok := r["expr"]; ok {
				r["expr"] = canonExprG(e)
			}
			rels = append(rels, r)
		}
		sortByName(rels)
		if t["relations"] != nil {
			if rels == nil {
				rels = []any{}
			}
			t["relations"] = rels
		}
		types = append(types, t)
	}
	sortByName(types)
	if m["types"] != nil {
		if types == nil {
			types = []any{}
		}
		out["types"] = types
	}
	if cs := asSlice(m["conditions"]); cs != nil {
		cs = cloneSlice(cs)
		sortByName(cs)
		out["conditions"] = cs
	}
	return out
}

func sortTuplesG(s []any) []any {
	out := append([]any(nil), s...)
	keys := make([]string, len(out))
	for i, t := range out {
		keys[i] = mustCanonString(t)
	}
	idx := make([]int, len(out))
	for i := range idx {
		idx[i] = i
	}
	sort.SliceStable(idx, func(a, b int) bool { return keys[idx[a]] < keys[idx[b]] })
	res := make([]any, len(out))
	for i, j := range idx {
		res[i] = out[j]
	}
	return res
}

func canonUnitG(v any) (map[string]any, error) {
	m := asMap(v)
	if m == nil {
		return nil, errors.New("ir: unit is not a JSON object")
	}
	out := copyMap(m)
	delete(out, "unit_id")
	if mod, ok := out["module"]; ok {
		out["module"] = canonModuleG(mod)
	}
	if ops := asSlice(out["opseq"]); ops != nil {
		nops := make([]any, len(ops))
		for i, opv := range ops {
			op := asMap(opv)
			if op != nil && op["module"] != nil {
				op = copyMap(op)
				op["module"] = canonModuleG(op["module"])
				nops[i] = op
				continue
			}
			nops[i] = opv
		}
		out["opseq"] = nops
	}
	return out, nil
}

// CanonicalModuleJSON returns the canonical JSON of m.
func CanonicalModuleJSON(m Module) ([]byte, error) {
	b, err := json.Marshal(m)
	if err != nil {
		return nil, err
	}
	g, err := decodeGeneric(b)
	if err != nil {
		return nil, err
	}
	return encodeCanonical(canonModuleG(g))
}

// Canonicalize returns the canonical form of m: types, relations and allowed
// sorted; same-op union/intersect flattened, sorted and deduplicated; exclude
// operands kept in order.
func Canonicalize(m Module) (Module, error) {
	b, err := CanonicalModuleJSON(m)
	if err != nil {
		return Module{}, err
	}
	var out Module
	if err := UnmarshalStrict(b, &out); err != nil {
		return Module{}, err
	}
	return out, nil
}

// CanonicalUnitJSON returns the canonical JSON of a unit document (any
// version) without its unit_id.
func CanonicalUnitJSON(raw []byte) ([]byte, error) {
	g, err := decodeGeneric(raw)
	if err != nil {
		return nil, err
	}
	u, err := canonUnitG(g)
	if err != nil {
		return nil, err
	}
	return encodeCanonical(u)
}

func shortID(prefix string, canon []byte) string {
	sum := sha256.Sum256(canon)
	return prefix + hex.EncodeToString(sum[:])[:16]
}

// UnitIDFromJSON computes u_ + sha256(canonical unit without unit_id)[:16].
func UnitIDFromJSON(raw []byte) (string, error) {
	c, err := CanonicalUnitJSON(raw)
	if err != nil {
		return "", err
	}
	return shortID("u_", c), nil
}

// UnitID computes the unit_id of u. The unit_id field itself is ignored.
func UnitID(u Unit) (string, error) {
	b, err := json.Marshal(u)
	if err != nil {
		return "", err
	}
	return UnitIDFromJSON(b)
}

// ShapeHash returns the 64-hex sha256 of the canonical
// {module, tuples, opseq, queries} of u (unit_id, seed, provenance and every
// other field excluded, so equal shapes from different seeds collide). For
// the hash only, tuples are sorted as a multiset by canonical JSON; object ids
// are then α-renamed per type to o1, o2, ... in order of first appearance
// (object before subject) over those sorted tuples, ids that occur only in
// opseq or queries are numbered afterwards in document order, and the tuples
// are sorted again after renaming.
func ShapeHash(u Unit) (string, error) {
	b, err := json.Marshal(u)
	if err != nil {
		return "", err
	}
	return ShapeHashFromJSON(b)
}

// ShapeHashFromJSON is ShapeHash on a raw unit document.
func ShapeHashFromJSON(raw []byte) (string, error) {
	g, err := decodeGeneric(raw)
	if err != nil {
		return "", err
	}
	full, err := canonUnitG(g)
	if err != nil {
		return "", err
	}
	u := map[string]any{}
	for _, k := range []string{"module", "tuples", "opseq", "queries"} {
		if v, ok := full[k]; ok {
			u[k] = v
		}
	}
	if ts := asSlice(u["tuples"]); ts != nil {
		u["tuples"] = sortTuplesG(ts)
	}
	r := &renamer{next: map[string]int{}, ids: map[string]map[string]string{}}
	r.walkUnit(u, r.assign)
	r.walkUnit(u, r.apply)
	if ts := asSlice(u["tuples"]); ts != nil {
		u["tuples"] = sortTuplesG(ts)
	}
	c, err := encodeCanonical(u)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(c)
	return hex.EncodeToString(sum[:]), nil
}

type renamer struct {
	next map[string]int
	ids  map[string]map[string]string
}

// assign records the next o<n> for (type,id) if unseen.
func (r *renamer) assign(ref map[string]any) {
	t, id := asString(ref["type"]), asString(ref["id"])
	if id == "" || asBool(ref["wildcard"]) {
		return
	}
	if r.ids[t] == nil {
		r.ids[t] = map[string]string{}
	}
	if _, ok := r.ids[t][id]; !ok {
		r.next[t]++
		r.ids[t][id] = "o" + strconv.Itoa(r.next[t])
	}
}

func (r *renamer) apply(ref map[string]any) {
	t, id := asString(ref["type"]), asString(ref["id"])
	if n, ok := r.ids[t][id]; ok {
		ref["id"] = n
	}
}

// walkUnit visits every object/subject reference in document order. The maps
// it visits are copied first so that renaming never aliases the input.
func (r *renamer) walkUnit(u map[string]any, f func(map[string]any)) {
	u["tuples"] = walkTuples(u["tuples"], f)
	if ops := asSlice(u["opseq"]); ops != nil {
		for i, opv := range ops {
			op := asMap(opv)
			if op == nil {
				continue
			}
			op = copyMap(op)
			if op["tuples"] != nil {
				op["tuples"] = walkTuples(op["tuples"], f)
			}
			if op["query"] != nil {
				op["query"] = walkQuery(op["query"], f)
			}
			ops[i] = op
		}
	}
	if qs := asSlice(u["queries"]); qs != nil {
		for i, q := range qs {
			qs[i] = walkQuery(q, f)
		}
	}
}

func walkRef(v any, f func(map[string]any)) any {
	m := asMap(v)
	if m == nil {
		return v
	}
	m = copyMap(m)
	f(m)
	return m
}

func walkTuples(v any, f func(map[string]any)) any {
	ts := asSlice(v)
	if ts == nil {
		return v
	}
	out := make([]any, len(ts))
	for i, tv := range ts {
		t := asMap(tv)
		if t == nil {
			out[i] = tv
			continue
		}
		t = copyMap(t)
		t["object"] = walkRef(t["object"], f)
		t["subject"] = walkRef(t["subject"], f)
		out[i] = t
	}
	return out
}

func walkQuery(v any, f func(map[string]any)) any {
	q := asMap(v)
	if q == nil {
		return v
	}
	q = copyMap(q)
	if q["object"] != nil {
		q["object"] = walkRef(q["object"], f)
	}
	if q["subject"] != nil {
		q["subject"] = walkRef(q["subject"], f)
	}
	if items := asSlice(q["items"]); items != nil {
		ni := make([]any, len(items))
		for i, it := range items {
			ni[i] = walkQuery(it, f)
		}
		q["items"] = ni
	}
	if q["contextual_tuples"] != nil {
		q["contextual_tuples"] = walkTuples(q["contextual_tuples"], f)
	}
	return q
}
