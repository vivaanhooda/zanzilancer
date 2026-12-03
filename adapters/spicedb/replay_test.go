package spicedb

// Container mode: replay of GHSA-9m7r-g8hg-x3vr from the CVE reproduction unit, compared
// with the recorded CVE reproduction logs. Needs docker and the images, so it runs only with
// ZL_CONTAINER=1. Replay-only: the unit has derived_from_bug=true.

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/VivaanHooda/zanzilancer/adapters/profile/contract"
	"github.com/VivaanHooda/zanzilancer/core/ir"
)

const replayDir = repoRoot + "/bench/authzbugbench/stage0/ghsa-9m7r-g8hg-x3vr"

var replayImages = []struct {
	label string // label of the recorded CVE reproduction log
	img   Image
	vuln  bool
}{
	{"vuln-v1.46.2", Image{Version: "v1.46.2", Source: "authzed/spicedb@sha256:f84a381f5557d2dc9915aa2fffb4cedd5400d43e10e30c16f35b53afdf08a3b6"}, true},
	{"vuln-v1.47.0-build", Image{Version: "v1.47.0", Source: "build:github.com/authzed/spicedb@afd982cf7b0997eaa5ee60016e820b5d789d1c0a",
		Local: "zl/spicedb:v1.47.0-build", LocalID: "sha256:cdb005b3aa06b2fcd9959507852175a2e8758a7d4063fcecc97e00799afeea2a"}, true},
	{"fixed-v1.47.1", Image{Version: "v1.47.1", Source: "authzed/spicedb@sha256:25c5499a43fdb206b7b1b72da4ba7ca911d92fd80d4d08ce2e95bf7ea0709788"}, false},
}

func TestImageRefs(t *testing.T) {
	for _, i := range []Image{{}, {Source: "authzed/spicedb:v1.47.1"}, {Source: "build:github.com/authzed/spicedb@afd982cf7b0997eaa5ee60016e820b5d789d1c0a"}} {
		if r, err := i.ref(); err == nil {
			t.Errorf("accepted %+v as %s", i, r)
		}
	}
	for _, x := range append(replayImages[:0:0], replayImages...) {
		if _, err := x.img.ref(); err != nil {
			t.Error(err)
		}
	}
	if _, err := DefaultImage.ref(); err != nil {
		t.Error(err)
	}
}

func TestServeFlags(t *testing.T) {
	p, _ := ProfileTyped()
	s, err := parseConfig(p, nil)
	if err != nil || len(s.serveFlags()) != 0 {
		t.Errorf("defaults: %v %v", s.serveFlags(), err)
	}
	s, _ = parseConfig(p, contract.Config{"dispatch_cache.enabled": false, "dispatch.topology": "cluster_dispatch", "experimental_query_plan": []any{"check", "lr", "ls"}})
	want := "--dispatch-cache-enabled=false --dispatch-cluster-enabled=true --dispatch-upstream-addr=127.0.0.1:50053 --experimental-query-plan=check,lr,ls"
	if got := strings.Join(s.serveFlags(), " "); got != want {
		t.Errorf("got %s", got)
	}
}

// recordedAnswers returns the recorded CVE reproduction answers for scenario s1 in the unit's query order,
// and how many repeats each had (they must all agree).
func recordedAnswers(t *testing.T, label, config string) []string {
	t.Helper()
	f, err := os.Open(filepath.Join(replayDir, "logs", label+"."+config+".summary.txt"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	line := regexp.MustCompile(`^s1_advisory\s+(.*?)\s+k=\d+ (.*)$`)
	ans := map[string]string{}
	for sc := bufio.NewScanner(f); sc.Scan(); {
		m := line.FindStringSubmatch(sc.Text())
		if m == nil {
			continue
		}
		if old, ok := ans[m[1]]; ok && old != m[2] {
			t.Fatalf("%s: recorded repeats differ for %s", label, m[1])
		}
		ans[m[1]] = m[2]
	}
	var out []string
	for _, q := range []string{"LR view special_user:specialuser", "check system:somesystem#view@special_user:specialuser",
		"LS system:somesystem#view type=special_user", "LR view user:someuser1"} {
		if ans[q] == "" {
			t.Fatalf("%s.%s: no answer for %q", label, config, q)
		}
		out = append(out, ans[q])
	}
	return out
}

// short renders a decision like the CVE reproduction summaries: ids only.
func short(d ir.Decision) string {
	if d.Enum == nil {
		return key1(d)
	}
	ids := []string{}
	for _, s := range d.Enum.Items {
		ids = append(ids, s.ID)
	}
	return "[" + strings.Join(ids, ", ") + "]"
}

type replayRow struct {
	Engine   ir.EngineRef `json:"engine"`
	Config   string       `json:"config"`
	Query    int          `json:"query_index"`
	Kind     string       `json:"kind"`
	Repeats  []string     `json:"repeats"`
	Recorded string       `json:"recorded"`
	Matching bool         `json:"matches_recorded"`
}

func TestReplay9m7r(t *testing.T) {
	if os.Getenv("ZL_CONTAINER") == "" {
		t.Skip("set ZL_CONTAINER=1 to run engine containers")
	}
	u := readUnit(t, filepath.Join(replayDir, "unit.json"))
	if !u.Provenance.DerivedFromBug {
		t.Fatal("the replay unit must be marked derived_from_bug")
	}
	recipe, err := os.ReadFile(filepath.Join(replayDir, "build/Dockerfile.zl"))
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(recipe)
	configs := map[string]contract.Config{"default": {}, "lr3": {"experimental_lookup_resources_version": "lr3"},
		"dispatchcache-off": {"dispatch_cache.enabled": false, "cluster_dispatch_cache.enabled": false}}
	var rows []replayRow
	for _, im := range replayImages {
		if im.img.Local != "" {
			im.img.RecipeSHA = hex.EncodeToString(sum[:])
		}
		for _, cn := range []string{"default", "dispatchcache-off", "lr3"} {
			inst, err := NewContainer(im.img).Start(testCtx(t), ModeContainer, configs[cn])
			if err != nil {
				t.Fatal(err)
			}
			ref, _ := EngineRef(inst)
			if ref.Arch == "" || ref.Source == "" {
				t.Errorf("provenance not recorded: %+v", ref)
			}
			load(t, inst, u.Module, u.Tuples)
			want := recordedAnswers(t, im.label, cn)
			lrComplete, checkAllow := false, false
			for qi, q := range u.Queries {
				row := replayRow{Engine: ref, Config: cn, Query: qi, Kind: q.Kind, Recorded: want[qi], Matching: true}
				for range 3 {
					ds, err := run(testCtx(t), inst, q, contract.Consistency{"mode": q.Consistency.Mode})
					if err != nil {
						t.Fatal(err)
					}
					got := short(ds[0])
					row.Repeats = append(row.Repeats, got)
					if got != want[qi] {
						row.Matching = false
						t.Errorf("%s %s q%d: got %s, recorded %s", im.label, cn, qi, got, want[qi])
					}
					switch qi {
					case 0:
						lrComplete = got == "[somesystem]"
					case 1:
						checkAllow = got == "ALLOW"
					}
				}
				rows = append(rows, row)
			}
			if !checkAllow || lrComplete == im.vuln {
				t.Errorf("%s %s: check ALLOW=%v, LookupResources complete=%v, vulnerable=%v", im.label, cn, checkAllow, lrComplete, im.vuln)
			}
			if err := inst.Close(); err != nil {
				t.Error(err)
			}
		}
	}
	b, err := json.MarshalIndent(map[string]any{"generated_by": "TestReplay9m7r", "run_mode": "replay", "unit_id": u.UnitID,
		"derived_from_bug": true, "bench_subject": "GHSA-9m7r-g8hg-x3vr", "k_repeats": 3, "rows": rows}, "", " ")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%d rows", len(rows))
	evidence(t, "replay_9m7r.json", append(b, '\n'))
}

// TestContainerLifecycle: Reset gives an empty store, the engine limit holds,
// and Close removes the container.
func TestContainerLifecycle(t *testing.T) {
	if os.Getenv("ZL_CONTAINER") == "" {
		t.Skip("set ZL_CONTAINER=1 to run engine containers")
	}
	a := NewContainer(replayImages[2].img)
	var insts []contract.Instance
	for range maxEngines {
		i, err := a.Start(testCtx(t), ModeContainer, nil)
		if err != nil {
			t.Fatal(err)
		}
		insts = append(insts, i)
	}
	if _, err := a.Start(testCtx(t), ModeContainer, nil); err == nil {
		t.Error("a third engine container was started")
	}
	load(t, insts[0], plainModule(), plainTuples)
	if err := insts[0].Reset(testCtx(t)); err != nil {
		t.Fatal(err)
	}
	q := ir.Query{Kind: "check", Subject: subj("user", "ann"), Relation: "viewer", Object: obj("doc", "d1")}
	if d := mustRun(t, insts[0], q)[0]; d.Error == nil {
		t.Errorf("the schema survived Reset: %+v", d)
	}
	if _, ok := insts[0].Coverage(); ok {
		t.Error("a container has no coverage")
	}
	for _, i := range insts {
		if err := i.Close(); err != nil {
			t.Error(err)
		}
	}
	out, err := docker(testCtx(t), "ps", "--all", "--quiet", "--filter", "label="+containerLabel)
	if err != nil || out != "" {
		t.Errorf("containers left behind: %q %v", out, err)
	}
	// An image that is not the pinned build is refused.
	bad := replayImages[1].img
	bad.LocalID = "sha256:" + strings.Repeat("0", 64)
	if _, err := NewContainer(bad).Start(testCtx(t), ModeContainer, nil); err == nil || !strings.Contains(err.Error(), "has id") {
		t.Errorf("wrong build accepted: %v", err)
	}
}

// TestContainerPinnedRelease runs the default image, also as a one-node
// dispatch cluster, so the published release answers like the embedded one.
func TestContainerPinnedRelease(t *testing.T) {
	if os.Getenv("ZL_CONTAINER") == "" {
		t.Skip("set ZL_CONTAINER=1 to run engine containers")
	}
	for _, cfg := range []contract.Config{{}, {"dispatch.topology": "cluster_dispatch"}} {
		inst, err := New().Start(testCtx(t), ModeContainer, cfg)
		if err != nil {
			t.Fatal(err)
		}
		load(t, inst, wildcardModule(), wildcardTuples)
		for _, x := range []struct {
			q    ir.Query
			want string
		}{
			{ir.Query{Kind: "check", Subject: subj("user", "ann"), Relation: "viewer", Object: obj("doc", "d1")}, "ALLOW"},
			{ir.Query{Kind: "check", Subject: subj("user", "eve"), Relation: "viewer", Object: obj("doc", "d1")}, "DENY"},
			{ir.Query{Kind: "list_subjects", Object: obj("doc", "d1"), Relation: "viewer", SubjectType: "user"}, "{user:*}"},
		} {
			if got := key(x.q, mustRun(t, inst, x.q)); got != x.want {
				t.Errorf("%v %s: got %s, want %s", cfg, x.q.Kind, got, x.want)
			}
		}
		if err := inst.Close(); err != nil {
			t.Error(err)
		}
	}
}

// TestKilledWorkerLeavesNothing kills a process that owns a container, checks
// that the container survives it (the reason for sweeping), and that the next
// start removes it while a live owner's container stays.
func TestKilledWorkerLeavesNothing(t *testing.T) {
	if os.Getenv("ZL_CONTAINER") == "" {
		t.Skip("set ZL_CONTAINER=1 to run engine containers")
	}
	ctx := testCtx(t)
	mine := func() []string {
		out, err := docker(ctx, "ps", "--all", "--quiet", "--filter", "label="+engineLabel)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Fields(out)
	}
	if n := len(mine()); n != 0 {
		t.Fatalf("%d containers before the test", n)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestContainerOwnerChild$", "-test.v")
	cmd.Env = append(os.Environ(), "ZL_OWNER_CHILD=1")
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	ready := false
	for sc := bufio.NewScanner(out); sc.Scan(); {
		if ready = strings.Contains(sc.Text(), "OWNER READY"); ready {
			break
		}
	}
	if err := cmd.Process.Kill(); err != nil || !ready {
		t.Fatalf("child: ready=%v %v", ready, err)
	}
	_ = cmd.Wait()
	orphans := mine()
	if len(orphans) != 1 {
		t.Fatalf("want one orphan, got %v", orphans)
	}
	mem, err := docker(ctx, "inspect", "--format", "{{.HostConfig.Memory}} {{.HostConfig.MemorySwap}}", orphans[0])
	if err != nil || mem != "2147483648 2147483648" {
		t.Errorf("container memory limit: %q %v", mem, err)
	}
	a, err := NewContainer(replayImages[2].img).Start(ctx, ModeContainer, nil)
	if err != nil {
		t.Fatal(err)
	}
	if now := mine(); len(now) != 1 || now[0] == orphans[0] {
		t.Errorf("start did not remove the orphan: %v", now)
	}
	// A second owner starting, or closing, must not touch a live one's container.
	b, err := NewContainer(replayImages[2].img).Start(ctx, ModeContainer, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Close(); err != nil {
		t.Error(err)
	}
	if n := len(mine()); n != 1 {
		t.Errorf("%d containers, want the live one", n)
	}
	if err := a.Close(); err != nil {
		t.Error(err)
	}
	if n := len(mine()); n != 0 {
		t.Errorf("%d containers left", n)
	}
}

func TestContainerOwnerChild(t *testing.T) {
	if os.Getenv("ZL_OWNER_CHILD") == "" {
		t.Skip("child process body")
	}
	if _, err := NewContainer(replayImages[2].img).Start(context.Background(), ModeContainer, nil); err != nil {
		t.Fatal(err)
	}
	fmt.Println("OWNER READY")
	time.Sleep(time.Minute)
}
