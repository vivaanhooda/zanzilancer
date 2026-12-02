package readapi

import (
	"database/sql"
	"encoding/json"
	"os"
	"sort"
	"strings"

	"github.com/VivaanHooda/zanzilancer/core/ir"
)

// benchSubject is the bench_subject of a bundle.json (the columns of the
// store's bench_subjects table, plus the replay unit and the hand-derived
// expected answers per request context, each with its source).
type benchSubject struct {
	SubjectID     string          `json:"subject_id"`
	Engine        string          `json:"engine"`
	Aliases       string          `json:"aliases"`
	Affected      string          `json:"affected"`
	Fixed         string          `json:"fixed"`
	Locus         string          `json:"locus"`
	FaultClass    string          `json:"fault_class"`
	Verification  string          `json:"verification"`
	AdvisoryURL   string          `json:"advisory_url"`
	OracleLabels  []string        `json:"oracle_labels"`
	Source        string          `json:"source"`
	UnitID        string          `json:"unit_id"`
	Expected      []expectedEntry `json:"expected"`
	ExpectedSrc   string          `json:"expected_source"`
	ExtraMetadata json.RawMessage `json:"notes,omitempty"`
}

// expectedEntry is the correct answer for one request context.
type expectedEntry struct {
	Context     map[string]any `json:"context"`
	Check       string         `json:"check"`
	ListObjects []string       `json:"list_objects"`
}

func parseSubject(b *Bundle) (benchSubject, bool) {
	var s benchSubject
	if len(b.BenchSubject) == 0 || json.Unmarshal(b.BenchSubject, &s) != nil || s.SubjectID == "" {
		return s, false
	}
	return s, true
}

func subjectID(b *Bundle) string {
	s, _ := parseSubject(b)
	return s.SubjectID
}

func (s *Server) benchSubjects(q *request) (any, error) {
	q.queryID = "bench.subjects.v1"
	byID := map[string]map[string]any{}
	for _, st := range s.cfg.Stores {
		q.useStore(st)
		rows, err := st.DB.QueryContext(q.ctx, `SELECT subject_id, engine, COALESCE(aliases,''), affected, fixed, locus, fault_class,
		  verification, advisory_url, oracle_labels FROM bench_subjects WHERE public=1`)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id, eng, al, aff, fix, loc, fc, ver, url, labels string
			if err := rows.Scan(&id, &eng, &al, &aff, &fix, &loc, &fc, &ver, &url, &labels); err != nil {
				_ = rows.Close()
				return nil, err
			}
			byID[strings.ToUpper(id)] = map[string]any{"subject_id": id, "engine": eng, "aliases": al, "affected": aff, "fixed": fix,
				"locus": loc, "fault_class": fc, "verification": ver, "advisory_url": url, "oracle_labels": json.RawMessage(labels),
				"replays": 0}
		}
		if err := rows.Close(); err != nil {
			return nil, err
		}
	}
	for _, b := range s.cfg.Bundles {
		sub, ok := parseSubject(b)
		if !ok {
			continue
		}
		k := strings.ToUpper(sub.SubjectID)
		if byID[k] == nil {
			byID[k] = map[string]any{"subject_id": sub.SubjectID, "engine": sub.Engine, "aliases": sub.Aliases, "affected": sub.Affected,
				"fixed": sub.Fixed, "locus": sub.Locus, "fault_class": sub.FaultClass, "verification": sub.Verification,
				"advisory_url": sub.AdvisoryURL, "oracle_labels": sub.OracleLabels, "source": sub.Source, "replays": 0}
		}
		n := 0
		for _, st := range s.cfg.Stores {
			if st.Bundle == b {
				n += len(st.IDs())
				for _, id := range st.IDs() {
					q.useCampaign(st, id)
				}
			}
		}
		byID[k]["replays"] = byID[k]["replays"].(int) + n
	}
	keys := make([]string, 0, len(byID))
	for k := range byID {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	items := []map[string]any{}
	for _, k := range keys {
		items = append(items, byID[k])
	}
	return map[string]any{"items": items}, nil
}

// Step is one answer of a replay, in issue order.
type Step struct {
	Seq            int             `json:"seq"`
	ConfigID       string          `json:"config_id"`
	QuerySource    string          `json:"query_source"`
	QueryIndex     int             `json:"query_index"`
	BatchItemIndex *int            `json:"batch_item_index"`
	RepeatIndex    int             `json:"repeat_index"`
	OpCursor       int             `json:"op_cursor"`
	API            string          `json:"api"`
	Request        ir.Query        `json:"request"`
	Verdict        *string         `json:"verdict"`
	Items          []string        `json:"items"` // list answers; null for other APIs
	ErrorClass     *string         `json:"error_class"`
	Expected       any             `json:"expected"` // hand-derived truth for this context, or null
	Wrong          *bool           `json:"wrong"`    // answer differs from expected, or null
	Decision       json.RawMessage `json:"decision"`
	LatencyUS      int64           `json:"latency_us"`
	ObsID          string          `json:"obs_id"`
	Discrepancies  []string        `json:"discrepancies"` // visible disc ids naming this observation
}

func (s *Server) benchReplays(q *request) (any, error) {
	q.queryID = "bench.replays.v1"
	id := q.PathValue("id")
	var out []map[string]any
	for _, b := range s.cfg.Bundles {
		sub, ok := parseSubject(b)
		if !ok || !strings.EqualFold(sub.SubjectID, id) {
			continue
		}
		for _, st := range s.cfg.Stores {
			if st.Bundle != b {
				continue
			}
			for _, cid := range st.IDs() {
				r, err := replayOf(q, st, cid, sub)
				if err != nil {
					return nil, err
				}
				out = append(out, r)
			}
		}
		if out == nil {
			continue
		}
		return map[string]any{"subject": sub, "replays": out,
			"order":         "issue order of runner/worker/protocol.go Slots: opseq queries in place, then final queries; each query k times in a row; batch items in order. Each engine config ran in its own engine process.",
			"expected_note": "expected answers are hand-derived in " + sub.ExpectedSrc + "; the reference semantics does not evaluate conditions yet"}, nil
	}
	return nil, errNotFound
}

func replayOf(q *request, st *Store, cid string, sub benchSubject) (map[string]any, error) {
	q.useCampaign(st, cid)
	c, err := readCampaign(q.ctx, st, cid)
	if err != nil {
		return nil, err
	}
	it, hid, err := q.campaignItem(st, c)
	if err != nil {
		return nil, err
	}
	q.addHidden(hid)
	cfgs, err := configsOf(q.ctx, st, cid)
	if err != nil {
		return nil, err
	}
	builds := []map[string]any{}
	rows, err := st.DB.QueryContext(q.ctx, `SELECT engine_build_id, engine, version, source, mode, COALESCE(arch,''), emulated FROM engine_builds
	  WHERE engine_build_id IN (SELECT DISTINCT engine_build_id FROM observations WHERE campaign_id=?) ORDER BY 1`, cid)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var bid, eng, ver, src, mode, arch string
		var emu int
		if err := rows.Scan(&bid, &eng, &ver, &src, &mode, &arch, &emu); err != nil {
			_ = rows.Close()
			return nil, err
		}
		builds = append(builds, map[string]any{"engine_build_id": bid, "engine": eng, "version": ver, "source": src, "mode": mode,
			"arch": arch, "emulated": emu == 1})
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	// Visible discrepancies, and which observations they name.
	byObs := map[string][]string{}
	discs := []map[string]any{}
	drows, err := st.DB.QueryContext(q.ctx, `SELECT `+discCols+`, d.disc_json FROM discrepancies d JOIN triage_current tc ON tc.disc_id = d.disc_id
	  WHERE d.campaign_id=? AND tc.public_ok=1 ORDER BY d.disc_id`, cid)
	if err != nil {
		return nil, err
	}
	for drows.Next() {
		var raw string
		d, err := scanDisc(tailScan{drows, &raw})
		if err != nil {
			_ = drows.Close()
			return nil, err
		}
		var dj struct {
			ObservationIDs []string `json:"observation_ids"`
		}
		_ = json.Unmarshal([]byte(raw), &dj)
		for _, o := range dj.ObservationIDs {
			byObs[o] = append(byObs[o], d.DiscID)
		}
		discs = append(discs, map[string]any{"summary": d, "observation_ids": dj.ObservationIDs})
	}
	if err := drows.Close(); err != nil {
		return nil, err
	}
	// Units: the subject's unit first, then the derived ones.
	urows, err := st.DB.QueryContext(q.ctx, `SELECT unit_id, unit_json FROM units WHERE campaign_id=? ORDER BY unit_id <> ?, unit_id`, cid, sub.UnitID)
	if err != nil {
		return nil, err
	}
	type unitDoc struct {
		id  string
		raw string
	}
	var units []unitDoc
	for urows.Next() {
		var u unitDoc
		if err := urows.Scan(&u.id, &u.raw); err != nil {
			_ = urows.Close()
			return nil, err
		}
		units = append(units, u)
	}
	if err := urows.Close(); err != nil {
		return nil, err
	}
	outUnits := []map[string]any{}
	for _, ud := range units {
		var u ir.Unit
		if err := json.Unmarshal([]byte(ud.raw), &u); err != nil {
			return nil, err
		}
		steps, err := stepsOf(q, st, cid, u, sub, byObs)
		if err != nil {
			return nil, err
		}
		role := "subject unit"
		if ud.id != sub.UnitID {
			role = "derived: " + derivedRule(u)
		}
		outUnits = append(outUnits, map[string]any{"unit_id": ud.id, "role": role, "unit": json.RawMessage(ud.raw), "steps": steps})
	}
	return map[string]any{"campaign": it, "engine_builds": builds, "configs": cfgs, "units": outUnits, "discrepancies": discs}, nil
}

// tailScan scans the DiscItem columns plus one more, from Rows.
type tailScan struct {
	rows *sql.Rows
	tail *string
}

func (t tailScan) Scan(dst ...any) error { return t.rows.Scan(append(dst, t.tail)...) }

// derivedRule is the oracle rule that derived a unit (its last generator rule
// naming a family), or "".
func derivedRule(u ir.Unit) string {
	r := u.Provenance.GeneratorRules
	for i := len(r) - 1; i >= 0; i-- {
		if len(r[i]) > 3 && r[i][0] == 'o' && r[i][2] == ':' {
			return r[i]
		}
	}
	return ""
}

func stepsOf(q *request, st *Store, cid string, u ir.Unit, sub benchSubject, byObs map[string][]string) ([]Step, error) {
	rows, err := st.DB.QueryContext(q.ctx, `SELECT `+obsCols+` FROM observations WHERE campaign_id=? AND unit_id=?
	  ORDER BY config_id, query_source = 'final', query_index, repeat_index, COALESCE(batch_item_index, -1)`, cid, u.UnitID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	steps := []Step{}
	for rows.Next() {
		o, err := scanObs(rows)
		if err != nil {
			return nil, err
		}
		qr, _, err := queryOf(u, o.QuerySource, o.QueryIndex)
		if err != nil {
			return nil, err
		}
		if o.BatchItemIndex != nil && *o.BatchItemIndex < len(qr.Items) {
			qr = qr.Items[*o.BatchItemIndex]
		}
		stp := Step{Seq: len(steps) + 1, ConfigID: o.ConfigID, QuerySource: o.QuerySource, QueryIndex: o.QueryIndex,
			BatchItemIndex: o.BatchItemIndex, RepeatIndex: o.RepeatIndex, OpCursor: o.OpCursor, API: o.API, Request: qr,
			Verdict: o.Verdict, ErrorClass: o.ErrorClass, Decision: o.Decision, LatencyUS: o.LatencyUS, ObsID: o.ObsID,
			Discrepancies: byObs[o.ObsID]}
		if stp.Discrepancies == nil {
			stp.Discrepancies = []string{}
		}
		var dec struct {
			Enum *struct {
				Items []struct {
					Type string `json:"type"`
					ID   string `json:"id"`
				} `json:"items"`
			} `json:"enum"`
		}
		if json.Unmarshal(o.Decision, &dec) == nil && dec.Enum != nil {
			stp.Items = []string{}
			for _, x := range dec.Enum.Items {
				stp.Items = append(stp.Items, x.Type+":"+x.ID)
			}
			sort.Strings(stp.Items)
		}
		expect(&stp, sub.Expected, u.UnitID == sub.UnitID)
		steps = append(steps, stp)
	}
	return steps, rows.Err()
}

// expect fills Expected and Wrong from the hand-derived answers, matching the
// request context exactly. List answers name objects, which derived units
// may rename, so they are compared on the subject's own unit only.
func expect(s *Step, ex []expectedEntry, subjectUnit bool) {
	ctx, err := json.Marshal(s.Request.Context)
	if err != nil {
		return
	}
	for _, e := range ex {
		c, err := json.Marshal(e.Context)
		if err != nil || string(c) != string(ctx) {
			continue
		}
		switch s.Request.Kind {
		case "check":
			if e.Check == "" {
				return
			}
			s.Expected = e.Check
			if s.Verdict != nil {
				w := *s.Verdict != e.Check
				s.Wrong = &w
			}
		case "list_objects":
			if e.ListObjects == nil || !subjectUnit {
				return
			}
			want := append([]string{}, e.ListObjects...)
			sort.Strings(want)
			s.Expected = want
			if s.Items != nil {
				w := strings.Join(want, ",") != strings.Join(s.Items, ",")
				s.Wrong = &w
			}
		}
		return
	}
}

func (s *Server) divergences(q *request) (any, error) {
	q.queryID = "divergences.v1"
	for _, b := range s.cfg.Bundles {
		f := b.File("divergences")
		if f == "" {
			continue
		}
		raw, err := os.ReadFile(f)
		if err != nil {
			return nil, err
		}
		q.useFile(displayPath(s.cfg.Root, f), b.fileSHA("divergences"))
		if b.Kind == SourceFixture {
			q.fileSource = SourceFixture
		}
		return json.RawMessage(raw), nil
	}
	return nil, errNotFound
}
