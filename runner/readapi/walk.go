package readapi

import (
	"database/sql"
	"encoding/json"
	"errors"
)

// walkPick is the discrepancy the /x/walkthrough routes describe.
type walkPick struct {
	st   *Store
	d    DiscItem
	raw  json.RawMessage
	obs  []ObsItem
	unit unitRow
}

// pickDisc chooses the scene's discrepancy: ?disc=, else the first visible
// one by disc_id of ?family= (default O2) in ?campaign= or, by default, the
// served seeded-fault campaigns in store order, whose observations include
// one on its own unit (so the witness explains a real answer).
func (s *Server) pickDisc(q *request) (*walkPick, error) {
	v := q.URL.Query()
	if id := v.Get("disc"); id != "" {
		st, d, raw, err := s.findDisc(q.ctx, id)
		if err != nil {
			return nil, err
		}
		return s.loadPick(q, st, d, raw)
	}
	fam := v.Get("family")
	if fam == "" {
		fam = "O2"
	}
	if !oneOf(fam, families...) {
		return nil, badRequest("family %q: want O1..O6", fam)
	}
	want := v.Get("campaign")
	for _, st := range s.cfg.Stores {
		for _, cid := range st.IDs() {
			if want != "" && cid != want {
				continue
			}
			c, err := readCampaign(q.ctx, st, cid)
			if err != nil {
				return nil, err
			}
			if want == "" && len(c.fields().SeededFaultSet) == 0 {
				continue
			}
			p, err := s.firstOwnUnit(q, st, cid, fam)
			if err != nil || p != nil {
				return p, err
			}
		}
	}
	return nil, errNotFound
}

func (s *Server) firstOwnUnit(q *request, st *Store, cid, fam string) (*walkPick, error) {
	rows, err := st.DB.QueryContext(q.ctx, `SELECT `+discCols+`, d.disc_json FROM discrepancies d JOIN triage_current tc ON tc.disc_id = d.disc_id
	  WHERE d.campaign_id=? AND d.family=? AND tc.public_ok=1 ORDER BY d.disc_id LIMIT 200`, cid, fam)
	if err != nil {
		return nil, err
	}
	type cand struct {
		d   DiscItem
		raw string
	}
	var cs []cand
	for rows.Next() {
		var c cand
		if c.d, err = scanDisc(tailScan{rows, &c.raw}); err != nil {
			_ = rows.Close()
			return nil, err
		}
		cs = append(cs, c)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	for _, c := range cs {
		p, err := s.loadPick(q, st, c.d, json.RawMessage(c.raw))
		if err != nil {
			return nil, err
		}
		for _, o := range p.obs {
			if o.UnitID == c.d.UnitID {
				return p, nil
			}
		}
	}
	return nil, nil
}

func (s *Server) loadPick(q *request, st *Store, d DiscItem, raw json.RawMessage) (*walkPick, error) {
	var dj struct {
		ObservationIDs []string `json:"observation_ids"`
	}
	if err := json.Unmarshal(raw, &dj); err != nil {
		return nil, err
	}
	obs, err := observationsByID(q.ctx, st, d.CampaignID, dj.ObservationIDs)
	if err != nil {
		return nil, err
	}
	u, err := readUnit(q.ctx, st, d.CampaignID, d.UnitID)
	if err != nil {
		return nil, err
	}
	q.useCampaign(st, d.CampaignID)
	return &walkPick{st: st, d: d, raw: raw, obs: obs, unit: u}, nil
}

func (s *Server) walkUnit(q *request) (any, error) {
	q.queryID = "x.walkthrough.unit.v1"
	p, err := s.pickDisc(q)
	if err != nil {
		return nil, err
	}
	var shape, gen string
	var strat int
	if err := p.st.DB.QueryRowContext(q.ctx, `SELECT shape_sha, generator, admitted_stratified FROM units WHERE campaign_id=? AND unit_id=?`,
		p.d.CampaignID, p.d.UnitID).Scan(&shape, &gen, &strat); err != nil {
		return nil, err
	}
	return map[string]any{"discrepancy": p.d, "unit_id": p.unit.ID, "unit": p.unit.Raw, "shape_sha": shape, "generator": gen,
		"admitted_stratified": strat == 1, "size": map[string]int{"tuples": p.unit.Tuples, "relations": p.unit.Relations, "ops": p.unit.NumOps}}, nil
}

func (s *Server) walkWitness(q *request) (any, error) {
	q.queryID = "x.walkthrough.witness.v1"
	p, err := s.pickDisc(q)
	if err != nil {
		return nil, err
	}
	for _, o := range p.obs {
		if o.UnitID != p.unit.ID {
			continue
		}
		w, v, note, err := witnessOf(p.unit.Raw, o.QuerySource, o.QueryIndex, o.BatchItemIndex)
		if err != nil {
			return nil, err
		}
		var u struct {
			Queries json.RawMessage `json:"queries"`
		}
		_ = json.Unmarshal(p.unit.Raw, &u)
		return map[string]any{"discrepancy": p.d, "unit_id": p.unit.ID, "query_source": o.QuerySource, "query_index": o.QueryIndex,
			"batch_item_index": o.BatchItemIndex, "reference_answer": v, "witness_graph": w, "witness_note": note,
			"engine_answer": o.Verdict, "engine_decision": o.Decision}, nil
	}
	return nil, errNotFound
}

func (s *Server) walkComparison(q *request) (any, error) {
	q.queryID = "x.walkthrough.comparison.v1"
	p, err := s.pickDisc(q)
	if err != nil {
		return nil, err
	}
	cfgs := []ConfigItem{}
	seen := map[string]bool{}
	for _, o := range p.obs {
		if seen[o.ConfigID] {
			continue
		}
		seen[o.ConfigID] = true
		var c ConfigItem
		var axes string
		if err := p.st.DB.QueryRowContext(q.ctx, `SELECT config_id, engine, axes_json FROM configs WHERE config_id=?`, o.ConfigID).
			Scan(&c.ConfigID, &c.Engine, &axes); err != nil {
			return nil, err
		}
		c.Axes = json.RawMessage(axes)
		cfgs = append(cfgs, c)
	}
	return map[string]any{"discrepancy": p.d, "disc": p.raw, "observations": p.obs, "configs": cfgs}, nil
}

func (s *Server) walkPipeline(q *request) (any, error) {
	q.queryID = "x.walkthrough.pipeline.v1"
	p, err := s.pickDisc(q)
	if err != nil {
		return nil, err
	}
	st, cid := p.st, p.d.CampaignID
	c, err := readCampaign(q.ctx, st, cid)
	if err != nil {
		return nil, err
	}
	it, hid, err := q.campaignItem(st, c)
	if err != nil {
		return nil, err
	}
	q.addHidden(hid)
	var sum struct {
		Plan struct {
			BaseUnits    int `json:"base_units"`
			DerivedUnits int `json:"derived_units"`
			Issued       int `json:"issued"`
			Observations int `json:"observations"`
		} `json:"plan"`
		Measurements []struct {
			Family string `json:"family"`
			Kind   string `json:"kind"`
			Count  int64  `json:"count"`
		} `json:"measurements"`
	}
	if len(c.Summary) > 0 {
		if err := json.Unmarshal(c.Summary, &sum); err != nil {
			return nil, err
		}
	}
	cfgs, err := configsOf(q.ctx, st, cid)
	if err != nil {
		return nil, err
	}
	var comparisons any = "withheld: the campaign has non-public discrepancies"
	if hid == 0 {
		cmp := map[string]int64{}
		for _, m := range sum.Measurements {
			if m.Kind == "comparisons" {
				cmp[m.Family] = m.Count
			}
		}
		comparisons = cmp
	}
	byFam, err := grouped(q.ctx, st, `SELECT family, count(*) FROM discrepancies d WHERE campaign_id=? AND `+visible+` GROUP BY 1`, cid)
	if err != nil {
		return nil, err
	}
	var mins int
	if err := st.DB.QueryRowContext(q.ctx, `SELECT count(*) FROM minimizations m JOIN discrepancies d USING (disc_id) WHERE d.campaign_id=?`, cid).
		Scan(&mins); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	stages := []map[string]any{
		{"stage": "generator", "status": "built", "base_units": sum.Plan.BaseUnits},
		{"stage": "witness synthesis", "status": "built", "units": sum.Plan.BaseUnits},
		{"stage": "planner", "status": "built", "configs": len(cfgs), "derived_units": sum.Plan.DerivedUnits},
		{"stage": "engine", "status": "built", "issued_queries": sum.Plan.Issued, "observations": it.Observations},
		{"stage": "oracles", "status": "built", "comparisons_by_family": comparisons},
		{"stage": "store", "status": "built", "public_discrepancies_by_family": byFam, "public_discrepancies": it.Discrepancies},
		{"stage": "minimiser", "status": "next: not built yet", "minimizations": mins},
	}
	return map[string]any{"campaign": it, "stages": stages, "example": p.d}, nil
}

func (s *Server) walkOracles(q *request) (any, error) {
	q.queryID = "x.walkthrough.oracles.v1"
	out := map[string]any{}
	for _, fam := range families {
		var pick *walkPick
		for _, st := range s.cfg.Stores {
			for _, cid := range st.IDs() {
				p, err := s.firstOwnUnit(q, st, cid, fam)
				if err != nil {
					return nil, err
				}
				if p != nil {
					pick = p
					break
				}
			}
			if pick != nil {
				break
			}
		}
		if pick == nil {
			out[fam] = map[string]any{"example": nil, "note": "no public discrepancy of this family in the served stores"}
			continue
		}
		axes := map[string]json.RawMessage{}
		for _, o := range pick.obs {
			var a string
			if err := pick.st.DB.QueryRowContext(q.ctx, `SELECT axes_json FROM configs WHERE config_id=?`, o.ConfigID).Scan(&a); err != nil {
				return nil, err
			}
			axes[o.ConfigID] = json.RawMessage(a)
		}
		out[fam] = map[string]any{"example": pick.d, "observations": pick.obs, "configs": axes}
	}
	return out, nil
}
