package readapi

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/VivaanHooda/zanzilancer/runner/store"
)

const unitJSON = `{"unit_version":"zl-unit/3","unit_id":"u_0000000000000001","seed":1,
"module":{"ir_version":"zl-ir/3","types":[{"name":"user","relations":[]},
{"name":"doc","relations":[{"name":"viewer","allowed":[{"type":"user"}],"expr":{"op":"this"}}]}]},
"tuples":[{"object":{"type":"doc","id":"d1"},"relation":"viewer","subject":{"type":"user","id":"alice"}}],
"opseq":[],"queries":[{"kind":"check","subject":{"type":"user","id":"alice"},"relation":"viewer","object":{"type":"doc","id":"d1"}}],
"admitted_stratified":true,"provenance":{"generator":"test","generator_rules":[]},"ir_tier":"portable"}`

const manifestJSON = `{"campaign_id":"%s","run_mode":"validation","tool_commit":"abc","seeded_fault_set":["sf_x"],
"engines":[{"name":"toy","version":"seeded-abc","mode":"inproc","source":"build:x@abc"}]}`

// fixtureStore writes a store with one campaign, one unit, two configs, two
// observations and three discrepancies: one public, one never triaged and
// one made public and then withdrawn (public_ok=0 is the current event).
func fixtureStore(t *testing.T, dir, campaign string, fixture, ended bool) string {
	t.Helper()
	path := filepath.Join(dir, campaign+".sqlite")
	db, err := store.Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if fixture {
		exec(`INSERT INTO store_meta(key, value) VALUES ('fixture','1')`)
	}
	man := strings.Replace(manifestJSON, "%s", campaign, 1)
	exec(`INSERT INTO campaigns VALUES (?, 'validation', ?, ?, 'x', '2026-12-01T00:00:00Z', NULL)`, campaign, man, strings.Repeat("a", 64))
	exec(`INSERT INTO engine_builds (engine_build_id, engine, version, source, mode) VALUES ('b1','toy','seeded-abc','build:x@abc','inproc')`)
	exec(`INSERT INTO configs VALUES ('k_1','toy','{"cache.enabled":false}'), ('k_2','toy','{"cache.enabled":true}')`)
	exec(`INSERT INTO units VALUES ('u_0000000000000001', ?, 1, 'test', 1, 0, 'shape', 1, 1, 0, ?, '2026-12-16T08:00:00Z')`, campaign, unitJSON)
	dec := `{"api":"check","verdict":"%s","raw_sha256":"x"}`
	exec(`INSERT INTO observations (obs_id, campaign_id, unit_id, engine_build_id, config_id, query_index, repeat_index, op_cursor, api, verdict, decision_json, latency_us)
	  VALUES ('o_1', ?, 'u_0000000000000001', 'b1', 'k_1', 0, 1, 0, 'check', 'ALLOW', ?, 10),
	         ('o_2', ?, 'u_0000000000000001', 'b1', 'k_2', 0, 1, 0, 'check', 'DENY', ?, 12)`,
		campaign, strings.Replace(dec, "%s", "ALLOW", 1), campaign, strings.Replace(dec, "%s", "DENY", 1))
	for i, at := range []string{"2026-12-16T08:00:01.5Z", "2026-12-16T08:00:02Z", "2026-12-16T08:00:03Z"} {
		id := []string{"d_public", "d_never", "d_withdrawn"}[i]
		fam := []string{"O2", "O1", "O3"}[i]
		exec(`INSERT INTO discrepancies VALUES (?, ?, 'u_0000000000000001', ?, 'O2.config_equal', 'up', 'none', 'F1', ?, 'validation', ?, ?)`,
			id, campaign, fam, "sig"+id, `{"disc_id":"`+id+`","observation_ids":["o_1","o_2"],"reference_verdict":"ALLOW"}`, at)
	}
	exec(`INSERT INTO triage_events (disc_id, state, public_ok, locus, author, at) VALUES
	  ('d_public','known',1,'cache','vivaan','t'), ('d_withdrawn','known',1,'cache','vivaan','t'), ('d_withdrawn','confirmed',0,NULL,'vivaan','t2')`)
	if ended {
		exec(`INSERT INTO campaign_end VALUES (?, '2026-12-16T08:00:05Z', 'completed', '{"plan":{"base_units":1},"discrepancies":3,"measurements":[{"family":"O2","kind":"comparisons","count":7}]}')`, campaign)
	}
	if _, err := db.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		t.Fatal(err)
	}
	return path
}

func repoRoot(t *testing.T) string {
	t.Helper()
	r, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func newServer(t *testing.T, stores ...*Store) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(New(Config{Stores: stores, Root: repoRoot(t), Sleep: func(context.Context, time.Duration) error { return nil }}))
	t.Cleanup(srv.Close)
	return srv
}

type env struct {
	Data json.RawMessage `json:"data"`
	Meta Meta            `json:"meta"`
}

func get(t *testing.T, srv *httptest.Server, path string, want int) env {
	t.Helper()
	r, err := http.Get(srv.URL + "/api/v1" + path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Body.Close() }()
	b, _ := io.ReadAll(r.Body)
	if r.StatusCode != want {
		t.Fatalf("GET %s: status %d, want %d: %s", path, r.StatusCode, want, b)
	}
	var e env
	if err := json.Unmarshal(b, &e); err != nil {
		t.Fatalf("GET %s: %v: %s", path, err, b)
	}
	if e.Meta.APIVersion != APIVersion || e.Meta.GeneratedAt == "" || e.Meta.QueryID == "" || e.Meta.CampaignIDs == nil {
		t.Fatalf("GET %s: incomplete meta %+v", path, e.Meta)
	}
	return e
}

func open(t *testing.T, path string, b *Bundle) *Store {
	t.Helper()
	s, err := OpenStore(context.Background(), path, b)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestEndpointsAndPublicFilter(t *testing.T) {
	dir := t.TempDir()
	st := open(t, fixtureStore(t, dir, "c_0000000000000001", false, true), &Bundle{Name: "b"})
	srv := newServer(t, st)

	e := get(t, srv, "/meta", 200)
	if e.Meta.Source != SourceReplay || len(e.Meta.StoreSHA256) != 64 {
		t.Fatalf("meta: %+v", e.Meta)
	}

	e = get(t, srv, "/campaigns", 200)
	var list struct{ Items []CampaignItem }
	_ = json.Unmarshal(e.Data, &list)
	if len(list.Items) != 1 || list.Items[0].Discrepancies != 1 || *e.Meta.HiddenCount != 2 {
		t.Fatalf("campaigns: %s hidden %v", e.Data, e.Meta.HiddenCount)
	}
	get(t, srv, "/campaigns?run_mode=blind", 200)
	get(t, srv, "/campaigns?run_mode=nope", 400)

	e = get(t, srv, "/campaigns/c_0000000000000001", 200)
	if strings.Contains(string(e.Data), `"discrepancies":3`) || strings.Contains(string(e.Data), `"measurements":[`) ||
		!strings.Contains(string(e.Data), `"discrepancies_by_family":{"O2":1}`) {
		t.Fatalf("campaign detail leaks hidden counts: %s", e.Data)
	}
	if e.Meta.ReplayOf == "" || e.Meta.CampaignIDs[0] != "c_0000000000000001" {
		t.Fatalf("campaign meta: %+v", e.Meta)
	}
	get(t, srv, "/campaigns/c_nope", 404)

	e = get(t, srv, "/campaigns/c_0000000000000001/discrepancies", 200)
	var dl struct {
		Items []DiscItem
		Total int
	}
	_ = json.Unmarshal(e.Data, &dl)
	if dl.Total != 1 || len(dl.Items) != 1 || dl.Items[0].DiscID != "d_public" || *e.Meta.HiddenCount != 2 {
		t.Fatalf("discrepancies: %s", e.Data)
	}
	if strings.Contains(string(e.Data), "d_never") || strings.Contains(string(e.Data), "d_withdrawn") {
		t.Fatal("hidden ids leaked")
	}
	e = get(t, srv, "/campaigns/c_0000000000000001/discrepancies?family=O3", 200)
	_ = json.Unmarshal(e.Data, &dl)
	if dl.Total != 0 {
		t.Fatalf("withdrawn O3 visible: %s", e.Data)
	}

	e = get(t, srv, "/discrepancies/d_public", 200)
	var det struct {
		WitnessGraph struct {
			Root  string
			Nodes []map[string]any
		} `json:"witness_graph"`
		Configs         []ConfigItem `json:"configs"`
		Observations    []ObsItem    `json:"observations"`
		Triage          []map[string]any
		ReferenceAnswer *string `json:"reference_answer"`
	}
	if err := json.Unmarshal(e.Data, &det); err != nil {
		t.Fatal(err)
	}
	if det.WitnessGraph.Root == "" || len(det.WitnessGraph.Nodes) == 0 || len(det.Configs) != 2 || len(det.Observations) != 2 ||
		len(det.Triage) != 1 || det.ReferenceAnswer == nil || *det.ReferenceAnswer != "ALLOW" {
		t.Fatalf("detail: %s", e.Data)
	}
	// Hidden and missing look the same.
	a := get(t, srv, "/discrepancies/d_never", 404)
	b := get(t, srv, "/discrepancies/d_missing", 404)
	if string(a.Data) != string(b.Data) || len(a.Meta.CampaignIDs) != 0 || a.Meta.StoreSHA256 != "" {
		t.Fatalf("404s differ or leak: %+v %+v", a, b)
	}
	get(t, srv, "/discrepancies/d_withdrawn", 404)

	for _, m := range tsMetrics {
		e = get(t, srv, "/campaigns/c_0000000000000001/timeseries?metric="+m, 200)
		var ts struct {
			Points [][2]float64
		}
		_ = json.Unmarshal(e.Data, &ts)
		switch m {
		case "units", "decisions":
			if len(ts.Points) == 0 {
				t.Fatalf("%s: no points: %s", m, e.Data)
			}
		case "discrepancies", "distinct_signatures":
			if last := ts.Points[len(ts.Points)-1]; last != [2]float64{2000, 1} || *e.Meta.HiddenCount != 2 {
				t.Fatalf("%s: %s", m, e.Data)
			}
		}
	}
	get(t, srv, "/campaigns/c_0000000000000001/timeseries?metric=bogus", 400)

	e = get(t, srv, "/oracle-power", 200)
	if !strings.Contains(string(e.Data), `{"col":"sf_x","detected":1,"row":"O2","total":1}`) ||
		strings.Contains(string(e.Data), `"row":"O3","total":1,"detected":1`) || *e.Meta.HiddenCount != 2 {
		t.Fatalf("oracle-power: %s", e.Data)
	}
	get(t, srv, "/oracle-power?campaign=c_nope", 404)
	get(t, srv, "/bench/subjects", 200)
	get(t, srv, "/bench/subjects/CVE-0000-1/replays", 404)
	get(t, srv, "/divergences", 404)
	get(t, srv, "/x/queries", 200)
	get(t, srv, "/x/bundles", 200)
	get(t, srv, "/nowhere", 404)

	e = get(t, srv, "/x/walkthrough/unit", 200)
	if !strings.Contains(string(e.Data), `"disc_id":"d_public"`) {
		t.Fatalf("walkthrough unit: %s", e.Data)
	}
	for _, p := range []string{"witness", "comparison", "pipeline", "oracles"} {
		e = get(t, srv, "/x/walkthrough/"+p, 200)
		if strings.Contains(string(e.Data), "d_never") || strings.Contains(string(e.Data), "d_withdrawn") {
			t.Fatalf("walkthrough %s leaks hidden ids", p)
		}
	}
	get(t, srv, "/x/walkthrough/unit?disc=d_never", 404)
	get(t, srv, "/x/walkthrough/unit?family=O1", 404)
}

func TestSources(t *testing.T) {
	dir := t.TempDir()
	fx := open(t, fixtureStore(t, dir, "c_00000000000000f1", true, true), nil)
	if !fx.Fixture {
		t.Fatal("fixture key not seen")
	}
	srv := newServer(t, fx)
	for _, p := range []string{"/meta", "/campaigns", "/campaigns/c_00000000000000f1"} {
		if e := get(t, srv, p, 200); e.Meta.Source != SourceFixture {
			t.Fatalf("%s: source %s, want fixture", p, e.Meta.Source)
		}
	}
	// Mixed stores carry the least trustworthy source.
	rec := open(t, fixtureStore(t, dir, "c_00000000000000a1", false, true), nil)
	srv = newServer(t, rec, fx)
	if e := get(t, srv, "/campaigns", 200); e.Meta.Source != SourceFixture || len(e.Meta.Stores) != 2 {
		t.Fatalf("mixed: %+v", e.Meta)
	}
	if e := get(t, srv, "/campaigns/c_00000000000000a1", 200); e.Meta.Source != SourceReplay {
		t.Fatalf("ended -store campaign: %s, want replay", e.Meta.Source)
	}
	// A campaign that has not ended in a store written just now is live.
	run := open(t, fixtureStore(t, dir, "c_00000000000000b1", false, false), nil)
	srv = newServer(t, run)
	if e := get(t, srv, "/campaigns/c_00000000000000b1", 200); e.Meta.Source != SourceLive || e.Meta.ReplayOf != "" {
		t.Fatalf("running: %+v", e.Meta)
	}
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(run.Path, old, old); err != nil {
		t.Fatal(err)
	}
	if e := get(t, srv, "/campaigns/c_00000000000000b1", 200); e.Meta.Source != SourceReplay {
		t.Fatalf("stale unended campaign: %s, want replay", e.Meta.Source)
	}
}

func TestReadOnly(t *testing.T) {
	st := open(t, fixtureStore(t, t.TempDir(), "c_0000000000000001", false, true), nil)
	if _, err := st.DB.Exec(`INSERT INTO store_meta(key, value) VALUES ('x','y')`); err == nil {
		t.Fatal("write to a read-only store succeeded")
	}
}

func TestEventsReplay(t *testing.T) {
	st := open(t, fixtureStore(t, t.TempDir(), "c_0000000000000001", false, true), &Bundle{Name: "b"})
	srv := newServer(t, st)
	r, err := http.Get(srv.URL + "/api/v1/campaigns/c_0000000000000001/events")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Body.Close() }()
	if ct := r.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("content type %q", ct)
	}
	kinds := map[string]int{}
	sc := bufio.NewScanner(r.Body)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	var last string
	for sc.Scan() {
		l := sc.Text()
		if k, ok := strings.CutPrefix(l, "event: "); ok {
			kinds[k]++
			last = k
		}
		if d, ok := strings.CutPrefix(l, "data: "); ok {
			var e env
			if err := json.Unmarshal([]byte(d), &e); err != nil || e.Meta.Source != SourceReplay {
				t.Fatalf("event data %s: %v", d, err)
			}
			if strings.Contains(d, "d_never") || strings.Contains(d, "d_withdrawn") {
				t.Fatal("hidden discrepancy streamed")
			}
		}
	}
	if kinds["metric"] == 0 || kinds["discrepancy"] != 1 || kinds["end"] != 1 || last != "end" {
		t.Fatalf("events %v, last %s", kinds, last)
	}
}

func TestBundleVerification(t *testing.T) {
	dir := t.TempDir()
	p := fixtureStore(t, dir, "c_0000000000000001", false, true)
	sha, err := FileSHA256(p)
	if err != nil {
		t.Fatal(err)
	}
	fi, _ := os.Stat(p)
	write := func(sha string) {
		b, _ := json.Marshal(Bundle{Version: BundleVersion, Name: "t", Kind: "replay",
			Stores: []BundleStore{{Path: filepath.Base(p), SHA256: sha, Bytes: fi.Size()}}})
		if err := os.WriteFile(filepath.Join(dir, BundleFileName), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(sha)
	if _, err := LoadBundles(dir); err != nil {
		t.Fatal(err)
	}
	write(strings.Repeat("0", 64))
	if _, err := LoadBundles(dir); err == nil || !strings.Contains(err.Error(), "sha256") {
		t.Fatalf("tampered bundle accepted: %v", err)
	}
}

func TestFindingsCheck(t *testing.T) {
	ok := `{"version":"1","reviewed":null,"note":"","findings":[{"label":"F-A","engine":"x","default_config":true}]}`
	if _, err := CheckFindings([]byte(ok)); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{
		`{"findings":[{"label":"F-A","tuples":"doc:1#viewer@user:a"}]}`,
		`{"findings":[{"label":"F-A","model":{"types":[]}}]}`,
		`{"findings":[],"reproducer":"x"}`,
		`{"findings":[{"engine":["x"]}]}`,
	} {
		if _, err := CheckFindings([]byte(bad)); err == nil {
			t.Fatalf("accepted %s", bad)
		}
	}
	b, err := os.ReadFile(filepath.Join(repoRoot(t), findingsFile))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := CheckFindings(b); err != nil {
		t.Fatal(err)
	}
}

// TestRepoExtensions reads the real repository files: every fact must still
// be found in its source.
func TestRepoExtensions(t *testing.T) {
	srv := newServer(t)
	e := get(t, srv, "/x/facts", 200)
	var facts struct{ Items []map[string]any }
	_ = json.Unmarshal(e.Data, &facts)
	if len(facts.Items) != len(Facts) {
		t.Fatalf("facts: %s", e.Data)
	}
	for _, f := range facts.Items {
		if f["error"] != nil || f["value"] == nil || len(f["sha256"].(string)) != 64 {
			t.Errorf("fact %v", f)
		}
	}
	e = get(t, srv, "/x/validation", 200)
	var g struct {
		Threshold map[string]any `json:"threshold"`
	}
	_ = json.Unmarshal(e.Data, &g)
	if g.Threshold["faults_detected"] != 13.0 || g.Threshold["needed"] != 24.0 || g.Threshold["passed"] != false {
		t.Fatalf("validation threshold: %v", g.Threshold)
	}
	if e.Meta.Source != SourceReplay || len(e.Meta.Files) != 2 {
		t.Fatalf("validation meta: %+v", e.Meta)
	}
	get(t, srv, "/x/findings", 200)
}
