package o1

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"github.com/VivaanHooda/zanzilancer/core/ir"
	"github.com/VivaanHooda/zanzilancer/core/oracles/internal/base"
	"github.com/VivaanHooda/zanzilancer/core/semantics"
)

// Units whose module is not stratified (D23). The well-founded reference
// sorts every fact into three classes:
//
//	cycle_free  no negative cycle is involved: judged like any other fact
//	definite    the fact has one answer, but engines may follow their own cycle
//	            convention on the way: measured, never a violation
//	undefined   the fact has no answer: ALLOW is a violation only if the profile
//	            promises to fail closed, and DENY or an error never is
//
// This was designed after CVE-2024-31452, whose published trigger is an
// undefined fact. A detection of that CVE by O1.undefined_fail_closed is not
// independent evidence. The counters below are kept apart from "comparisons",
// so that every result can be reported with and without this file.

const undefinedFailClosed = "O1.undefined_fail_closed"

// Measurement kinds of this file. Points and list items both count one, except
// comparisons_cycle_free, which counts answers, as "comparisons" does.
const (
	kindCycleFree         = "comparisons_cycle_free"
	kindDefiniteEqual     = "definite_equal"
	kindDefiniteDiffers   = "definite_differs"
	kindUndefinedAllow    = "undefined_allow" // not a discrepancy: no promise
	kindUndefinedPromised = "undefined_allow_promised_fail_closed"
	kindUndefinedDeny     = "undefined_deny"
	kindUndefinedCond     = "undefined_cond"
	kindUnsupported       = "skipped_wf_unsupported"
)

// promisesFailClosed: the profile says, with evidence, that an answer that
// hangs on a negative cycle is never ALLOW.
func promisesFailClosed(p ir.Profile) bool {
	f, ok := p.Features["negative_cycle"]
	return ok && f.Level == "supported" && f.Note == "fail_closed" && len(f.Evidence) > 0
}

type wellFounded struct {
	promised bool
	facts    map[string]wfAnswer
}

type wfAnswer struct {
	fact semantics.WFFact
	why  string // measurement kind if there is no fact
}

// wellFounded judges one answer on a unit that is not admitted.
func (e *eval) wellFounded(s *base.Seq, a base.Answer) {
	m := e.v.Meter
	switch {
	case !a.Out.IsPoint && a.Out.Dec.Enum == nil:
		return
	case s.Q.Kind != "check" && s.Q.Kind != "list_objects":
		m.Add("skipped_not_admitted", "") // list_subjects has no well-founded reference
		return
	case s.St.Ambiguous:
		m.Add("skipped_ambiguous_state", "")
		return
	case a.Out.IsPoint:
		if f, ok := base.FactOf(s.St, s.Q, nil); ok && e.wfClaim(s, a, f, base.PointClaim(a.Out)) {
			m.Add(kindCycleFree, s.API())
		}
		return
	}
	d, err := e.v.In.RefWF.EvaluateWF(s.St.Module, s.St.Tuples, s.Q)
	if why := refused(d, err); why != "" {
		m.Add(why, "")
		return
	}
	known := base.Outcome{Dec: ir.Decision{Enum: &ir.Enum{}}}
	for _, it := range d.Items {
		known.Dec.Enum.Items = append(known.Dec.Enum.Items, ir.Subject{Type: it.Object.Type, ID: it.Object.ID})
	}
	compared := false
	for _, it := range base.Candidates(s.St, s.Q, a.Out, known) {
		f, ok := base.FactOf(s.St, s.Q, &it)
		in := base.Member(e.v.Rx, s.Q, a.Out, it)
		if !ok || in == base.Unknown {
			continue
		}
		c := base.MemberClaim(in == base.Yes)
		if listedAsCond(a.Out.Dec.Enum, it) {
			c.V = semantics.Cond
		}
		compared = e.wfClaim(s, a, f, c) || compared
	}
	if compared {
		m.Add(kindCycleFree, s.API())
	}
}

// listedAsCond: the engine lists the item, but only conditionally.
func listedAsCond(e *ir.Enum, s ir.Subject) bool {
	for i, it := range e.Items {
		if it == s && len(e.ItemVerdicts) == len(e.Items) {
			return e.ItemVerdicts[i] == semantics.Cond.String()
		}
	}
	return false
}

// wfClaim judges what an answer says about one fact. It reports whether the
// fact was cycle_free, so that the claim was compared.
func (e *eval) wfClaim(s *base.Seq, a base.Answer, f base.Fact, c base.Claim) bool {
	m, detail := e.v.Meter, s.API()
	w := e.wfFact(f)
	if w.why != "" {
		m.Add(w.why, "")
		return false
	}
	truth := semantics.Deny
	if w.fact.Verdict == semantics.WFAllow {
		truth = semantics.Allow
	}
	reflexive := e.v.Rx.Reflexive && f.Subj.Relation != ""
	switch w.fact.Class {
	case semantics.WFCycleFree:
		switch {
		case c.Agrees(truth):
		case reflexive:
			m.Add("relaxed_reflexive_userset", "")
		case c.Member:
			e.addOnce("O1.ref_enum_lattice", s, a, f, c)
		default:
			e.add("O1.ref_equal", s, a, f, c)
		}
		return true
	case semantics.WFDefinite:
		if c.Agrees(truth) {
			m.Add(kindDefiniteEqual, detail)
		} else {
			m.Add(kindDefiniteDiffers, detail)
		}
	case semantics.WFUnknown:
		switch {
		case c.V == semantics.Deny:
			m.Add(kindUndefinedDeny, detail)
		case c.V == semantics.Cond:
			m.Add(kindUndefinedCond, detail)
		case reflexive:
			m.Add("relaxed_reflexive_userset", "")
		case e.wf.promised:
			m.Add(kindUndefinedPromised, detail)
			e.addOnce(undefinedFailClosed, s, a, f, c)
		default:
			m.Add(kindUndefinedAllow, detail)
		}
	}
	return false
}

// addOnce keeps the first disputed item of an answer; add groups by query, so
// a second one would only repeat the observation.
func (e *eval) addOnce(inv string, s *base.Seq, a base.Answer, f base.Fact, c base.Claim) {
	for _, k := range e.order {
		g := e.groups[k]
		if n := len(g.f.Obs); g.f.Invariant == inv && n > 0 && g.f.Obs[n-1].ObsID == a.Obs.ObsID {
			return
		}
	}
	e.add(inv, s, a, f, c)
}

func (e *eval) wfFact(f base.Fact) wfAnswer {
	q := ir.Query{Kind: "check", Subject: &f.Subj, Relation: f.Rel, Object: &f.Obj, ContextualTuples: f.CtxTuples}
	key := fmt.Sprintf("%p|%s", f.St, base.CanonJSON(q))
	w, ok := e.wf.facts[key]
	if !ok {
		d, err := e.v.In.RefWF.EvaluateWF(f.St.Module, f.St.Tuples, q)
		if w.why = refused(d, err); w.why == "" {
			w.fact = *d.Fact
		}
		e.wf.facts[key] = w
	}
	return w
}

// refused is the measurement kind for a query without a well-founded answer.
func refused(d semantics.WFDecision, err error) string {
	switch {
	case err == nil && d.Error == nil:
		return ""
	case err == nil && d.Error.Class == semantics.ClassUnsupported:
		return kindUnsupported
	}
	return "skipped_reference_refused"
}

// cycleFree is the well-founded reference as a plain one that only answers
// cycle_free checks. View.Report resolves discrepancies with it.
type cycleFree struct{ ref base.WFReference }

var errNotCycleFree = errors.New("o1: not a cycle-free check")

func (c cycleFree) Evaluate(m ir.Module, g []ir.Tuple, q ir.Query) (semantics.Decision, semantics.Witness, error) {
	d, err := c.ref.EvaluateWF(m, g, q)
	if err != nil {
		return semantics.Decision{}, semantics.Witness{}, err
	}
	if d.Fact == nil || d.Fact.Class != semantics.WFCycleFree {
		return semantics.Decision{}, semantics.Witness{}, errNotCycleFree
	}
	v := string(d.Fact.Verdict)
	return semantics.Decision{Decision: ir.Decision{API: "check", Verdict: &v}}, semantics.Witness{}, nil
}

// resolveUndefined completes the record of an undefined fact. Report cannot,
// since there is no reference verdict to resolve it by: the well-founded
// reference says that no verdict exists, and the promise says that ALLOW is
// then wrong. member: the fact was an item of an enumeration (D23).
func resolveUndefined(d ir.Discrepancy, member bool) ir.Discrepancy {
	d.ReferenceVerdict = nil
	d.ResolvedBy, d.Direction, d.FaultClass = "O1", "false_allow", "F1"
	if member {
		d.Direction, d.FaultClass = "over_report", "F3"
	}
	d.Signature.Direction = d.Direction
	d.SignatureSHA = base.SignatureSHA(d.Signature)
	d.DiscID = discID(d)
	return d
}

// discID is the id rule of View.Report (contracts/v3 "IDs").
func discID(d ir.Discrepancy) string {
	d.DiscID = ""
	sum := sha256.Sum256([]byte(strings.Replace(string(base.CanonJSON(d)), `"disc_id":"",`, "", 1)))
	return "d_" + hex.EncodeToString(sum[:])[:16]
}
