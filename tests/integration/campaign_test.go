package integration

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/VivaanHooda/zanzilancer/core/ir"
	"github.com/VivaanHooda/zanzilancer/runner"
	"github.com/VivaanHooda/zanzilancer/runner/manifest"
)

// issuances counts a unit's queries (opseq and final) and the rows they give,
// independently of the executor's own bookkeeping.
func issuances(u ir.Unit) (issued, rows int) {
	add := func(q ir.Query) {
		issued++
		if q.Kind == "batch_check" {
			rows += len(q.Items)
		} else {
			rows++
		}
	}
	for _, op := range u.Opseq {
		if op.Query != nil {
			add(*op.Query)
		}
	}
	for _, q := range u.Queries {
		add(q)
	}
	return issued, rows
}

func checkPlanMatchesStore(t *testing.T, o runner.Options, sum runner.Summary) {
	t.Helper()
	n, p := counts(t, o.Store), sum.Plan
	if n.Units != p.BaseUnits+p.DerivedUnits || n.Issued != p.Issued || n.Observations != p.Observations {
		t.Errorf("store %+v\nplan %+v", n, p)
	}
	if n.Discrepancies != sum.Discrepancies {
		t.Errorf("%d discrepancies stored, %d counted", n.Discrepancies, sum.Discrepancies)
	}
}

func harnessRows(t *testing.T, o runner.Options) (n int) {
	t.Helper()
	if err := o.Store.DB().QueryRow("SELECT count(*) FROM observations WHERE error_class='harness'").Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// Units × 3 configs × k=3 on the reference engine: the store holds exactly
// units × configs × queries × k answers.
func TestExactCounts(t *testing.T) {
	units := generated(t, 1, size(200, 15, 200))
	l := newLab(t, units)
	l.m.OracleSet = []string{"O1", "O2", "O6"} // the families that derive no units
	o, sum := l.execute(t)
	const configs, k = 3, 3
	issued, rows := 0, 0
	for _, u := range units {
		i, r := issuances(u)
		issued, rows = issued+i*configs*k, rows+r*configs*k
	}
	n := counts(t, o.Store)
	if n.Units != len(units) || n.Configs != configs || n.Issued != issued || n.Observations != rows {
		t.Errorf("store %+v; want %d units, %d configs, %d issued, %d rows", n, len(units), configs, issued, rows)
	}
	checkPlanMatchesStore(t, o, sum)
	if n.Discrepancies != 0 || harnessRows(t, o) != 0 {
		t.Errorf("%d discrepancies, %d harness rows", n.Discrepancies, harnessRows(t, o))
	}
	t.Logf("%d units × %d configs × k=%d: %d issued queries, %d observations", len(units), configs, k, n.Issued, n.Observations)
}

// All families, derived units included: the perfect engine gives nothing to
// report.
func TestReferenceEngineIsClean(t *testing.T) {
	l := newLab(t, generated(t, 2, size(8, 1, 200)))
	o, sum := l.execute(t)
	checkPlanMatchesStore(t, o, sum)
	if sum.Discrepancies != 0 || harnessRows(t, o) != 0 {
		t.Errorf("%d discrepancies, %d harness rows", sum.Discrepancies, harnessRows(t, o))
	}
	if sum.Plan.DerivedUnits == 0 || len(sum.Measurements) == 0 {
		t.Errorf("nothing derived or compared: %+v", sum)
	}
	// Evaluating again finds nothing new, and the same measurements.
	again, err := runner.Reevaluate(context.Background(), o, campaignRow(t, o.Store))
	if err != nil {
		t.Fatal(err)
	}
	a, _ := json.Marshal(sum.Measurements)
	b, _ := json.Marshal(again.Measurements)
	if again.Discrepancies != 0 || string(a) != string(b) {
		t.Errorf("re-evaluation differs:\n%s\n%s", a, b)
	}
	// The summary in the store is the one returned.
	var stored runner.Summary
	if err := json.Unmarshal(campaignRow(t, o.Store).Summary, &stored); err != nil {
		t.Fatal(err)
	}
	if stored.Plan != sum.Plan || len(stored.Measurements) != len(sum.Measurements) {
		t.Errorf("stored summary %+v", stored)
	}
	t.Logf("%d base + %d derived units, %d workers, %d observations, 0 discrepancies", sum.Plan.BaseUnits, sum.Plan.DerivedUnits, sum.Plan.Workers, sum.Plan.Observations)
}

// The same pipeline with an injected fault reports it.
func TestInjectedFaultIsFound(t *testing.T) {
	l := newLab(t, generated(t, 3, size(6, 2, 6)))
	l.m.Engines[0].Version = "seeded-" + commit
	o, sum := l.execute(t)
	checkPlanMatchesStore(t, o, sum)
	n := counts(t, o.Store)
	if n.Discrepancies < 1 {
		t.Fatal("the injected fault was not found")
	}
	byFamily := map[string]int{}
	for _, f := range n.ByFamily {
		byFamily[f.Key] = f.N
	}
	if byFamily["O1"] == 0 {
		t.Errorf("not found by the reference differential: %v", byFamily)
	}
	var bad int
	if err := o.Store.DB().QueryRow("SELECT count(*) FROM discrepancies WHERE run_mode<>'dev' OR campaign_id<>?", campaignRow(t, o.Store).ID).Scan(&bad); err != nil || bad != 0 {
		t.Errorf("%d discrepancies with another campaign or run mode (%v)", bad, err)
	}
	// Re-evaluation finds the same ones and adds none.
	again, err := runner.Reevaluate(context.Background(), o, campaignRow(t, o.Store))
	if err != nil || again.Discrepancies != 0 || counts(t, o.Store).Discrepancies != n.Discrepancies {
		t.Errorf("re-evaluation added %d (%v)", again.Discrepancies, err)
	}
}

// Two runs of one manifest give the same obs_ids, decisions, tokens, clocks
// and discrepancies.
func TestDeterminism(t *testing.T) {
	l := newLab(t, generated(t, 4, size(5, 1, 5)))
	l.m.Engines[0].Version = "seeded-" + commit
	o1, s1 := l.execute(t)
	o2, s2 := l.execute(t)
	if a, b := campaignRow(t, o1.Store), campaignRow(t, o2.Store); a.ID != b.ID || string(a.Manifest) != string(b.Manifest) {
		t.Fatal("different campaigns")
	}
	if a, b := rows(t, o1.Store), rows(t, o2.Store); a != b || a == "" {
		t.Error("observations differ between runs")
	}
	x, _ := json.Marshal(s1)
	y, _ := json.Marshal(s2)
	if string(x) != string(y) {
		t.Errorf("summaries differ:\n%s\n%s", x, y)
	}
	disc := func(o runner.Options) (s string) {
		if err := o.Store.DB().QueryRow("SELECT group_concat(disc_id) FROM (SELECT disc_id FROM discrepancies ORDER BY 1)").Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	if disc(o1) != disc(o2) {
		t.Error("discrepancies differ between runs")
	}
}

// Units are stored byte for byte as the corpus has them, and in the order the
// derivation wrote them otherwise.
func TestUnitsAreStoredAsWritten(t *testing.T) {
	l := newLab(t, generated(t, 5, size(4, 1, 4)))
	o, _ := l.execute(t)
	for _, u := range l.units {
		var got string
		if err := o.Store.DB().QueryRow("SELECT unit_json FROM units WHERE unit_id=?", u.UnitID).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if want := strings.TrimSpace(string(encode(t, u))); got != want {
			t.Errorf("unit %s changed on its way to the store", u.UnitID)
		}
	}
}

// Every (unit, config, slot) is executed once although several derivations
// share a unit; the store's primary key would reject a second run.
func TestEachUnitRunsOncePerConfig(t *testing.T) {
	l := newLab(t, generated(t, 6, size(4, 1, 4)))
	o, sum := l.execute(t)
	var distinct int
	if err := o.Store.DB().QueryRow(`SELECT count(*) FROM (SELECT DISTINCT unit_id, config_id, query_source, query_index, batch_item_index, repeat_index FROM observations)`).Scan(&distinct); err != nil {
		t.Fatal(err)
	}
	if distinct != sum.Plan.Observations {
		t.Errorf("%d distinct slots, %d observations", distinct, sum.Plan.Observations)
	}
}

func bugUnits(t *testing.T) []ir.Unit {
	t.Helper()
	us := generated(t, 7, 2)
	for i := range us {
		us[i].Provenance.DerivedFromBug = true
		id, err := ir.UnitID(us[i])
		if err != nil {
			t.Fatal(err)
		}
		us[i].UnitID = id
	}
	return us
}

// A blind campaign on a bug-derived corpus is refused and the refusal is
// recorded; a replay of the same corpus runs.
func TestCleanRoom(t *testing.T) {
	l := newLab(t, bugUnits(t))
	l.m.Engines[0] = ir.EngineRef{Name: "keto", Version: "v1.0.5", Mode: "inproc", Source: "go:example.org/double@v1.0.5"}
	l.m.OracleSet = []string{"O2"}

	l.m.RunMode = manifest.ModeBlind
	o := l.options(t)
	_, err := runner.Open(context.Background(), o, l.seal(t).Raw)
	var rej *manifest.RejectedError
	if !errors.As(err, &rej) {
		t.Fatalf("blind campaign on a bug-derived corpus: %v", err)
	}
	row, n := campaignRow(t, o.Store), counts(t, o.Store)
	if !strings.Contains(row.Rejected, "derived from a bug") || row.RunMode != "blind" || n.Units != 0 || n.Observations != 0 {
		t.Fatalf("rejection not recorded as such: %+v %+v", row, n)
	}

	l.m.RunMode, l.m.BenchSubject = manifest.ModeReplay, "TEST-SUBJECT"
	o, sum := l.execute(t)
	if row := campaignRow(t, o.Store); row.Rejected != "" || row.RunMode != "replay" || sum.Plan.BaseUnits != 2 {
		t.Fatalf("replay: %+v %+v", row, sum)
	}
}

// The reference engine never gets into a campaign whose engine is under test.
func TestReferenceEngineIsRefusedWhereReported(t *testing.T) {
	for mode, ok := range map[string]bool{manifest.ModeBlind: false, manifest.ModeReplay: false, manifest.ModeValidation: true, manifest.ModeDev: true} {
		l := newLab(t, generated(t, 8, 1))
		l.m.RunMode, l.m.OracleSet = mode, []string{"O1"}
		if mode == manifest.ModeReplay {
			l.m.BenchSubject = "TEST-SUBJECT"
		}
		o := l.options(t)
		_, err := runner.Open(context.Background(), o, l.seal(t).Raw)
		if (err == nil) != ok || (campaignRow(t, o.Store).Rejected == "") != ok {
			t.Errorf("%s: %v", mode, err)
		}
	}
}

func TestReportedModesNeedACleanTool(t *testing.T) {
	l := newLab(t, generated(t, 8, 1))
	l.m.RunMode, l.m.ToolDirty = manifest.ModeValidation, true
	o := l.options(t)
	_, err := runner.Open(context.Background(), o, l.seal(t).Raw)
	if err == nil || !strings.Contains(campaignRow(t, o.Store).Rejected, "clean tool") {
		t.Fatal(err)
	}
}

// bySubject is unit u with its first query asked by a given subject.
func bySubject(t *testing.T, u ir.Unit, id string) ir.Unit {
	t.Helper()
	q := ir.Query{Kind: "check", Subject: &ir.Subject{Type: "user", ID: id}, Relation: "viewer", Object: &ir.ObjectRef{Type: "doc", ID: "d1"}}
	u.Queries, u.Opseq = []ir.Query{q}, []ir.Op{}
	var err error
	if u.UnitID, err = ir.UnitID(u); err != nil {
		t.Fatal(err)
	}
	return u
}

// A unit that sleeps or allocates past the limits is killed and recorded as
// harness errors; the pool carries on and the campaign completes.
func TestIsolation(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "contracts", "v3", "examples", "unit.example.json"))
	if err != nil {
		t.Fatal(err)
	}
	var u ir.Unit
	if err := json.Unmarshal(b, &u); err != nil {
		t.Fatal(err)
	}
	sleeper, hog := bySubject(t, u, "sleeper"), bySubject(t, u, "hog")
	l := newLab(t, []ir.Unit{sleeper, hog, bySubject(t, u, "alice"), bySubject(t, u, "bob")})
	l.m.Engines[0] = ir.EngineRef{Name: "keto", Version: "double-" + commit, Mode: "inproc", Source: "go:example.org/double@" + commit}
	l.m.GeneratorPolicy["executor"] = map[string]any{"wall_ms": 4000.0, "rss_mib": 300.0}
	l.m.OracleSet = []string{"O1", "O2", "O6"}
	o, sum := l.execute(t)
	checkPlanMatchesStore(t, o, sum)
	if sum.Discrepancies != 0 {
		t.Errorf("limit hits reached an oracle: %d discrepancies", sum.Discrepancies)
	}
	rs, err := o.Store.DB().Query("SELECT unit_id, COALESCE(error_class,''), decision_json, latency_us FROM observations")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rs.Close() }()
	killed, answered := 0, 0
	for rs.Next() {
		var unit, class, doc string
		var lat int
		if err := rs.Scan(&unit, &class, &doc, &lat); err != nil {
			t.Fatal(err)
		}
		if unit != sleeper.UnitID && unit != hog.UnitID {
			answered++
			if class != "" {
				t.Errorf("unaffected unit has error %s", class)
			}
			continue
		}
		killed++
		var d ir.Decision
		if err := json.Unmarshal([]byte(doc), &d); err != nil {
			t.Fatal(err)
		}
		if class != "harness" || d.Verdict != nil || *d.Error != (ir.DecisionError{Class: "harness"}) || lat != 0 {
			t.Errorf("killed unit recorded as %s", doc)
		}
	}
	if err := rs.Err(); err != nil || killed != 2*3*3 || answered != 2*3*3 {
		t.Errorf("killed %d, answered %d (%v)", killed, answered, err)
	}
}

func TestBudgetAndUnknownConfig(t *testing.T) {
	l := newLab(t, generated(t, 9, 4))
	l.m.OracleSet = []string{"O1"}
	two := int64(2)
	l.m.Budget = ir.Budget{Units: &two}
	o := l.options(t)
	raw := l.seal(t).Raw
	c, err := runner.Open(context.Background(), o, raw)
	if err != nil {
		t.Fatal(err)
	}
	status, sum, err := c.Execute(context.Background())
	if err != nil || status != runner.StatusBudget || sum.Plan.BaseUnits != 2 {
		t.Fatal(status, sum.Plan, err)
	}
	// Re-evaluation of a partial campaign looks only at what ran.
	if _, err := runner.Reevaluate(context.Background(), o, campaignRow(t, o.Store)); err != nil {
		t.Fatal(err)
	}

	// A config the manifest does not list never runs.
	m := l.m
	m.ConfigMatrix = m.ConfigMatrix[:1]
	sealed, err := manifest.Seal(m)
	if err != nil {
		t.Fatal(err)
	}
	o = l.options(t)
	if c, err = runner.Open(context.Background(), o, sealed.Raw); err != nil {
		t.Fatal(err)
	}
	status, _, err = c.Execute(context.Background())
	if status != runner.StatusCrashed || err == nil || campaignRow(t, o.Store).Status != runner.StatusCrashed {
		t.Fatal(status, err)
	}
}

func TestAbortIsRecorded(t *testing.T) {
	l := newLab(t, generated(t, 10, 2))
	o := l.options(t)
	c, err := runner.Open(context.Background(), o, l.seal(t).Raw)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	status, _, err := c.Execute(ctx)
	if err == nil || status != runner.StatusAborted || campaignRow(t, o.Store).Status != runner.StatusAborted || counts(t, o.Store).Observations != 0 {
		t.Fatal(status, err)
	}
}

// withRefusedSubject is u with one more initial tuple, whose subject the
// double refuses.
func withRefusedSubject(t *testing.T, u ir.Unit) ir.Unit {
	t.Helper()
	x := u.Tuples[0]
	x.Subject = ir.Subject{Type: x.Subject.Type, ID: "refused"}
	if x.Subject.Type == "" {
		t.Fatal("unit without tuples")
	}
	u.Tuples = append(append([]ir.Tuple(nil), u.Tuples...), x)
	var err error
	if u.UnitID, err = ir.UnitID(u); err != nil {
		t.Fatal(err)
	}
	return u
}

// A unit whose write the engine refuses is counted as refused: it has no
// observations, no harness errors, and no oracle sees it; the others run.
func TestRefusedUnitIsCounted(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "contracts", "v3", "examples", "unit.example.json"))
	if err != nil {
		t.Fatal(err)
	}
	var u ir.Unit
	if err := json.Unmarshal(b, &u); err != nil {
		t.Fatal(err)
	}
	u.Opseq = []ir.Op{}
	u.UnitID, _ = ir.UnitID(u)
	bad := withRefusedSubject(t, u)
	l := newLab(t, []ir.Unit{u, bad})
	l.m.Engines[0] = ir.EngineRef{Name: "keto", Version: "double-" + commit, Mode: "inproc", Source: "go:example.org/double@" + commit}
	l.m.OracleSet = []string{"O1", "O2", "O6"}
	o, sum := l.execute(t)
	configs := counts(t, o.Store).Configs
	issued, rows := issuances(bad)
	want := runner.Refused{UnitConfigs: configs, Issued: issued * configs * 3, Observations: rows * configs * 3}
	if sum.Refused != want {
		t.Fatalf("refused %+v, want %+v", sum.Refused, want)
	}
	n := counts(t, o.Store)
	p := sum.Plan
	if n.Units != 2 || n.Observations != p.Observations-want.Observations || n.Issued != p.Issued-want.Issued {
		t.Errorf("store %+v, plan %+v", n, p)
	}
	var mine int
	if err := o.Store.DB().QueryRow("SELECT count(*) FROM observations WHERE unit_id=?", bad.UnitID).Scan(&mine); err != nil || mine != 0 {
		t.Errorf("refused unit has %d observations (%v)", mine, err)
	}
	if harnessRows(t, o) != 0 || sum.Discrepancies != 0 {
		t.Errorf("%d harness rows, %d discrepancies", harnessRows(t, o), sum.Discrepancies)
	}
}

// D26: a profile speaks only for its version_range. A reported campaign of
// an engine outside it is refused and recorded; a dev campaign runs, marked.
func TestEngineOutsideProfileRange(t *testing.T) {
	units := generated(t, 11, 1)
	for _, c := range []struct {
		mode, version string
		ok, marked    bool
	}{
		{manifest.ModeReplay, "v1.0.5", true, false},
		{manifest.ModeReplay, "v2.0.0", false, false},
		{manifest.ModeDev, "v2.0.0", true, true},
	} {
		l := newLab(t, units)
		l.m.RunMode, l.m.BenchSubject, l.m.OracleSet = c.mode, "", []string{"O2"}
		if c.mode == manifest.ModeReplay {
			l.m.BenchSubject = "TEST-SUBJECT"
		}
		l.m.Engines[0] = ir.EngineRef{Name: "keto", Version: c.version, Mode: "inproc", Source: "go:example.org/keto@" + c.version}
		o := l.options(t)
		camp, err := runner.Open(context.Background(), o, l.seal(t).Raw)
		row := campaignRow(t, o.Store)
		if !c.ok {
			if err == nil || !strings.Contains(row.Rejected, "outside its profile's version_range") {
				t.Errorf("%s %s: %v / %q", c.mode, c.version, err, row.Rejected)
			}
			continue
		}
		if err != nil {
			t.Fatalf("%s %s: %v", c.mode, c.version, err)
		}
		_, sum, err := camp.Execute(context.Background())
		if err != nil || (len(sum.OutsideRange) > 0) != c.marked {
			t.Errorf("%s %s: %v, marked %v", c.mode, c.version, err, sum.OutsideRange)
		}
	}
}
