// Package readapi is the read API (zl serve), contract
// contracts/v3/readapi.openapi.yaml (zl-readapi/3), plus the additive
// /api/v1/x/... routes of docs/design/readapi_extensions.md.
//
// It only reads. Stores are opened read-only, recorded bundles immutable.
// Every response is an Envelope whose meta says where the data came from
// (live, replay or fixture). A discrepancy is visible only when its current
// triage event (latest per disc_id) has public_ok = 1; every other
// discrepancy is never returned, never counted in a visible aggregate and
// never named, and shows up only as meta.hidden_count.
package readapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// APIVersion is meta.api_version.
const APIVersion = "zl-readapi/3"

// visible is the SQL predicate for a discrepancy row aliased d that the API
// may show: its current triage state is public. No triage at all is not public.
const visible = `EXISTS (SELECT 1 FROM triage_current tc WHERE tc.disc_id = d.disc_id AND tc.public_ok = 1)`

// Config configures a Server.
type Config struct {
	Stores      []*Store  // every store served, from -store and from bundles
	Bundles     []*Bundle // recorded bundles (their stores are in Stores too)
	Root        string    // repository root: /x/ routes read files below it
	ReplaySpeed float64   // SSE replay pace (1 = recorded speed)
	Now         func() time.Time
	// Sleep waits during an SSE replay; tests replace it.
	Sleep func(context.Context, time.Duration) error
}

// Server serves the read-API.
type Server struct {
	cfg Config
	mux *http.ServeMux
}

// New makes a Server.
func New(cfg Config) *Server {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.ReplaySpeed <= 0 {
		cfg.ReplaySpeed = 1
	}
	if cfg.Sleep == nil {
		cfg.Sleep = func(ctx context.Context, d time.Duration) error {
			t := time.NewTimer(d)
			defer t.Stop()
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-t.C:
				return nil
			}
		}
	}
	if cfg.Root == "" {
		cfg.Root = "."
	}
	s := &Server{cfg: cfg, mux: http.NewServeMux()}
	s.routes()
	return s
}

func (s *Server) routes() {
	h := func(pattern string, f func(*request) (any, error)) {
		s.mux.HandleFunc("GET /api/v1"+pattern, func(w http.ResponseWriter, r *http.Request) { s.serve(w, r, f) })
	}
	// Contract routes.
	h("/meta", s.meta)
	h("/campaigns", s.campaigns)
	h("/campaigns/{id}", s.campaign)
	h("/campaigns/{id}/timeseries", s.timeseries)
	s.mux.HandleFunc("GET /api/v1/campaigns/{id}/events", s.events)
	h("/campaigns/{id}/discrepancies", s.discrepancies)
	h("/discrepancies/{id}", s.discrepancy)
	h("/oracle-power", s.oraclePower)
	h("/bench/subjects", s.benchSubjects)
	h("/bench/subjects/{id}/replays", s.benchReplays)
	h("/divergences", s.divergences)
	// Additive extensions (docs/design/readapi_extensions.md).
	h("/x/validation", s.validation)
	h("/x/facts", s.facts)
	h("/x/findings", s.findings)
	h("/x/bundles", s.bundles)
	h("/x/queries", s.queryList)
	h("/x/walkthrough/unit", s.walkUnit)
	h("/x/walkthrough/witness", s.walkWitness)
	h("/x/walkthrough/comparison", s.walkComparison)
	h("/x/walkthrough/pipeline", s.walkPipeline)
	h("/x/walkthrough/oracles", s.walkOracles)
	s.mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		s.write(w, http.StatusNotFound, notFoundEnvelope(s.cfg.Now()))
	})
}

// ServeHTTP implements http.Handler. The API is read-only and local; any
// origin may read it (a front end may run on another port).
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Cache-Control", "no-store")
	s.mux.ServeHTTP(w, r)
}

// Meta is the contract's Meta, plus the additive stores and files lists.
type Meta struct {
	APIVersion  string   `json:"api_version"`
	Source      string   `json:"source"`
	ReplayOf    string   `json:"replay_of,omitempty"`
	CampaignIDs []string `json:"campaign_ids"`
	StoreSHA256 string   `json:"store_sha256"`
	QueryID     string   `json:"query_id"`
	HiddenCount *int     `json:"hidden_count,omitempty"`
	GeneratedAt string   `json:"generated_at"`

	// Stores lists every store the response read, when that is more than
	// one: store_sha256 is then the sha256 of the sorted "sha256  path" lines.
	Stores []MetaFile `json:"stores,omitempty"`
	// Files lists the repository or bundle files an /x/ response read.
	Files []MetaFile `json:"files,omitempty"`
}

// MetaFile is a file a response read.
type MetaFile struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}

// Envelope wraps every response.
type Envelope struct {
	Data any  `json:"data"`
	Meta Meta `json:"meta"`
}

// HTTPError is an error with a status.
type HTTPError struct {
	Status int
	Msg    string
}

func (e *HTTPError) Error() string { return e.Msg }

func badRequest(format string, a ...any) error {
	return &HTTPError{http.StatusBadRequest, fmt.Sprintf(format, a...)}
}

// errNotFound is the one answer for a missing and a non-public id alike.
var errNotFound = &HTTPError{http.StatusNotFound, "not found"}

// request is one request and the provenance its handler collects.
type request struct {
	*http.Request
	ctx       context.Context
	srv       *Server
	stores    map[*Store]bool
	campaigns map[string]*Store
	files     []MetaFile
	queryID   string
	hidden    *int
	// fileSource overrides the source of a file-only response.
	fileSource string
}

func (s *Server) newRequest(r *http.Request) *request {
	return &request{Request: r, ctx: r.Context(), srv: s, stores: map[*Store]bool{}, campaigns: map[string]*Store{}}
}

// useStore records that the response read a store.
func (q *request) useStore(st *Store) { q.stores[st] = true }

// useCampaign records that the response read a campaign.
func (q *request) useCampaign(st *Store, id string) {
	q.stores[st] = true
	q.campaigns[id] = st
}

// useFile records a file the response read, by its path relative to the
// repository root (or the bundle) and its sha256.
func (q *request) useFile(path, sha string) {
	for _, f := range q.files {
		if f.Path == path {
			return
		}
	}
	q.files = append(q.files, MetaFile{Path: filepath.ToSlash(path), SHA256: sha})
}

func (q *request) addHidden(n int) {
	if q.hidden == nil {
		q.hidden = new(int)
	}
	*q.hidden += n
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request, f func(*request) (any, error)) {
	q := s.newRequest(r)
	data, err := f(q)
	if err != nil {
		var he *HTTPError
		if !errors.As(err, &he) {
			he = &HTTPError{http.StatusInternalServerError, err.Error()}
		}
		if he.Status == http.StatusNotFound {
			// Missing and non-public look the same: no ids, no store.
			s.write(w, he.Status, notFoundEnvelope(s.cfg.Now()))
			return
		}
		m, merr := q.meta()
		if merr != nil {
			m = Meta{APIVersion: APIVersion, Source: s.baseSource(q.ctx), CampaignIDs: []string{}, GeneratedAt: stamp(s.cfg.Now())}
		}
		s.write(w, he.Status, Envelope{Data: map[string]string{"error": he.Msg}, Meta: m})
		return
	}
	m, err := q.meta()
	if err != nil {
		s.write(w, http.StatusInternalServerError, Envelope{Data: map[string]string{"error": err.Error()},
			Meta: Meta{APIVersion: APIVersion, Source: s.baseSource(q.ctx), CampaignIDs: []string{}, GeneratedAt: stamp(s.cfg.Now())}})
		return
	}
	s.write(w, http.StatusOK, Envelope{Data: data, Meta: m})
}

func notFoundEnvelope(now time.Time) Envelope {
	// A 404 says nothing about which store or campaign was asked about. Its
	// source is the most cautious one.
	return Envelope{Data: map[string]string{"error": "not found"},
		Meta: Meta{APIVersion: APIVersion, Source: SourceFixture, CampaignIDs: []string{}, QueryID: "none", GeneratedAt: stamp(now)}}
}

func (s *Server) write(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

func stamp(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

// rank orders sources from most to least trustworthy; a response that mixes
// sources carries the least trustworthy one.
func rank(src string) int {
	switch src {
	case SourceLive:
		return 0
	case SourceReplay:
		return 1
	}
	return 2
}

// baseSource is the least trustworthy source over every store.
func (s *Server) baseSource(ctx context.Context) string {
	src := SourceLive
	if len(s.cfg.Stores) == 0 {
		src = SourceReplay
	}
	for _, st := range s.cfg.Stores {
		if x := st.Source(ctx, "", s.cfg.Now()); rank(x) > rank(src) {
			src = x
		}
	}
	return src
}

// meta builds the response meta from what the handler read.
func (q *request) meta() (Meta, error) {
	now := q.srv.cfg.Now()
	m := Meta{APIVersion: APIVersion, CampaignIDs: []string{}, QueryID: q.queryID, HiddenCount: q.hidden, GeneratedAt: stamp(now)}
	if m.QueryID == "" {
		m.QueryID = "none"
	}
	src := ""
	worse := func(x string) {
		if src == "" || rank(x) > rank(src) {
			src = x
		}
	}
	var replayOf []string
	for id, st := range q.campaigns {
		m.CampaignIDs = append(m.CampaignIDs, id)
		x := st.Source(q.ctx, id, now)
		worse(x)
		if x == SourceReplay {
			replayOf = append(replayOf, id+" recorded "+endedAt(q.ctx, st, id))
		}
	}
	sort.Strings(m.CampaignIDs)
	sort.Strings(replayOf)
	var stores []MetaFile
	for st := range q.stores {
		if len(q.campaigns) == 0 {
			worse(st.Source(q.ctx, "", now))
		}
		sha, err := st.SHA256()
		if err != nil {
			return m, err
		}
		stores = append(stores, MetaFile{Path: displayPath(q.srv.cfg.Root, st.Path), SHA256: sha})
	}
	sort.Slice(stores, func(i, j int) bool { return stores[i].Path < stores[j].Path })
	for _, f := range q.files {
		if q.fileSource != "" {
			worse(q.fileSource)
		} else {
			worse(SourceReplay)
		}
		replayOf = append(replayOf, f.Path+"@sha256:"+f.SHA256[:min(12, len(f.SHA256))])
	}
	if src == "" {
		src = q.srv.baseSource(q.ctx)
	}
	m.Source = src
	if src == SourceReplay || (src == SourceFixture && len(replayOf) > 0) {
		m.ReplayOf = strings.Join(replayOf, "; ")
	}
	switch {
	case len(stores) == 1 && len(q.files) == 0:
		m.StoreSHA256 = stores[0].SHA256
	case len(stores) == 0 && len(q.files) == 1:
		m.StoreSHA256 = q.files[0].SHA256
	default:
		all := append(append([]MetaFile{}, stores...), q.files...)
		lines := make([]string, len(all))
		for i, f := range all {
			lines[i] = f.SHA256 + "  " + f.Path + "\n"
		}
		sort.Strings(lines)
		h := sha256.Sum256([]byte(strings.Join(lines, "")))
		m.StoreSHA256 = hex.EncodeToString(h[:])
		if len(stores) > 1 || len(q.files) > 0 {
			m.Stores = stores
		}
	}
	m.Files = q.files
	return m, nil
}

func endedAt(ctx context.Context, st *Store, id string) string {
	var at string
	if err := st.DB.QueryRowContext(ctx, `SELECT ended_at FROM campaign_end WHERE campaign_id=?`, id).Scan(&at); err != nil {
		return "(not ended)"
	}
	return at
}

// displayPath is path relative to the repository root when it is below it.
func displayPath(root, path string) string {
	ar, err1 := filepath.Abs(root)
	ap, err2 := filepath.Abs(path)
	if err1 == nil && err2 == nil {
		if rel, err := filepath.Rel(ar, ap); err == nil && filepath.IsLocal(rel) {
			return filepath.ToSlash(rel)
		}
	}
	return filepath.ToSlash(path)
}

// storeOf finds the store holding a campaign. Stores given with -store are
// looked at again, since a running campaign may have started since.
func (s *Server) storeOf(ctx context.Context, campaign string) (*Store, error) {
	for _, st := range s.cfg.Stores {
		if st.Bundle == nil {
			if err := st.refresh(ctx); err != nil {
				return nil, err
			}
		}
		if st.Has(campaign) {
			return st, nil
		}
	}
	return nil, errNotFound
}

// labelOf is the bundle label of a campaign.
func labelOf(st *Store, id string) string {
	if st.Bundle == nil {
		return ""
	}
	return st.Bundle.Labels[id]
}
