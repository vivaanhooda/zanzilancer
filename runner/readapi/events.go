package readapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"time"
)

// sseEvent is one server-sent event before pacing.
type sseEvent struct {
	ms   int64
	kind string // metric | discrepancy | coverage | end
	data any
}

// streamMetrics are the metrics a metric event carries.
var streamMetrics = []string{"units", "decisions", "discrepancies", "distinct_signatures"}

// events streams a campaign as server-sent events: a recorded campaign is
// replayed at the server's replay speed (or ?speed=), a running one is
// polled once a second. Each event's data is an Envelope.
func (s *Server) events(w http.ResponseWriter, r *http.Request) {
	q := s.newRequest(r)
	id := r.PathValue("id")
	st, err := s.storeOf(q.ctx, id)
	if err != nil {
		s.write(w, http.StatusNotFound, notFoundEnvelope(s.cfg.Now()))
		return
	}
	speed := s.cfg.ReplaySpeed
	if v := r.URL.Query().Get("speed"); v != "" {
		if f, err := strconv.ParseFloat(v, 64); err == nil && f > 0 {
			speed = f
		}
	}
	fl, ok := w.(http.Flusher)
	if !ok {
		s.write(w, http.StatusInternalServerError, Envelope{Data: map[string]string{"error": "streaming unsupported"}})
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	send := func(e sseEvent, queryID string, hidden int) error {
		eq := s.newRequest(r)
		eq.useCampaign(st, id)
		eq.queryID = queryID
		if e.kind == "discrepancy" || e.kind == "metric" || e.kind == "end" {
			eq.addHidden(hidden)
		}
		m, err := eq.meta()
		if err != nil {
			return err
		}
		b, err := json.Marshal(Envelope{Data: e.data, Meta: m})
		if err != nil {
			return err
		}
		if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", e.kind, b); err != nil {
			return err
		}
		fl.Flush()
		return nil
	}
	if st.Source(q.ctx, id, s.cfg.Now()) == SourceLive {
		_ = s.live(q.ctx, st, id, send)
		return
	}
	evs, hidden, err := s.recorded(q.ctx, st, id)
	if err != nil {
		_ = send(sseEvent{kind: "end", data: map[string]string{"error": err.Error()}}, "none", 0)
		return
	}
	prev := int64(0)
	for _, e := range evs {
		if d := e.ms - prev; d > 0 {
			if err := s.cfg.Sleep(q.ctx, time.Duration(float64(d)/speed*float64(time.Millisecond))); err != nil {
				return
			}
			prev = e.ms
		}
		if err := send(e, "events.replay.v1", hidden); err != nil {
			return
		}
	}
}

func init() {
	queries["events.replay.v1"] = `the timeseries of ` + "`ts.<metric>.v1`" + ` at 1000 ms buckets as metric events, every visible discrepancy
at its created_at as a discrepancy event, then end; paced at the replay speed`
	queries["events.live.v1"] = `polled once a second: current counts (ts.<metric>.v1 totals) and visible discrepancies created since the last poll`
}

// recorded is the event timeline of a recorded campaign.
func (s *Server) recorded(ctx context.Context, st *Store, id string) ([]sseEvent, int, error) {
	start, ok, err := t0(ctx, st, id)
	if err != nil {
		return nil, 0, err
	}
	_, hidden, err := discCounts(ctx, st, id)
	if err != nil {
		return nil, 0, err
	}
	var evs []sseEvent
	if ok {
		series := map[string][][2]float64{}
		n := 0
		for _, m := range streamMetrics {
			ev, err := tsEvents(ctx, st, id, m, start)
			if err != nil {
				return nil, 0, err
			}
			series[m] = bucketed(ev, 1000, true)
			n = max(n, len(series[m]))
		}
		for i := range n {
			vals := map[string]float64{}
			for _, m := range streamMetrics {
				p := series[m]
				switch {
				case i < len(p):
					vals[m] = p[i][1]
				case len(p) > 0:
					vals[m] = p[len(p)-1][1]
				default:
					vals[m] = 0
				}
			}
			at := int64(i+1) * 1000
			evs = append(evs, sseEvent{ms: at, kind: "metric", data: map[string]any{"at_ms": at, "values": vals}})
		}
		rows, err := st.DB.QueryContext(ctx, `SELECT `+msSince("d.created_at")+`, `+discCols+` FROM discrepancies d
		  JOIN triage_current tc ON tc.disc_id = d.disc_id WHERE d.campaign_id=? AND tc.public_ok=1 ORDER BY d.created_at, d.disc_id`, start, id)
		if err != nil {
			return nil, 0, err
		}
		for rows.Next() {
			var ms int64
			var d DiscItem
			d, err = scanDisc(prefixScan{rows, &ms})
			if err != nil {
				_ = rows.Close()
				return nil, 0, err
			}
			evs = append(evs, sseEvent{ms: max(ms, 0), kind: "discrepancy", data: map[string]any{"at_ms": max(ms, 0), "discrepancy": d}})
		}
		_ = rows.Close()
	}
	sort.SliceStable(evs, func(i, j int) bool { return evs[i].ms < evs[j].ms })
	last := int64(0)
	if len(evs) > 0 {
		last = evs[len(evs)-1].ms
	}
	evs = append(evs, sseEvent{ms: last, kind: "end", data: map[string]any{"at_ms": last, "replay": true}})
	return evs, hidden, nil
}

// prefixScan scans one leading column, then the rest.
type prefixScan struct {
	rows interface{ Scan(...any) error }
	head any
}

func (p prefixScan) Scan(dst ...any) error { return p.rows.Scan(append([]any{p.head}, dst...)...) }

// live polls a running campaign until it ends or the client goes away.
func (s *Server) live(ctx context.Context, st *Store, id string, send func(sseEvent, string, int) error) error {
	seen := ""
	for {
		start, ok, err := t0(ctx, st, id)
		if err != nil {
			return err
		}
		_, hidden, err := discCounts(ctx, st, id)
		if err != nil {
			return err
		}
		at := int64(0)
		if ok {
			if t, err := time.Parse(time.RFC3339Nano, start); err == nil {
				at = s.cfg.Now().Sub(t).Milliseconds()
			}
			vals := map[string]float64{}
			for _, m := range streamMetrics {
				ev, err := tsEvents(ctx, st, id, m, start)
				if err != nil {
					return err
				}
				sum := 0.0
				for _, e := range ev {
					sum += e.n
				}
				vals[m] = sum
			}
			if err := send(sseEvent{kind: "metric", data: map[string]any{"at_ms": at, "values": vals}}, "events.live.v1", hidden); err != nil {
				return err
			}
			rows, err := st.DB.QueryContext(ctx, `SELECT `+discCols+` FROM discrepancies d JOIN triage_current tc ON tc.disc_id = d.disc_id
			  WHERE d.campaign_id=? AND tc.public_ok=1 AND d.created_at || d.disc_id > ? ORDER BY d.created_at, d.disc_id`, id, seen)
			if err != nil {
				return err
			}
			var batch []DiscItem
			for rows.Next() {
				d, err := scanDisc(rows)
				if err != nil {
					_ = rows.Close()
					return err
				}
				batch = append(batch, d)
			}
			_ = rows.Close()
			for _, d := range batch {
				seen = d.CreatedAt + d.DiscID
				if err := send(sseEvent{kind: "discrepancy", data: map[string]any{"at_ms": at, "discrepancy": d}}, "events.live.v1", hidden); err != nil {
					return err
				}
			}
		}
		var ended int
		if err := st.DB.QueryRowContext(ctx, `SELECT count(*) FROM campaign_end WHERE campaign_id=?`, id).Scan(&ended); err != nil {
			return err
		}
		if ended > 0 {
			return send(sseEvent{kind: "end", data: map[string]any{"at_ms": at, "replay": false}}, "events.live.v1", hidden)
		}
		if err := s.cfg.Sleep(ctx, time.Second); err != nil {
			return err
		}
	}
}
