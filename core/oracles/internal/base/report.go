package base

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"

	"github.com/VivaanHooda/zanzilancer/core/ir"
	"github.com/VivaanHooda/zanzilancer/core/semantics"
)

// Fact is a disputed point judgement ⟦rel⟧(obj, subj) at a state.
type Fact struct {
	St        *State
	Subj      ir.Subject
	Rel       string
	Obj       ir.ObjectRef
	CtxTuples []ir.Tuple
	// Context reports that the query carries a request context. The reference
	// ignores it, so it decides the fact only when the verdict is not COND.
	Context bool
}

// FactOf is the fact a point query asks, or, with item, the membership of
// item in an enumeration query. ok is false for other queries.
func FactOf(st *State, q ir.Query, item *ir.Subject) (Fact, bool) {
	f := Fact{St: st, Rel: q.Relation, CtxTuples: q.ContextualTuples, Context: len(q.Context) > 0}
	switch {
	case q.Kind == "check" && q.Subject != nil && q.Object != nil:
		f.Subj, f.Obj = *q.Subject, *q.Object
	case q.Kind == "list_objects" && item != nil && q.Subject != nil:
		f.Subj, f.Obj = *q.Subject, ir.ObjectRef{Type: item.Type, ID: item.ID}
	case q.Kind == "list_subjects" && item != nil && q.Object != nil:
		f.Subj, f.Obj = *item, *q.Object
	default:
		return f, false
	}
	return f, true
}

// Claim is what one side says about the fact. Membership claims only
// distinguish DENY from the rest.
type Claim struct {
	V      semantics.Verdict
	Member bool // from an enumeration
	OK     bool // false: an error, no claim
}

// PointClaim and MemberClaim build claims.
func PointClaim(o Outcome) Claim { return Claim{V: o.V, OK: o.IsPoint} }

// MemberClaim is the claim of an enumeration that has (or lacks) the item.
func MemberClaim(has bool) Claim {
	if has {
		return Claim{V: semantics.Allow, Member: true, OK: true}
	}
	return Claim{V: semantics.Deny, Member: true, OK: true}
}

// Agrees reports whether the claim is compatible with truth.
func (c Claim) Agrees(truth semantics.Verdict) bool {
	if c.Member {
		return (c.V == semantics.Deny) == (truth == semantics.Deny)
	}
	return c.V == truth
}

func (c Claim) direction(truth semantics.Verdict) string {
	switch {
	case c.Member && c.V > truth:
		return "over_report"
	case c.Member:
		return "under_report"
	case c.V > truth:
		return "false_allow"
	}
	return "false_deny"
}

// Finding is a violation before it becomes a record.
type Finding struct {
	Invariant string
	U         *UnitInfo
	Related   []string
	Obs       []ir.Observation
	API       string
	AxisPair  string // "" = "-"
	Fact      *Fact
	Claims    []Claim // the sides of the disagreement; the first wrong one sets the direction
	Votes     []Claim // the other configs' answers to the same question, one per config
	// Split: the claims come from one config that contradicts itself. It
	// abstains, but still counts towards the number of configs.
	Split    bool
	Unstable bool // direction is "unstable" if it cannot be resolved
	Enum     bool // an enumeration is involved (F3 when unresolved)
	// MajorityOK allows the majority to decide. It is off where the claims do
	// not answer one and the same question.
	MajorityOK bool
}

// Report turns a finding into a schema-valid record.
func (v *View) Report(f Finding) (ir.Discrepancy, error) {
	d := ir.Discrepancy{CampaignID: v.In.Ctx.Manifest.CampaignID, RunMode: v.In.Ctx.Manifest.RunMode,
		UnitID: f.U.Unit.UnitID, Family: v.Family, InvariantID: f.Invariant, RelatedUnitIDs: f.Related}
	seen := map[string]bool{}
	for _, o := range f.Obs {
		if !seen[o.ObsID] {
			seen[o.ObsID] = true
			d.ObservationIDs = append(d.ObservationIDs, o.ObsID)
		}
	}
	var truth *semantics.Verdict
	path := "-"
	d.ResolvedBy = "none"
	if f.Fact != nil {
		t, w, ok, _ := v.RefPoint(f.Fact.St, f.Fact.Subj, f.Fact.Rel, f.Fact.Obj, f.Fact.CtxTuples)
		if ok {
			truth, d.ResolvedBy = &t, "O1"
			s := t.String()
			d.ReferenceVerdict = &s
		}
		if p := RulePath(w); p != "" {
			path = p
		}
	}
	if truth == nil && f.MajorityOK {
		if m, ok := f.majority(); ok {
			truth, d.ResolvedBy = &m, "majority"
		}
	}
	d.Direction = "unresolved"
	if f.Unstable {
		d.Direction = "unstable"
	}
	if truth != nil {
		resolved := false
		for _, c := range f.Claims {
			if c.OK && !c.Agrees(*truth) {
				d.Direction, resolved = c.direction(*truth), true
				break
			}
		}
		if !resolved {
			d.ResolvedBy = "none" // e.g. an error against a right answer
		}
	}
	d.FaultClass = faultClass(v.Family, d.Direction, f.Enum)
	if f.U.shape == "" {
		h, err := ir.ShapeHash(f.U.Unit)
		if err != nil {
			return d, fmt.Errorf("oracles: shape hash of %s: %w", f.U.Unit.UnitID, err)
		}
		f.U.shape = h
	}
	pair := f.AxisPair
	if pair == "" {
		pair = "-"
	}
	d.Signature = ir.Signature{Family: v.Family, Invariant: f.Invariant, CanonShapeSHA: f.U.shape, RulePath: path,
		ConfigAxisPair: pair, API: f.API, Direction: d.Direction}
	d.SignatureSHA = SignatureSHA(d.Signature)
	id := d
	id.DiscID = ""
	sum := sha256.Sum256(discIdentity(id))
	d.DiscID = "d_" + hex.EncodeToString(sum[:])[:16]
	return d, nil
}

// SignatureSHA is the sha256 of the signature's canonical JSON.
func SignatureSHA(s ir.Signature) string {
	sum := sha256.Sum256(CanonJSON(s))
	return hex.EncodeToString(sum[:])
}

// discIdentity is the canonical record without its id (contracts/v3 "IDs").
// created_at is unset here, so the id is deterministic.
func discIdentity(d ir.Discrepancy) []byte {
	return []byte(strings.Replace(string(CanonJSON(d)), `"disc_id":"",`, "", 1))
}

// majority returns the verdict that more than half of at least three configs
// support. Membership claims only say ALLOW or DENY.
func (f Finding) majority() (semantics.Verdict, bool) {
	votes, n := append([]Claim(nil), f.Votes...), 0
	if f.Split {
		n = 1
	} else {
		votes = append(votes, f.Claims...)
	}
	count := map[semantics.Verdict]int{}
	for _, c := range votes {
		if c.OK {
			n++
			count[c.V]++
		}
	}
	if n < 3 {
		return 0, false
	}
	for v, k := range count {
		if 2*k > n {
			return v, true
		}
	}
	return 0, false
}

func faultClass(family, direction string, enum bool) string {
	switch {
	case family == "O6":
		return "F6"
	case family == "O5":
		return "F4"
	case direction == "false_allow":
		return "F1"
	case direction == "false_deny":
		return "F2"
	case direction == "over_report", direction == "under_report":
		return "F3"
	case enum && family != "O2":
		return "F3"
	}
	return "F5"
}

// RulePath follows the witness from the root to the leaf that settles the
// verdict and joins the expression operators on the way, e.g.
// "exclude>arrow>this". At a branch it prefers the child that forces the
// verdict: the subtract side of an exclusion that denies, the ALLOW arm of a
// union, the DENY arm of an intersection.
func RulePath(w semantics.Witness) string {
	nodes := map[string]semantics.WitnessNode{}
	for _, n := range w.Nodes {
		nodes[n.ID] = n
	}
	kids := map[string][]semantics.WitnessEdge{}
	for _, e := range w.Edges {
		kids[e.From] = append(kids[e.From], e)
	}
	var path []string
	seen := map[string]bool{}
	for id := w.Root; id != "" && !seen[id] && len(path) < 12; {
		seen[id] = true
		n, ok := nodes[id]
		if !ok {
			break
		}
		if n.Kind == semantics.KindExpr && n.ExprOp != "relation" {
			path = append(path, n.ExprOp)
		}
		es := append([]semantics.WitnessEdge(nil), kids[id]...)
		sort.SliceStable(es, func(i, j int) bool { return rank(n, es[i], nodes) < rank(n, es[j], nodes) })
		id = ""
		for _, e := range es {
			if c := nodes[e.To]; c.Kind == semantics.KindExpr {
				id = e.To
				break
			}
		}
	}
	return strings.Join(path, ">")
}

func rank(parent semantics.WitnessNode, e semantics.WitnessEdge, nodes map[string]semantics.WitnessNode) int {
	c := nodes[e.To]
	switch parent.ExprOp {
	case "exclude":
		// A denied exclusion with a subtract edge was denied by it.
		if parent.Verdict == "DENY" && e.Label == "subtract" && c.Verdict != "DENY" {
			return 0
		}
		if e.Label == "base" {
			return 1
		}
		return 2
	default:
		if c.Verdict == parent.Verdict {
			return 0
		}
		return 1
	}
}
