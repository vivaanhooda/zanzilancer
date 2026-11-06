package base

import (
	"fmt"
	"sort"

	"github.com/VivaanHooda/zanzilancer/adapters/profile/contract"
	"github.com/VivaanHooda/zanzilancer/core/ir"
	"github.com/VivaanHooda/zanzilancer/core/semantics"
)

// UnitInfo is one unit with observations: the base unit or a derived one.
type UnitInfo struct {
	Unit    ir.Unit
	Base    bool
	Derived *Derivation // first derivation that names this unit, nil for the base
	states  map[int]*State
	shape   string
}

// State returns the state after n ops.
func (u *UnitInfo) State(n int) *State {
	if st, ok := u.states[n]; ok {
		return st
	}
	st := StateAt(u.Unit, n)
	u.states[n] = st
	return st
}

// Slot identifies one query issuance, apart from the repeat.
type Slot struct {
	UnitID, Build, Config string
	Source                string // "final" | "opseq"
	Query                 int
	Item                  int // batch item, -1 otherwise
}

// Answer is one repeat of a slot.
type Answer struct {
	Repeat int
	Obs    ir.Observation
	Out    Outcome
}

// Seq is the full answer sequence of one slot.
type Seq struct {
	Slot
	U       *UnitInfo
	Q       ir.Query // a batch item appears as the check it stands for
	Whole   ir.Query // the query as issued
	Cursor  int      // ops applied before the query
	Fresh   Freshness
	St      *State // the state the answer must reflect
	Answers []Answer
	// AmbiguousCtx: batch and item both carry a context; how an engine merges
	// them is not specified.
	AmbiguousCtx bool
}

// At returns the answer of repeat r.
func (s *Seq) At(r int) (Answer, bool) {
	for _, a := range s.Answers {
		if a.Repeat == r {
			return a, true
		}
	}
	return Answer{}, false
}

// API is the decision API of the slot.
func (s *Seq) API() string {
	if s.Item >= 0 {
		return "batch_check_item"
	}
	return s.Q.Kind
}

// Mutations is the number of state changes behind the answer. Within one
// base unit and its co-located derivations, equal counts are equal states.
func (s *Seq) Mutations() int { return s.U.State(s.Fresh.Cursor).Mutations }

// CtxKey identifies what a query asks, apart from its API.
func (s *Seq) CtxKey() string { return ContextKey(s.Q) }

// ContextKey is the context part of a query: request context and contextual tuples.
func ContextKey(q ir.Query) string {
	if len(q.Context) == 0 && len(q.ContextualTuples) == 0 {
		return "-"
	}
	return string(CanonJSON(struct {
		C ir.Context
		T []ir.Tuple
	}{q.Context, q.ContextualTuples}))
}

// View indexes an Input.
type View struct {
	In     Input
	Family string
	Rx     Relax
	Base   *UnitInfo
	Units  map[string]*UnitInfo
	Seqs   []*Seq // deterministic order
	bySlot map[Slot]*Seq
	Meter  Meter
	refs   map[string]refAnswer
	fresh  map[string]Freshness
	pairs  map[[2]string]axisDiff
}

// NewView checks in and groups its observations into sequences. Its errors
// are harness faults: observations that do not belong to the Input.
func NewView(family string, in Input) (*View, error) {
	v := &View{In: in, Family: family, Rx: RelaxOf(in.Ctx.Profile), Units: map[string]*UnitInfo{},
		bySlot: map[Slot]*Seq{}, Meter: Meter{}, refs: map[string]refAnswer{},
		fresh: map[string]Freshness{}, pairs: map[[2]string]axisDiff{}}
	add := func(u ir.Unit, d *Derivation) (*UnitInfo, error) {
		if u.UnitID == "" {
			return nil, fmt.Errorf("oracles: %s: unit without unit_id", family)
		}
		if have, ok := v.Units[u.UnitID]; ok {
			return have, nil // one unit may serve several derivations
		}
		ui := &UnitInfo{Unit: u, Base: d == nil, Derived: d, states: map[int]*State{}}
		v.Units[u.UnitID] = ui
		return ui, nil
	}
	var err error
	if v.Base, err = add(in.Unit, nil); err != nil {
		return nil, err
	}
	for i := range in.Derived {
		d := &in.Derived[i]
		if len(d.QueryMap) != len(d.Unit.Queries) {
			return nil, fmt.Errorf("oracles: derivation %s: %d queries but %d QueryMap entries", d.ID, len(d.Unit.Queries), len(d.QueryMap))
		}
		for _, b := range d.QueryMap {
			if b < -1 || b >= len(in.Unit.Queries) {
				return nil, fmt.Errorf("oracles: derivation %s: QueryMap entry %d out of range", d.ID, b)
			}
		}
		if _, err := add(d.Unit, d); err != nil {
			return nil, err
		}
	}
	seen := map[string]bool{}
	for _, o := range in.Obs {
		if err := v.addObs(o, seen); err != nil {
			return nil, err
		}
	}
	v.fanOutBatchErrors()
	for _, s := range v.bySlot {
		sort.SliceStable(s.Answers, func(i, j int) bool { return s.Answers[i].Repeat < s.Answers[j].Repeat })
		v.Seqs = append(v.Seqs, s)
	}
	sort.Slice(v.Seqs, func(i, j int) bool { return v.less(v.Seqs[i], v.Seqs[j]) })
	return v, nil
}

func (v *View) addObs(o ir.Observation, seen map[string]bool) error {
	u := v.Units[o.UnitID]
	if u == nil {
		return fmt.Errorf("oracles: observation %s: unknown unit %s", o.ObsID, o.UnitID)
	}
	if c := v.In.Ctx.Manifest.CampaignID; o.CampaignID != c {
		return fmt.Errorf("oracles: observation %s: campaign %s, manifest says %s", o.ObsID, o.CampaignID, c)
	}
	if _, ok := v.In.Configs[o.ConfigID]; !ok {
		return fmt.Errorf("oracles: observation %s: unknown config %s", o.ObsID, o.ConfigID)
	}
	if seen[o.ObsID] {
		return nil // the same unit executed for two derivations
	}
	seen[o.ObsID] = true
	if o.Decision.Error != nil && o.Decision.Error.Class == ClassHarness {
		v.Meter.Add("harness_observations", "")
		return nil // never an oracle input (contracts/v3 adapter.go)
	}
	slot := Slot{UnitID: o.UnitID, Build: o.EngineBuildID, Config: o.ConfigID, Source: "final", Query: o.QueryIndex, Item: -1}
	if o.QuerySource == "opseq" {
		slot.Source = "opseq"
	}
	q, cursor, err := queryOf(u.Unit, slot)
	if err != nil {
		return fmt.Errorf("oracles: observation %s: %w", o.ObsID, err)
	}
	whole, amb := q, false
	if o.BatchItemIndex != nil {
		slot.Item = *o.BatchItemIndex
		if q.Kind != "batch_check" || slot.Item < 0 || slot.Item >= len(q.Items) {
			return fmt.Errorf("oracles: observation %s: batch item %d of a %s query with %d items", o.ObsID, slot.Item, q.Kind, len(q.Items))
		}
		q, amb = BatchItem(q, slot.Item)
	}
	v.seq(slot, u, q, whole, cursor, amb).add(o, v.Rx)
	return nil
}

func (v *View) seq(slot Slot, u *UnitInfo, q, whole ir.Query, cursor int, amb bool) *Seq {
	s := v.bySlot[slot]
	if s == nil {
		f := v.freshness(u, slot.Config, q, cursor)
		s = &Seq{Slot: slot, U: u, Q: q, Whole: whole, Cursor: cursor, Fresh: f, St: u.State(f.Cursor), AmbiguousCtx: amb}
		v.bySlot[slot] = s
	}
	return s
}

// freshness memoises FreshnessOf, which depends on the query only through
// its consistency.
func (v *View) freshness(u *UnitInfo, config string, q ir.Query, cursor int) Freshness {
	mode, token := "", ""
	if q.Consistency != nil {
		mode, token = q.Consistency.Mode, q.Consistency.TokenRef
	}
	k := fmt.Sprintf("%s|%s|%d|%s|%s", u.Unit.UnitID, config, cursor, mode, token)
	f, ok := v.fresh[k]
	if !ok {
		f = FreshnessOf(v.In.Ctx.Profile, v.Config(config), u.Unit, q, cursor)
		v.fresh[k] = f
	}
	return f
}

func (s *Seq) add(o ir.Observation, rx Relax) {
	s.Answers = append(s.Answers, Answer{Repeat: o.RepeatIndex, Obs: o, Out: OutcomeOf(rx, o)})
}

// fanOutBatchErrors turns a whole-request batch error into the same error on
// every item: the two must compare as equal (the reachability probe).
func (v *View) fanOutBatchErrors() {
	var whole []*Seq
	for _, s := range v.bySlot {
		if s.Q.Kind == "batch_check" && s.Item < 0 {
			whole = append(whole, s)
		}
	}
	for _, s := range whole {
		delete(v.bySlot, s.Slot)
		for i := range s.Q.Items {
			q, amb := BatchItem(s.Q, i)
			slot := s.Slot
			slot.Item = i
			for _, a := range s.Answers {
				if a.Out.Err != nil {
					t := v.seq(slot, s.U, q, s.Whole, s.Cursor, amb)
					if _, have := t.At(a.Repeat); !have {
						t.Answers = append(t.Answers, a)
					}
				}
			}
		}
	}
}

func queryOf(u ir.Unit, s Slot) (q ir.Query, cursor int, err error) {
	if s.Source == "opseq" {
		if s.Query < 0 || s.Query >= len(u.Opseq) || u.Opseq[s.Query].Query == nil {
			return q, 0, fmt.Errorf("opseq[%d] is not a query", s.Query)
		}
		return *u.Opseq[s.Query].Query, s.Query, nil
	}
	if s.Query < 0 || s.Query >= len(u.Queries) {
		return q, 0, fmt.Errorf("query index %d out of range", s.Query)
	}
	return u.Queries[s.Query], len(u.Opseq), nil
}

// BatchItem is item i of batch q as a stand-alone check. ambiguous is set if
// both the batch and the item carry a context.
func BatchItem(q ir.Query, i int) (it ir.Query, ambiguous bool) {
	it = q.Items[i]
	it.Kind = "check"
	if len(q.Context) > 0 {
		if len(it.Context) > 0 {
			ambiguous = true
		} else {
			it.Context = q.Context
		}
	}
	it.ContextualTuples = append(append([]ir.Tuple(nil), q.ContextualTuples...), it.ContextualTuples...)
	if it.Consistency == nil {
		it.Consistency = q.Consistency
	}
	return it, ambiguous
}

func (v *View) less(a, b *Seq) bool {
	switch {
	case a.U.Base != b.U.Base:
		return a.U.Base
	case a.UnitID != b.UnitID:
		return a.UnitID < b.UnitID
	case a.Build != b.Build:
		return a.Build < b.Build
	case a.Config != b.Config:
		return a.Config < b.Config
	case a.Source != b.Source:
		return a.Source == "opseq" // opseq queries run before the final ones
	case a.Query != b.Query:
		return a.Query < b.Query
	}
	return a.Item < b.Item
}

// Lookup returns the sequence of a slot, nil if it was not observed.
func (v *View) Lookup(s Slot) *Seq { return v.bySlot[s] }

// Own reports whether s adds something to the base unit's observations: its
// own queries, an O4/O5 variant's, or the extra queries of a co-located unit
// (whose other queries repeat the base's).
func (v *View) Own(s *Seq) bool {
	if s.U.Base || !s.U.Derived.CoLocate {
		return true
	}
	return s.Source == "final" && s.U.Derived.QueryMap[s.Query] < 0
}

// Pooled reports whether s belongs to the base unit's process and cache
// lifetime: the base unit itself or a co-located derivation.
func (v *View) Pooled(s *Seq) bool { return s.U.Base || s.U.Derived.CoLocate }

// Config returns the axis values of a config id.
func (v *View) Config(id string) contract.Config { return v.In.Configs[id] }

type refAnswer struct {
	v   semantics.Verdict
	w   semantics.Witness
	ok  bool
	why string
}

// RefPoint is the reference verdict on a point query at st. ok is false, with
// a measurement kind, when the reference cannot decide it: no reference, an
// ambiguous state, or a verdict that hangs on a condition (the reference does
// not evaluate conditions until conditions are added to the reference; ALLOW and DENY hold whatever the
// conditions evaluate to, COND decides nothing).
func (v *View) RefPoint(st *State, subj ir.Subject, rel string, obj ir.ObjectRef, ctxTuples []ir.Tuple) (semantics.Verdict, semantics.Witness, bool, string) {
	if v.In.Ref == nil {
		return 0, semantics.Witness{}, false, "skipped_not_admitted"
	}
	if st.Ambiguous {
		return 0, semantics.Witness{}, false, "skipped_ambiguous_state"
	}
	q := ir.Query{Kind: "check", Subject: &subj, Relation: rel, Object: &obj, ContextualTuples: ctxTuples}
	key := fmt.Sprintf("%p|%s", st, CanonJSON(q))
	a, ok := v.refs[key]
	if !ok {
		a = v.evalRef(st, q)
		v.refs[key] = a
	}
	return a.v, a.w, a.ok, a.why
}

func (v *View) evalRef(st *State, q ir.Query) refAnswer {
	d, w, err := v.In.Ref.Evaluate(st.Module, st.Tuples, q)
	switch {
	case err != nil:
		return refAnswer{why: "skipped_reference_refused"}
	case d.Error != nil:
		return refAnswer{why: "skipped_reference_refused"}
	}
	verdict, ok := d.VerdictOf()
	if !ok {
		return refAnswer{why: "skipped_reference_refused"}
	}
	if verdict == semantics.Cond {
		return refAnswer{v: verdict, w: w, why: "skipped_condition"}
	}
	return refAnswer{v: verdict, w: w, ok: true}
}

// Meter counts measurements by kind and detail.
type Meter map[[2]string]int

// Add counts one.
func (m Meter) Add(kind, detail string) { m[[2]string{kind, detail}]++ }

// AddN counts n.
func (m Meter) AddN(kind, detail string, n int) {
	if n > 0 {
		m[[2]string{kind, detail}] += n
	}
}

// Measurements lists the counters in a fixed order.
func (v *View) Measurements() []Measurement {
	keys := make([][2]string, 0, len(v.Meter))
	for k := range v.Meter {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i][0] != keys[j][0] {
			return keys[i][0] < keys[j][0]
		}
		return keys[i][1] < keys[j][1]
	})
	out := make([]Measurement, 0, len(keys))
	for _, k := range keys {
		out = append(out, Measurement{Family: v.Family, Kind: k[0], Detail: k[1], Count: v.Meter[k]})
	}
	return out
}
