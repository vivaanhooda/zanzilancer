package readapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// readRepo reads a file below the repository root and records it in meta.
func (q *request) readRepo(rel string) ([]byte, error) {
	b, err := os.ReadFile(filepath.Join(q.srv.cfg.Root, rel))
	if err != nil {
		return nil, &HTTPError{http.StatusInternalServerError, fmt.Sprintf("%s: %v", rel, err)}
	}
	sha, err := FileSHA256(filepath.Join(q.srv.cfg.Root, rel))
	if err != nil {
		return nil, err
	}
	q.useFile(rel, sha)
	return b, nil
}

// --- /x/validation -----------------------------------------------------------

const (
	validationSummary = "experiments/results/seeded-validation-run1/summary.json"
	sfCatalogue       = "bench/seeded_faults/catalogue.json"
	findingsFile      = "docs/design/findings_public.json"
)

var thresholdKey = regexp.MustCompile(`^threshold_(\d+)_of_(\d+)$`)

func (s *Server) validation(q *request) (any, error) {
	q.queryID = "x.validation.v1"
	raw, err := q.readRepo(validationSummary)
	if err != nil {
		return nil, err
	}
	craw, err := q.readRepo(sfCatalogue)
	if err != nil {
		return nil, err
	}
	var sum struct {
		Arms           map[string]map[string]json.RawMessage `json:"arms"`
		CampaignCommit []string                              `json:"campaign_commit"`
		Seeds          []int                                 `json:"seeds"`
		Settings       map[string]any                        `json:"settings"`
	}
	if err := json.Unmarshal(raw, &sum); err != nil {
		return nil, err
	}
	var cat struct {
		Faults []struct {
			ID, Number, Mechanism, ModelledOn, Fidelity, Site string
			Expected                                          []string `json:"expected_families"`
		} `json:"faults"`
	}
	if err := json.Unmarshal(craw, &cat); err != nil {
		return nil, err
	}
	mech := map[string]map[string]any{}
	for _, f := range cat.Faults {
		mech[f.ID] = map[string]any{"mechanism": f.Mechanism, "modelled_on": f.ModelledOn, "fidelity": f.Fidelity, "site": f.Site}
	}
	type famCount struct {
		Comparisons   int64 `json:"comparisons"`
		Discrepancies int64 `json:"discrepancies"`
	}
	arms := map[string]any{}
	var total, totalDisc int64
	names := make([]string, 0, len(sum.Arms))
	for n := range sum.Arms {
		names = append(names, n)
	}
	sort.Strings(names)
	var threshold map[string]any
	for _, name := range names {
		a := sum.Arms[name]
		var fp map[string]struct {
			BaseUnits int                 `json:"base_units"`
			Campaigns int                 `json:"campaigns"`
			Families  map[string]famCount `json:"families"`
		}
		if err := json.Unmarshal(a["false_positives"], &fp); err != nil {
			return nil, err
		}
		fpOut := map[string]any{}
		for side, v := range fp {
			var c, d int64
			for _, f := range v.Families {
				c += f.Comparisons
				d += f.Discrepancies
			}
			total += c
			totalDisc += d
			fpOut[side] = map[string]any{"campaigns": v.Campaigns, "base_units": v.BaseUnits, "comparisons": c, "discrepancies": d, "families": v.Families}
		}
		var faults []map[string]any
		if err := json.Unmarshal(a["faults"], &faults); err != nil {
			return nil, err
		}
		matrix := []map[string]any{}
		for _, f := range faults {
			row := map[string]any{}
			for _, k := range []string{"id", "number", "detected", "expected", "seen", "seeds_detected", "seeds_run",
				"seeds_detected_by_family", "unexpected_families", "expected_not_seen", "why_undetected"} {
				row[k] = f[k]
			}
			if id, _ := f["id"].(string); mech[id] != nil {
				for k, v := range mech[id] {
					row[k] = v
				}
			}
			matrix = append(matrix, row)
		}
		armOut := map[string]any{"false_positives": fpOut, "matrix": matrix}
		for _, k := range []string{"faults_detected", "faults_total", "fault_rate_wilson95", "wall_s_total"} {
			armOut[k] = a[k]
		}
		for k, v := range a {
			if m := thresholdKey.FindStringSubmatch(k); m != nil {
				need, _ := strconv.Atoi(m[1])
				var passed bool
				_ = json.Unmarshal(v, &passed)
				armOut["threshold"] = map[string]any{"needed": need, "of": m[2], "passed": passed}
				if name == "full" {
					threshold = map[string]any{"arm": name, "needed": need, "passed": passed, "faults_detected": a["faults_detected"],
						"faults_total": a["faults_total"], "fault_rate_wilson95": a["fault_rate_wilson95"]}
				}
			}
		}
		arms[name] = armOut
	}
	return map[string]any{
		"threshold": threshold, "arms": arms, "families": families, "campaign_commit": sum.CampaignCommit, "seeds": sum.Seeds, "settings": sum.Settings,
		"false_positive_comparisons_total": total, "false_positive_discrepancies_total": totalDisc,
		"report": "experiments/results/seeded-validation-run1/REPORT.md",
	}, nil
}

// --- /x/facts ----------------------------------------------------------------

// fact is one fact-sheet number and how to read it from its source file.
type fact struct {
	ID, Label, Source string
	// Read returns the value from the file's bytes, or an error if the file
	// no longer says it.
	Read func([]byte) (any, error)
}

func rx(pattern string, groups ...int) func([]byte) (any, error) {
	re := regexp.MustCompile(pattern)
	return func(b []byte) (any, error) {
		m := re.FindSubmatch(b)
		if m == nil {
			return nil, fmt.Errorf("pattern %q not found", pattern)
		}
		if len(groups) == 0 {
			groups = []int{1}
		}
		var out []any
		for _, g := range groups {
			s := string(m[g])
			if n, err := strconv.ParseInt(s, 10, 64); err == nil {
				out = append(out, n)
			} else if f, err := strconv.ParseFloat(s, 64); err == nil {
				out = append(out, f)
			} else {
				out = append(out, s)
			}
		}
		if len(out) == 1 {
			return out[0], nil
		}
		return out, nil
	}
}

// ratio counts lines matching ok over lines matching all: "8/8".
func ratio(ok, all string) func([]byte) (any, error) {
	o, a := regexp.MustCompile(ok), regexp.MustCompile(all)
	return func(b []byte) (any, error) {
		n, d := len(o.FindAll(b, -1)), len(a.FindAll(b, -1))
		if d == 0 {
			return nil, fmt.Errorf("no line matches %q", all)
		}
		return fmt.Sprintf("%d/%d", n, d), nil
	}
}

func jsonPath(path ...string) func([]byte) (any, error) {
	return func(b []byte) (any, error) {
		var v any
		if err := json.Unmarshal(b, &v); err != nil {
			return nil, err
		}
		for _, p := range path {
			m, ok := v.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("%s: not an object", p)
			}
			if v, ok = m[p]; !ok {
				return nil, fmt.Errorf("key %s missing", p)
			}
		}
		return v, nil
	}
}

// injectionRows counts the rows of the detection matrix.
func injectionRows(b []byte) (any, error) {
	n, in := 0, false
	for _, l := range strings.Split(string(b), "\n") {
		switch {
		case strings.HasPrefix(l, "injection "):
			in = true
		case in && strings.TrimSpace(l) == "":
			return n, nil
		case in:
			n++
		}
	}
	if n == 0 {
		return nil, fmt.Errorf("no injection rows")
	}
	return n, nil
}

// validationComparisons sums the false-positive comparisons of every arm and side.
func validationComparisons(b []byte) (any, error) {
	var s struct {
		Arms map[string]struct {
			FalsePositives map[string]struct {
				Families map[string]struct {
					Comparisons   int64 `json:"comparisons"`
					Discrepancies int64 `json:"discrepancies"`
				} `json:"families"`
			} `json:"false_positives"`
		} `json:"arms"`
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return nil, err
	}
	var c, d int64
	for _, a := range s.Arms {
		for _, side := range a.FalsePositives {
			for _, f := range side.Families {
				c += f.Comparisons
				d += f.Discrepancies
			}
		}
	}
	return map[string]int64{"comparisons": c, "false_positives": d}, nil
}

// Facts are the fact-sheet numbers of docs/facts.md that a file in
// the repository states. Each is read from its source on every request.
var Facts = []fact{
	{"cve_subjects", "Historical semantic advisories in the seed set", "bench/authzbugbench/stage0/s_to_v.md", rx(`in the (\d+)-subject seed set`)},
	{"ref_instances", "Reference validation: random instances", "core/semantics/testdata/bruteforce_run.txt", rx(`(?m)^instances: (\d+)`)},
	{"ref_queries", "Reference validation: queries compared with the brute-force evaluator", "core/semantics/testdata/bruteforce_run.txt", rx(`(?m)^queries_compared: (\d+)`)},
	{"ref_disagreements", "Reference validation: disagreements", "core/semantics/testdata/bruteforce_run.txt", rx(`(?m)^disagreements: (\d+)`)},
	{"ref_mutants", "Reference validation: deliberately wrong semantics caught", "core/semantics/testdata/bruteforce_run.txt", ratio(`(?m)^mutant \d+ .*killed_after_instances=\d+`, `(?m)^mutant \d+ `)},
	{"ref_coverage_pct", "Reference: statement coverage (%)", "core/semantics/testdata/evidence/cover_report.txt", rx(`(?m)^total:.*?(\d+\.\d+)%`)},
	{"wf_instances", "Well-founded extension: non-stratified instances", "core/semantics/testdata/evidence/wf_unfounded.txt", rx(`(?m)^instances: (\d+)`)},
	{"wf_facts", "Well-founded extension: facts compared with an independent checker", "core/semantics/testdata/evidence/wf_unfounded.txt", rx(`(?m)^facts compared: (\d+)`)},
	{"wf_disagreements", "Well-founded extension: disagreements", "core/semantics/testdata/evidence/wf_unfounded.txt", rx(`(?m)^disagreements: (\d+)`)},
	{"wf_mutants", "Well-founded extension: mutants caught", "core/semantics/testdata/evidence/wf_mutants.txt", ratio(`(?m)^mutant +\d+ .*caught after \d+ instances`, `(?m)^mutant +\d+ `)},
	{"soundness_units", "Oracle soundness: units per engine style", "core/oracles/testdata/soundness.txt", rx(`(?m)^units (\d+), observations`)},
	{"soundness_styles", "Oracle soundness: engine styles", "core/oracles/testdata/soundness.txt", ratio(`(?m)^units \d+, observations \d+, discrepancies \d+$`, `(?m)^units \d+, observations`)},
	{"soundness_false_discrepancies", "Oracle soundness: false discrepancies (first style)", "core/oracles/testdata/soundness.txt", rx(`(?m)^units \d+, observations \d+, discrepancies (\d+)`)},
	{"sensitivity_injections", "Oracle sensitivity: planted faults (injections)", "core/oracles/testdata/detection_matrix.txt", injectionRows},
	{"k6_planner_pct", "Witness generator vs naive: units reaching OpenFGA's planner (%, naive then witness)", "bench/stage0/probe/k6_summary.md", rx(`\| default \| >=1 planner selection \| \d+/\d+ \((\d+\.\d+)%\) \| \d+/\d+ \((\d+\.\d+)%\) \|`, 1, 2)},
	{"k6_recursive_cov_pct", "Recursive-resolver coverage (%, naive then witness)", "bench/stage0/probe/k6_summary.md", rx(`recursive_resolver\.go \| \d+/\d+ stmts \((\d+\.\d+)%\) \| \d+/\d+ stmts \((\d+\.\d+)%\) \|`, 1, 2)},
	{"generator_units", "Generator: units per arm", "core/generate/testdata/evidence/summary.json", rx(`"units": (\d+)`)},
	{"generator_schema_valid", "Generator: schema-valid units (full arm)", "core/generate/testdata/evidence/schema_validation.txt", rx(`(?m)^full (\d+/\d+) schema-valid`)},
	{"generator_t2", "Generator: t=2 shape coverage (covered of feasible, first arm listed)", "core/generate/testdata/evidence/summary.json", rx(`"t2_covered": (\d+),\s*"t2_feasible": (\d+)`, 1, 2)},
	{"validation_detected", "Seeded-fault validation run 1: faults detected in the full arm", validationSummary, jsonPath("arms", "full", "faults_detected")},
	{"validation_total", "Seeded-fault validation run 1: faults planted", validationSummary, jsonPath("arms", "full", "faults_total")},
	{"validation_passed", "Seeded-fault validation run 1: target (24 of 30) met", validationSummary, jsonPath("arms", "full", "threshold_24_of_30")},
	{"validation_comparisons", "Seeded-fault validation run 1: oracle comparisons and false positives, all arms", validationSummary, validationComparisons},
}

func (s *Server) facts(q *request) (any, error) {
	q.queryID = "x.facts.v1"
	out := []map[string]any{}
	for _, f := range Facts {
		b, err := q.readRepo(f.Source)
		if err != nil {
			return nil, err
		}
		v, err := f.Read(b)
		item := map[string]any{"id": f.ID, "label": f.Label, "source": f.Source, "value": v}
		for _, m := range q.files {
			if m.Path == f.Source {
				item["sha256"] = m.SHA256
			}
		}
		if err != nil {
			item["value"], item["error"] = nil, err.Error()
		}
		out = append(out, item)
	}
	return map[string]any{"items": out}, nil
}

// --- /x/findings -------------------------------------------------------------

// findingKeys are the only keys a public finding may have: class level, no
// model, tuples, queries, seeds or ids.
var findingKeys = map[string]bool{
	"label": true, "class": true, "engine": true, "layer": true, "symptom": true, "default_config": true,
	"severity_reasoning": true, "how_found": true, "how_validated": true, "disclosure_status": true, "credit": true,
}

// CheckFindings validates findings_public.json: an object with a findings
// list whose entries use only findingKeys, with string values (bool for
// default_config).
func CheckFindings(b []byte) (any, error) {
	var doc struct {
		Version  string           `json:"version"`
		Reviewed json.RawMessage  `json:"reviewed"`
		Note     string           `json:"note"`
		Findings []map[string]any `json:"findings"`
	}
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&doc); err != nil {
		return nil, fmt.Errorf("findings_public.json: %w", err)
	}
	for i, f := range doc.Findings {
		for k, v := range f {
			if !findingKeys[k] {
				return nil, fmt.Errorf("findings_public.json: finding %d: key %q is not class-level", i, k)
			}
			switch v.(type) {
			case string:
			case bool:
				if k != "default_config" {
					return nil, fmt.Errorf("findings_public.json: finding %d: %s must be a string", i, k)
				}
			default:
				return nil, fmt.Errorf("findings_public.json: finding %d: %s must be a string", i, k)
			}
		}
	}
	return map[string]any{"version": doc.Version, "reviewed": doc.Reviewed, "note": doc.Note, "items": doc.Findings}, nil
}

func (s *Server) findings(q *request) (any, error) {
	q.queryID = "x.findings.v1"
	b, err := q.readRepo(findingsFile)
	if err != nil {
		return nil, err
	}
	return CheckFindings(b)
}

// --- /x/bundles, /x/queries --------------------------------------------------

func (s *Server) bundles(q *request) (any, error) {
	q.queryID = "x.bundles.v1"
	out := []any{}
	for _, b := range s.cfg.Bundles {
		for _, st := range s.cfg.Stores {
			if st.Bundle == b {
				q.useStore(st)
			}
		}
		out = append(out, map[string]any{"dir": displayPath(s.cfg.Root, b.Dir), "bundle": b})
	}
	return map[string]any{"items": out}, nil
}

func (s *Server) queryList(q *request) (any, error) {
	q.queryID = "x.queries.v1"
	q.fileSource = SourceReplay
	ids := make([]string, 0, len(queries))
	for id := range queries {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	out := []map[string]string{}
	for _, id := range ids {
		out = append(out, map[string]string{"query_id": id, "sql": queries[id]})
	}
	return map[string]any{"items": out}, nil
}
