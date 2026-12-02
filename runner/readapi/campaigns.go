package readapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// Registered queries: meta.query_id names one of these, and /x/queries
// lists them with their SQL, so every chart can cite what produced it.
var queries = map[string]string{
	"meta.v1":      `SELECT key, value FROM store_meta; SELECT count(*) FROM campaigns`,
	"campaigns.v1": `SELECT c.campaign_id, c.run_mode, c.started_at, c.rejected_reason, c.manifest_json, e.ended_at, e.status, e.summary_json FROM campaigns c LEFT JOIN campaign_end e USING (campaign_id)`,
	"campaign.counts.v1": `SELECT count(*) FROM units WHERE campaign_id=?; SELECT count(*) FROM observations WHERE campaign_id=?;
SELECT sum(` + visible + `), sum(NOT ` + visible + `) FROM discrepancies d WHERE campaign_id=?`,
	"ts.metrics_ts.v1": `SELECT at_ms, value FROM metrics_ts WHERE campaign_id=? AND metric=? ORDER BY at_ms`,
	"ts.units.v1": `t0 = min(units.created_at) of the campaign; a unit counts at (created_at - t0), cumulative.
SELECT created_at FROM units WHERE campaign_id=?`,
	"ts.decisions.v1": `Observations count at the created_at of their unit (the runner writes a job's units when it starts the job), cumulative.
SELECT u.created_at, count(*) FROM units u JOIN observations o USING (campaign_id, unit_id) WHERE u.campaign_id=? GROUP BY u.unit_id`,
	"ts.throughput_dps.v1":      `ts.decisions.v1 per bucket (not cumulative), divided by the bucket length in seconds`,
	"ts.discrepancies.v1":       `SELECT created_at FROM discrepancies d WHERE campaign_id=? AND ` + visible + `, cumulative`,
	"ts.distinct_signatures.v1": `SELECT min(created_at) FROM discrepancies d WHERE campaign_id=? AND ` + visible + ` GROUP BY signature_sha, cumulative`,
	"ts.coverage_samples.v1":    `SELECT at_ms, covered, total FROM coverage_samples WHERE campaign_id=? AND kind=? ORDER BY at_ms`,
	"discrepancies.v1": `SELECT d.*, tc.state, tc.locus FROM discrepancies d JOIN triage_current tc USING (disc_id)
WHERE d.campaign_id=? AND tc.public_ok=1 [AND d.family=?] [AND tc.state=?] AND d.disc_id > cursor ORDER BY d.disc_id LIMIT ?`,
	"discrepancy.v1": `SELECT d.* FROM discrepancies d WHERE disc_id=? AND ` + visible + `; observations by obs_id; units; configs;
minimizations; triage_events WHERE public_ok=1; witness from core/semantics`,
	"oracle_power.v1": `per campaign: column = seeded_fault_set (or ref control, fault-off, engine@version); per family:
detected = campaigns of the column with >= 1 discrepancy d of the family AND ` + visible + `, total = campaigns of the column`,
	"bench.subjects.v1": `SELECT * FROM bench_subjects WHERE public=1; plus bundle.json bench_subject`,
	"bench.replays.v1": `campaigns of bundles whose bench_subject is the id; observations in issue order
(runner/worker/protocol.go Slots: opseq queries in place, then final queries, each k times in a row, batch items in order)`,
	"divergences.v1":              `bundle file with role "divergences"`,
	"x.validation.v1":             `experiments/results/seeded-validation-run1/summary.json and bench/seeded_faults/catalogue.json`,
	"x.facts.v1":                  `each fact: a regular expression over its source file; the value is the match`,
	"x.findings.v1":               `docs/design/findings_public.json, checked against an allowlist of class-level keys`,
	"x.bundles.v1":                `bundle.json of every served bundle`,
	"x.queries.v1":                `this registry`,
	"x.walkthrough.unit.v1":       `the unit of a visible discrepancy (default: the first by disc_id in the first seeded-fault campaign with one)`,
	"x.walkthrough.witness.v1":    `core/semantics.Evaluate on that unit's query and state`,
	"x.walkthrough.comparison.v1": `the observations and configs of that discrepancy`,
	"x.walkthrough.pipeline.v1":   `campaign_end.summary_json plan counts, store counts and visible discrepancy counts`,
	"x.walkthrough.oracles.v1":    `for each family, the first visible discrepancy by disc_id over the served campaigns`,
}

// campaignRow is a campaigns row with its end.
type campaignRow struct {
	ID, RunMode, StartedAt, Rejected, EndedAt, Status string
	Manifest, Summary                                 json.RawMessage
}

func readCampaign(ctx context.Context, st *Store, id string) (campaignRow, error) {
	var c campaignRow
	var rej, ended, status, sum sql.NullString
	var man string
	err := st.DB.QueryRowContext(ctx, `SELECT c.campaign_id, c.run_mode, c.started_at, c.rejected_reason, c.manifest_json,
	  e.ended_at, e.status, e.summary_json FROM campaigns c LEFT JOIN campaign_end e USING (campaign_id) WHERE c.campaign_id=?`, id).
		Scan(&c.ID, &c.RunMode, &c.StartedAt, &rej, &man, &ended, &status, &sum)
	if errors.Is(err, sql.ErrNoRows) {
		return c, errNotFound
	}
	if err != nil {
		return c, err
	}
	c.Rejected, c.EndedAt, c.Status = rej.String, ended.String, status.String
	c.Manifest = json.RawMessage(man)
	if sum.Valid && sum.String != "" {
		c.Summary = json.RawMessage(sum.String)
	}
	return c, nil
}

// manifestFields is what the API reads from a manifest.
type manifestFields struct {
	ToolCommit     string   `json:"tool_commit"`
	ToolDirty      bool     `json:"tool_dirty"`
	SeededFaultSet []string `json:"seeded_fault_set"`
	BenchSubject   string   `json:"bench_subject"`
	Engines        []struct {
		Name    string `json:"name"`
		Version string `json:"version"`
		Mode    string `json:"mode"`
		Source  string `json:"source"`
	} `json:"engines"`
	KRepeats  int      `json:"k_repeats"`
	OracleSet []string `json:"oracle_set"`
	ClockMode string   `json:"clock_mode"`
	Seeds     []int64  `json:"seeds"`
}

func (c campaignRow) fields() manifestFields {
	var m manifestFields
	_ = json.Unmarshal(c.Manifest, &m)
	return m
}

// discCounts are the visible and hidden discrepancy counts of a campaign.
func discCounts(ctx context.Context, st *Store, id string) (vis, hid int, err error) {
	var v, h sql.NullInt64
	err = st.DB.QueryRowContext(ctx, `SELECT sum(`+visible+`), sum(NOT `+visible+`) FROM discrepancies d WHERE campaign_id=?`, id).Scan(&v, &h)
	return int(v.Int64), int(h.Int64), err
}

func count(ctx context.Context, st *Store, q string, args ...any) (int, error) {
	var n int
	err := st.DB.QueryRowContext(ctx, q, args...).Scan(&n)
	return n, err
}

// CampaignItem is one campaign in /campaigns.
type CampaignItem struct {
	CampaignID     string   `json:"campaign_id"`
	RunMode        string   `json:"run_mode"`
	Label          string   `json:"label,omitempty"`
	Bundle         string   `json:"bundle,omitempty"`
	StartedAt      string   `json:"started_at"`
	EndedAt        string   `json:"ended_at,omitempty"`
	Status         string   `json:"status"` // campaign_end.status, "running" or "rejected"
	RejectedReason string   `json:"rejected_reason,omitempty"`
	ToolCommit     string   `json:"tool_commit"`
	Engines        []string `json:"engines"` // name@version (mode)
	SeededFaultSet []string `json:"seeded_fault_set"`
	BenchSubject   string   `json:"bench_subject,omitempty"`
	OutsideRange   []string `json:"outside_profile_range"`
	Units          int      `json:"units"`
	Observations   int      `json:"observations"`
	Discrepancies  int      `json:"discrepancies"` // visible only
}

func (q *request) campaignItem(st *Store, c campaignRow) (CampaignItem, int, error) {
	f := c.fields()
	it := CampaignItem{CampaignID: c.ID, RunMode: c.RunMode, Label: labelOf(st, c.ID), StartedAt: c.StartedAt, EndedAt: c.EndedAt,
		Status: c.Status, RejectedReason: c.Rejected, ToolCommit: f.ToolCommit, SeededFaultSet: f.SeededFaultSet,
		BenchSubject: f.BenchSubject, Engines: []string{}, OutsideRange: []string{}}
	if it.SeededFaultSet == nil {
		it.SeededFaultSet = []string{}
	}
	if st.Bundle != nil {
		it.Bundle = st.Bundle.Name
		if it.BenchSubject == "" {
			it.BenchSubject = subjectID(st.Bundle)
		}
	}
	switch {
	case c.Rejected != "":
		it.Status = "rejected"
	case c.Status == "":
		it.Status = "running"
	}
	for _, e := range f.Engines {
		it.Engines = append(it.Engines, fmt.Sprintf("%s@%s (%s)", e.Name, e.Version, e.Mode))
	}
	var sum struct {
		OutsideRange []string `json:"outside_profile_range"`
	}
	if len(c.Summary) > 0 {
		_ = json.Unmarshal(c.Summary, &sum)
	}
	if sum.OutsideRange != nil {
		it.OutsideRange = sum.OutsideRange
	}
	var err error
	if it.Units, err = count(q.ctx, st, `SELECT count(*) FROM units WHERE campaign_id=?`, c.ID); err != nil {
		return it, 0, err
	}
	if it.Observations, err = count(q.ctx, st, `SELECT count(*) FROM observations WHERE campaign_id=?`, c.ID); err != nil {
		return it, 0, err
	}
	vis, hid, err := discCounts(q.ctx, st, c.ID)
	it.Discrepancies = vis
	return it, hid, err
}

func (s *Server) meta(q *request) (any, error) {
	q.queryID = "meta.v1"
	type storeInfo struct {
		Path      string   `json:"path"`
		Bundle    string   `json:"bundle,omitempty"`
		Fixture   bool     `json:"fixture"`
		Source    string   `json:"source"`
		Campaigns []string `json:"campaign_ids"`
	}
	out := struct {
		APIVersion  string      `json:"api_version"`
		Stores      []storeInfo `json:"stores"`
		Bundles     []string    `json:"bundles"`
		ReplaySpeed float64     `json:"replay_speed"`
		Extensions  []string    `json:"extensions"`
	}{APIVersion: APIVersion, Stores: []storeInfo{}, Bundles: []string{}, ReplaySpeed: s.cfg.ReplaySpeed,
		Extensions: []string{"/x/validation", "/x/facts", "/x/findings", "/x/bundles", "/x/queries", "/x/walkthrough/unit",
			"/x/walkthrough/witness", "/x/walkthrough/comparison", "/x/walkthrough/pipeline", "/x/walkthrough/oracles"}}
	for _, st := range s.cfg.Stores {
		if st.Bundle == nil {
			if err := st.refresh(q.ctx); err != nil {
				return nil, err
			}
		}
		q.useStore(st)
		in := storeInfo{Path: displayPath(s.cfg.Root, st.Path), Fixture: st.Fixture, Source: st.Source(q.ctx, "", s.cfg.Now()), Campaigns: st.IDs()}
		if st.Bundle != nil {
			in.Bundle = st.Bundle.Name
		}
		if in.Campaigns == nil {
			in.Campaigns = []string{}
		}
		out.Stores = append(out.Stores, in)
	}
	for _, b := range s.cfg.Bundles {
		out.Bundles = append(out.Bundles, b.Name)
	}
	return out, nil
}

func (s *Server) campaigns(q *request) (any, error) {
	q.queryID = "campaigns.v1"
	mode := q.URL.Query().Get("run_mode")
	if mode != "" && !oneOf(mode, "replay", "blind", "validation", "dev") {
		return nil, badRequest("run_mode %q: want replay, blind, validation or dev", mode)
	}
	items := []CampaignItem{}
	for _, st := range s.cfg.Stores {
		if st.Bundle == nil {
			if err := st.refresh(q.ctx); err != nil {
				return nil, err
			}
		}
		q.useStore(st)
		for _, id := range st.IDs() {
			c, err := readCampaign(q.ctx, st, id)
			if err != nil {
				return nil, err
			}
			if mode != "" && c.RunMode != mode {
				continue
			}
			it, hid, err := q.campaignItem(st, c)
			if err != nil {
				return nil, err
			}
			q.useCampaign(st, id)
			q.addHidden(hid)
			items = append(items, it)
		}
	}
	if q.hidden == nil {
		q.addHidden(0)
	}
	return map[string]any{"items": items}, nil
}

func (s *Server) campaign(q *request) (any, error) {
	id := q.PathValue("id")
	st, err := s.storeOf(q.ctx, id)
	if err != nil {
		return nil, err
	}
	q.queryID = "campaigns.v1"
	c, err := readCampaign(q.ctx, st, id)
	if err != nil {
		return nil, err
	}
	q.useCampaign(st, id)
	it, hid, err := q.campaignItem(st, c)
	if err != nil {
		return nil, err
	}
	q.addHidden(hid)
	withheld := []string{}
	// The summary's discrepancy total counts hidden rows: never shown. When a
	// campaign has hidden discrepancies, its oracle measurements and answer
	// tallies are withheld too, like `zl store summarize -counts-only`.
	var summary map[string]any
	if len(c.Summary) > 0 {
		if err := json.Unmarshal(c.Summary, &summary); err != nil {
			return nil, err
		}
		delete(summary, "discrepancies")
		if hid > 0 {
			delete(summary, "measurements")
			withheld = append(withheld, "summary.measurements")
		}
	}
	counts := map[string]any{}
	for k, qs := range map[string]string{
		"configs":       `SELECT count(DISTINCT config_id) FROM observations WHERE campaign_id=?`,
		"engine_builds": `SELECT count(DISTINCT engine_build_id) FROM observations WHERE campaign_id=?`,
		"issued":        `SELECT count(*) FROM observations WHERE campaign_id=? AND COALESCE(batch_item_index,0)=0`,
	} {
		n, err := count(q.ctx, st, qs, id)
		if err != nil {
			return nil, err
		}
		counts[k] = n
	}
	byAPI, err := grouped(q.ctx, st, `SELECT api, count(*) FROM observations WHERE campaign_id=? GROUP BY 1 ORDER BY 1`, id)
	if err != nil {
		return nil, err
	}
	counts["by_api"] = byAPI
	if hid > 0 {
		withheld = append(withheld, "counts.by_answer")
	} else {
		byAnswer, err := grouped(q.ctx, st, `SELECT CASE WHEN verdict IS NOT NULL THEN verdict WHEN error_class='harness' THEN 'not an engine answer'
		  WHEN error_class IS NOT NULL THEN 'error:'||error_class ELSE 'enumeration/tree' END AS k, count(*)
		  FROM observations WHERE campaign_id=? GROUP BY k ORDER BY k`, id)
		if err != nil {
			return nil, err
		}
		counts["by_answer"] = byAnswer
	}
	byFamily, err := grouped(q.ctx, st, `SELECT family, count(*) FROM discrepancies d WHERE campaign_id=? AND `+visible+` GROUP BY 1 ORDER BY 1`, id)
	if err != nil {
		return nil, err
	}
	counts["discrepancies_by_family"] = byFamily
	cfgs, err := configsOf(q.ctx, st, id)
	if err != nil {
		return nil, err
	}
	return map[string]any{"campaign": it, "manifest": c.Manifest, "summary": summary, "counts": counts, "configs": cfgs, "withheld": withheld}, nil
}

func grouped(ctx context.Context, st *Store, qs string, args ...any) (map[string]int, error) {
	rows, err := st.DB.QueryContext(ctx, qs, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[string]int{}
	for rows.Next() {
		var k string
		var n int
		if err := rows.Scan(&k, &n); err != nil {
			return nil, err
		}
		out[k] = n
	}
	return out, rows.Err()
}

// ConfigItem is one engine configuration.
type ConfigItem struct {
	ConfigID string          `json:"config_id"`
	Engine   string          `json:"engine"`
	Axes     json.RawMessage `json:"axes"`
}

func configsOf(ctx context.Context, st *Store, campaign string) ([]ConfigItem, error) {
	rows, err := st.DB.QueryContext(ctx, `SELECT config_id, engine, axes_json FROM configs WHERE config_id IN
	  (SELECT DISTINCT config_id FROM observations WHERE campaign_id=?) ORDER BY config_id`, campaign)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []ConfigItem{}
	for rows.Next() {
		var c ConfigItem
		var axes string
		if err := rows.Scan(&c.ConfigID, &c.Engine, &axes); err != nil {
			return nil, err
		}
		c.Axes = json.RawMessage(axes)
		out = append(out, c)
	}
	return out, rows.Err()
}

func oneOf(s string, xs ...string) bool {
	for _, x := range xs {
		if s == x {
			return true
		}
	}
	return false
}

// --- timeseries --------------------------------------------------------------

var tsMetrics = []string{"units", "decisions", "discrepancies", "distinct_signatures", "throughput_dps",
	"shape_coverage", "rule_path_coverage", "engine_coverage"}

// msSince is SQL for milliseconds from ?1 (an RFC 3339 time) to column x.
func msSince(x string) string {
	return `CAST(round((julianday(` + x + `) - julianday(?)) * 86400000.0) AS INTEGER)`
}

// t0 is the start of a campaign's timeline: its first unit. The manifest's
// started_at is when the manifest was made, which for a rebuilt campaign is
// the original run's date.
func t0(ctx context.Context, st *Store, campaign string) (string, bool, error) {
	var t sql.NullString
	if err := st.DB.QueryRowContext(ctx, `SELECT min(created_at) FROM units WHERE campaign_id=?`, campaign).Scan(&t); err != nil {
		return "", false, err
	}
	return t.String, t.Valid, nil
}

// events are (at_ms, weight) pairs.
type tsEvent struct {
	ms int64
	n  float64
}

func tsEvents(ctx context.Context, st *Store, campaign, metric, start string) ([]tsEvent, error) {
	var qs string
	switch metric {
	case "units":
		qs = `SELECT ` + msSince("created_at") + `, 1 FROM units WHERE campaign_id=?`
	case "decisions", "throughput_dps":
		qs = `SELECT ` + msSince("u.created_at") + `, count(*) FROM units u JOIN observations o
		  ON o.campaign_id = u.campaign_id AND o.unit_id = u.unit_id WHERE u.campaign_id=? GROUP BY u.unit_id`
	case "discrepancies":
		qs = `SELECT ` + msSince("created_at") + `, 1 FROM discrepancies d WHERE campaign_id=? AND ` + visible
	case "distinct_signatures":
		qs = `SELECT ` + msSince("min(created_at)") + `, 1 FROM discrepancies d WHERE campaign_id=? AND ` + visible + ` GROUP BY signature_sha`
	default:
		return nil, fmt.Errorf("readapi: metric %s has no events", metric)
	}
	rows, err := st.DB.QueryContext(ctx, qs, start, campaign)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []tsEvent
	for rows.Next() {
		var e tsEvent
		if err := rows.Scan(&e.ms, &e.n); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ms < out[j].ms })
	return out, rows.Err()
}

// bucketed turns events into [bucket end ms, value] points from 0 to the last
// event: cumulative, or per bucket.
func bucketed(ev []tsEvent, bucket int64, cumulative bool) [][2]float64 {
	pts := [][2]float64{}
	if len(ev) == 0 {
		return pts
	}
	last := max(ev[len(ev)-1].ms, 0)
	sums := make([]float64, last/bucket+1)
	for _, e := range ev {
		sums[max(e.ms, 0)/bucket] += e.n
	}
	acc := 0.0
	for i, v := range sums {
		if cumulative {
			acc += v
			v = acc
		}
		pts = append(pts, [2]float64{float64(int64(i+1) * bucket), v})
	}
	return pts
}

func (s *Server) timeseries(q *request) (any, error) {
	id := q.PathValue("id")
	metric := q.URL.Query().Get("metric")
	if !oneOf(metric, tsMetrics...) {
		return nil, badRequest("metric %q: want one of %s", metric, strings.Join(tsMetrics, ", "))
	}
	bucket := int64(1000)
	if b := q.URL.Query().Get("bucket_ms"); b != "" {
		n, err := strconv.ParseInt(b, 10, 64)
		if err != nil || n < 100 {
			return nil, badRequest("bucket_ms %q: want an integer >= 100", b)
		}
		bucket = n
	}
	st, err := s.storeOf(q.ctx, id)
	if err != nil {
		return nil, err
	}
	q.useCampaign(st, id)
	return seriesOf(q, st, id, metric, bucket)
}

func seriesOf(q *request, st *Store, id, metric string, bucket int64) (map[string]any, error) {
	out := map[string]any{"metric": metric, "points": [][2]float64{}, "bucket_ms": bucket}
	// Recorded metrics win where the runner wrote them.
	if !strings.HasSuffix(metric, "_coverage") {
		rows, err := st.DB.QueryContext(q.ctx, `SELECT at_ms, value FROM metrics_ts WHERE campaign_id=? AND metric=? ORDER BY at_ms`, id, metric)
		if err != nil {
			return nil, err
		}
		pts := [][2]float64{}
		for rows.Next() {
			var p [2]float64
			if err := rows.Scan(&p[0], &p[1]); err != nil {
				_ = rows.Close()
				return nil, err
			}
			pts = append(pts, p)
		}
		_ = rows.Close()
		if len(pts) > 0 {
			q.queryID = "ts.metrics_ts.v1"
			out["points"], out["basis"] = pts, "metrics_ts"
			return out, nil
		}
	}
	if strings.HasSuffix(metric, "_coverage") {
		q.queryID = "ts.coverage_samples.v1"
		kind := strings.TrimSuffix(metric, "_coverage")
		rows, err := st.DB.QueryContext(q.ctx, `SELECT at_ms, covered, total FROM coverage_samples WHERE campaign_id=? AND kind=? ORDER BY at_ms`, id, kind)
		if err != nil {
			return nil, err
		}
		defer func() { _ = rows.Close() }()
		pts, totals := [][2]float64{}, []*int64{}
		for rows.Next() {
			var at, cov int64
			var tot sql.NullInt64
			if err := rows.Scan(&at, &cov, &tot); err != nil {
				return nil, err
			}
			pts = append(pts, [2]float64{float64(at), float64(cov)})
			if tot.Valid {
				totals = append(totals, &tot.Int64)
			} else {
				totals = append(totals, nil)
			}
		}
		out["points"], out["totals"], out["basis"] = pts, totals, "coverage_samples"
		if len(pts) == 0 {
			out["note"] = "not recorded: the runner that made this store writes no coverage_samples"
		}
		return out, rows.Err()
	}
	start, ok, err := t0(q.ctx, st, id)
	if err != nil {
		return nil, err
	}
	if metric == "discrepancies" || metric == "distinct_signatures" {
		_, hid, err := discCounts(q.ctx, st, id)
		if err != nil {
			return nil, err
		}
		q.addHidden(hid)
	}
	q.queryID = "ts." + metric + ".v1"
	out["basis"] = "derived"
	if !ok {
		return out, nil
	}
	out["t0"] = start
	ev, err := tsEvents(q.ctx, st, id, metric, start)
	if err != nil {
		return nil, err
	}
	if metric == "throughput_dps" {
		pts := bucketed(ev, bucket, false)
		for i := range pts {
			pts[i][1] /= float64(bucket) / 1000
		}
		out["points"] = pts
		return out, nil
	}
	out["points"] = bucketed(ev, bucket, true)
	return out, nil
}

// --- discrepancies -----------------------------------------------------------

// DiscItem is one visible discrepancy in a list.
type DiscItem struct {
	DiscID           string  `json:"disc_id"`
	CampaignID       string  `json:"campaign_id"`
	UnitID           string  `json:"unit_id"`
	Family           string  `json:"family"`
	InvariantID      string  `json:"invariant_id"`
	Direction        string  `json:"direction"`
	ResolvedBy       string  `json:"resolved_by"`
	FaultClass       string  `json:"fault_class"`
	SignatureSHA     string  `json:"signature_sha"`
	ReferenceVerdict *string `json:"reference_verdict"`
	CreatedAt        string  `json:"created_at"`
	State            string  `json:"state"`
	Locus            *string `json:"locus"`
}

const discCols = `d.disc_id, d.campaign_id, d.unit_id, d.family, d.invariant_id, d.direction, d.resolved_by, d.fault_class,
  d.signature_sha, json_extract(d.disc_json, '$.reference_verdict'), d.created_at, tc.state, tc.locus`

func scanDisc(rows interface{ Scan(...any) error }) (DiscItem, error) {
	var d DiscItem
	var ref, locus sql.NullString
	err := rows.Scan(&d.DiscID, &d.CampaignID, &d.UnitID, &d.Family, &d.InvariantID, &d.Direction, &d.ResolvedBy, &d.FaultClass,
		&d.SignatureSHA, &ref, &d.CreatedAt, &d.State, &locus)
	if ref.Valid {
		d.ReferenceVerdict = &ref.String
	}
	if locus.Valid {
		d.Locus = &locus.String
	}
	return d, err
}

func (s *Server) discrepancies(q *request) (any, error) {
	id := q.PathValue("id")
	v := q.URL.Query()
	fam, state, cursor := v.Get("family"), v.Get("state"), v.Get("cursor")
	if fam != "" && !oneOf(fam, "O1", "O2", "O3", "O4", "O5", "O6") {
		return nil, badRequest("family %q: want O1..O6", fam)
	}
	limit := 50
	if l := v.Get("limit"); l != "" {
		n, err := strconv.Atoi(l)
		if err != nil || n < 1 || n > 200 {
			return nil, badRequest("limit %q: want 1..200", l)
		}
		limit = n
	}
	st, err := s.storeOf(q.ctx, id)
	if err != nil {
		return nil, err
	}
	q.useCampaign(st, id)
	q.queryID = "discrepancies.v1"
	_, hid, err := discCounts(q.ctx, st, id)
	if err != nil {
		return nil, err
	}
	q.addHidden(hid)
	where := `d.campaign_id=? AND tc.public_ok=1`
	args := []any{id}
	if fam != "" {
		where += ` AND d.family=?`
		args = append(args, fam)
	}
	if state != "" {
		where += ` AND tc.state=?`
		args = append(args, state)
	}
	total, err := count(q.ctx, st, `SELECT count(*) FROM discrepancies d JOIN triage_current tc ON tc.disc_id = d.disc_id WHERE `+where, args...)
	if err != nil {
		return nil, err
	}
	if cursor != "" {
		where += ` AND d.disc_id > ?`
		args = append(args, cursor)
	}
	rows, err := st.DB.QueryContext(q.ctx, `SELECT `+discCols+` FROM discrepancies d JOIN triage_current tc ON tc.disc_id = d.disc_id
	  WHERE `+where+` ORDER BY d.disc_id LIMIT ?`, append(args, limit+1)...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	items := []DiscItem{}
	for rows.Next() {
		d, err := scanDisc(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, d)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var next *string
	if len(items) > limit {
		items = items[:limit]
		next = &items[limit-1].DiscID
	}
	return map[string]any{"items": items, "next_cursor": next, "total": total}, nil
}

// findDisc finds a visible discrepancy in any store.
func (s *Server) findDisc(ctx context.Context, id string) (*Store, DiscItem, json.RawMessage, error) {
	for _, st := range s.cfg.Stores {
		row := st.DB.QueryRowContext(ctx, `SELECT `+discCols+`, d.disc_json FROM discrepancies d
		  JOIN triage_current tc ON tc.disc_id = d.disc_id WHERE d.disc_id=? AND tc.public_ok=1`, id)
		var raw string
		d, err := scanDisc(scanTail{row, &raw})
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, d, nil, err
		}
		return st, d, json.RawMessage(raw), nil
	}
	return nil, DiscItem{}, nil, errNotFound
}

// scanTail scans the DiscItem columns plus one more.
type scanTail struct {
	row  *sql.Row
	tail *string
}

func (s scanTail) Scan(dst ...any) error { return s.row.Scan(append(dst, s.tail)...) }

func (s *Server) discrepancy(q *request) (any, error) {
	st, d, raw, err := s.findDisc(q.ctx, q.PathValue("id"))
	if err != nil {
		return nil, err
	}
	q.useCampaign(st, d.CampaignID)
	q.queryID = "discrepancy.v1"
	return detailOf(q, st, d, raw)
}

// ObsItem is one observation.
type ObsItem struct {
	ObsID          string          `json:"obs_id"`
	UnitID         string          `json:"unit_id"`
	EngineBuildID  string          `json:"engine_build_id"`
	ConfigID       string          `json:"config_id"`
	QuerySource    string          `json:"query_source"`
	QueryIndex     int             `json:"query_index"`
	BatchItemIndex *int            `json:"batch_item_index"`
	RepeatIndex    int             `json:"repeat_index"`
	OpCursor       int             `json:"op_cursor"`
	API            string          `json:"api"`
	Verdict        *string         `json:"verdict"`
	ErrorClass     *string         `json:"error_class"`
	Decision       json.RawMessage `json:"decision"`
	LatencyUS      int64           `json:"latency_us"`
}

const obsCols = `obs_id, unit_id, engine_build_id, config_id, query_source, query_index, batch_item_index, repeat_index, op_cursor,
  api, verdict, error_class, decision_json, latency_us`

func scanObs(rows *sql.Rows) (ObsItem, error) {
	var o ObsItem
	var item sql.NullInt64
	var verdict, class sql.NullString
	var dec string
	err := rows.Scan(&o.ObsID, &o.UnitID, &o.EngineBuildID, &o.ConfigID, &o.QuerySource, &o.QueryIndex, &item, &o.RepeatIndex,
		&o.OpCursor, &o.API, &verdict, &class, &dec, &o.LatencyUS)
	if item.Valid {
		n := int(item.Int64)
		o.BatchItemIndex = &n
	}
	if verdict.Valid {
		o.Verdict = &verdict.String
	}
	if class.Valid {
		o.ErrorClass = &class.String
	}
	o.Decision = json.RawMessage(dec)
	return o, err
}

func observationsByID(ctx context.Context, st *Store, campaign string, ids []string) ([]ObsItem, error) {
	out := []ObsItem{}
	if len(ids) == 0 {
		return out, nil
	}
	args := []any{campaign}
	for _, id := range ids {
		args = append(args, id)
	}
	rows, err := st.DB.QueryContext(ctx, `SELECT `+obsCols+` FROM observations WHERE campaign_id=? AND obs_id IN (?`+
		strings.Repeat(",?", len(ids)-1)+`)`, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	byID := map[string]ObsItem{}
	for rows.Next() {
		o, err := scanObs(rows)
		if err != nil {
			return nil, err
		}
		byID[o.ObsID] = o
	}
	for _, id := range ids { // the discrepancy's order
		if o, ok := byID[id]; ok {
			out = append(out, o)
		}
	}
	return out, rows.Err()
}

// unitRow is a stored unit.
type unitRow struct {
	ID                        string
	Raw                       json.RawMessage
	Tuples, Relations, NumOps int
}

func readUnit(ctx context.Context, st *Store, campaign, id string) (unitRow, error) {
	u := unitRow{ID: id}
	var raw string
	err := st.DB.QueryRowContext(ctx, `SELECT unit_json, n_tuples, n_relations, n_ops FROM units WHERE campaign_id=? AND unit_id=?`, campaign, id).
		Scan(&raw, &u.Tuples, &u.Relations, &u.NumOps)
	u.Raw = json.RawMessage(raw)
	return u, err
}

func detailOf(q *request, st *Store, d DiscItem, raw json.RawMessage) (map[string]any, error) {
	var disc struct {
		ObservationIDs []string `json:"observation_ids"`
	}
	if err := json.Unmarshal(raw, &disc); err != nil {
		return nil, err
	}
	base, err := readUnit(q.ctx, st, d.CampaignID, d.UnitID)
	if err != nil {
		return nil, err
	}
	// The minimised unit when the minimiser has written one, else the base unit.
	unit, minimized := base, false
	var res sql.NullString
	err = st.DB.QueryRowContext(q.ctx, `SELECT result_unit_id FROM minimizations WHERE disc_id=? AND result_unit_id IS NOT NULL
	  ORDER BY phase DESC LIMIT 1`, d.DiscID).Scan(&res)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if res.Valid {
		if m, err := readUnit(q.ctx, st, d.CampaignID, res.String); err == nil {
			unit, minimized = m, true
		}
	}
	obs, err := observationsByID(q.ctx, st, d.CampaignID, disc.ObservationIDs)
	if err != nil {
		return nil, err
	}
	// configs: the disagreeing pair, in the order the observations name them.
	var cfgIDs []string
	for _, o := range obs {
		if !oneOf(o.ConfigID, cfgIDs...) && len(cfgIDs) < 2 {
			cfgIDs = append(cfgIDs, o.ConfigID)
		}
	}
	cfgs := []ConfigItem{}
	for _, id := range cfgIDs {
		var c ConfigItem
		var axes string
		if err := st.DB.QueryRowContext(q.ctx, `SELECT config_id, engine, axes_json FROM configs WHERE config_id=?`, id).Scan(&c.ConfigID, &c.Engine, &axes); err != nil {
			return nil, err
		}
		c.Axes = json.RawMessage(axes)
		cfgs = append(cfgs, c)
	}
	// The witness explains the query of the first observation on the shown
	// unit; observations of related units explain nothing on this one.
	wg := emptyWitness()
	var wnote string
	var refVerdict *string
	if !minimized {
		for _, o := range obs {
			if o.UnitID != unit.ID {
				continue
			}
			w, v, note, err := witnessOf(unit.Raw, o.QuerySource, o.QueryIndex, o.BatchItemIndex)
			if err != nil {
				return nil, err
			}
			wg, wnote, refVerdict = w, note, v
			break
		}
		if wnote == "" && len(wg.Nodes) == 0 {
			wnote = "no observation of this discrepancy is on its own unit"
		}
	} else {
		wnote = "the minimised unit's query is not tied to an observation"
	}
	trace, err := minimizationTrace(q.ctx, st, d.DiscID)
	if err != nil {
		return nil, err
	}
	triage, err := publicTriage(q.ctx, st, d.DiscID)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"discrepancy":        raw,
		"summary":            d,
		"minimized_unit":     unit.Raw,
		"minimized":          minimized,
		"original_size":      map[string]int{"tuples": base.Tuples, "relations": base.Relations, "ops": base.NumOps},
		"witness_graph":      wg,
		"witness_note":       wnote,
		"reference_answer":   refVerdict,
		"configs":            cfgs,
		"observations":       obs,
		"minimization_trace": trace,
		"triage":             triage,
	}, nil
}

func minimizationTrace(ctx context.Context, st *Store, disc string) ([]map[string]any, error) {
	rows, err := st.DB.QueryContext(ctx, `SELECT phase, tuples_before, tuples_after, relations_before, relations_after, ops_before, ops_after,
	  configs_before, configs_after, predicate_calls, result_unit_id, wall_ms FROM minimizations WHERE disc_id=? ORDER BY phase`, disc)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []map[string]any{}
	for rows.Next() {
		var p, tb, ta, rb, ra, ob, oa, cb, ca, calls, wall int
		var res sql.NullString
		if err := rows.Scan(&p, &tb, &ta, &rb, &ra, &ob, &oa, &cb, &ca, &calls, &res, &wall); err != nil {
			return nil, err
		}
		out = append(out, map[string]any{"phase": p, "tuples": []int{tb, ta}, "relations": []int{rb, ra}, "ops": []int{ob, oa},
			"configs": []int{cb, ca}, "predicate_calls": calls, "result_unit_id": res.String, "wall_ms": wall})
	}
	return out, rows.Err()
}

func publicTriage(ctx context.Context, st *Store, disc string) ([]map[string]any, error) {
	rows, err := st.DB.QueryContext(ctx, `SELECT event_id, state, locus, fp_cause, author, note, at FROM triage_events
	  WHERE disc_id=? AND public_ok=1 ORDER BY event_id`, disc)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []map[string]any{}
	for rows.Next() {
		var id int
		var state, author, at string
		var locus, fp, note sql.NullString
		if err := rows.Scan(&id, &state, &locus, &fp, &author, &note, &at); err != nil {
			return nil, err
		}
		out = append(out, map[string]any{"event_id": id, "state": state, "locus": nullable(locus), "fp_cause": nullable(fp),
			"author": author, "note": nullable(note), "at": at})
	}
	return out, rows.Err()
}

func nullable(s sql.NullString) *string {
	if s.Valid {
		return &s.String
	}
	return nil
}

// --- oracle power ------------------------------------------------------------

var families = []string{"O1", "O2", "O3", "O4", "O5", "O6"}

// column is the oracle-power column of a campaign: its seeded faults, the
// control or fault-off twin, else engine@version.
func column(c campaignRow) string {
	f := c.fields()
	switch {
	case len(f.SeededFaultSet) > 0:
		return strings.Join(f.SeededFaultSet, "+")
	case len(f.Engines) == 1 && f.Engines[0].Name == "toy" && strings.HasPrefix(f.Engines[0].Version, "ref-"):
		return "ref control"
	case len(f.Engines) == 1 && f.Engines[0].Name == "toy":
		return "fault-off"
	}
	var es []string
	for _, e := range f.Engines {
		es = append(es, e.Name+"@"+e.Version)
	}
	return strings.Join(es, "+")
}

func (s *Server) oraclePower(q *request) (any, error) {
	q.queryID = "oracle_power.v1"
	v := q.URL.Query()
	want := v["campaign"]
	mode := v.Get("run_mode")
	if mode != "" && !oneOf(mode, "replay", "blind", "validation") {
		return nil, badRequest("run_mode %q: want replay, blind or validation", mode)
	}
	type key struct{ row, col string }
	detected := map[key]int{}
	total := map[string]int{}
	found := map[string]bool{}
	q.addHidden(0)
	for _, st := range s.cfg.Stores {
		for _, id := range st.IDs() {
			if len(want) > 0 && !oneOf(id, want...) {
				continue
			}
			c, err := readCampaign(q.ctx, st, id)
			if err != nil {
				return nil, err
			}
			if c.Rejected != "" || (mode != "" && c.RunMode != mode) {
				continue
			}
			found[id] = true
			q.useCampaign(st, id)
			col := column(c)
			total[col]++
			byFam, err := grouped(q.ctx, st, `SELECT family, count(*) FROM discrepancies d WHERE campaign_id=? AND `+visible+` GROUP BY 1`, id)
			if err != nil {
				return nil, err
			}
			for fam, n := range byFam {
				if n > 0 {
					detected[key{fam, col}]++
				}
			}
			_, hid, err := discCounts(q.ctx, st, id)
			if err != nil {
				return nil, err
			}
			q.addHidden(hid)
		}
	}
	for _, id := range want {
		if !found[id] {
			return nil, errNotFound
		}
	}
	cols := []string{}
	for c := range total {
		cols = append(cols, c)
	}
	sort.Strings(cols)
	cells := []map[string]any{}
	for _, r := range families {
		for _, c := range cols {
			cells = append(cells, map[string]any{"row": r, "col": c, "detected": detected[key{r, c}], "total": total[c]})
		}
	}
	return map[string]any{"rows": families, "cols": cols, "cells": cells,
		"basis": "detected = campaigns of the column with at least one public discrepancy of the family; total = campaigns of the column"}, nil
}
