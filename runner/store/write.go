package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/VivaanHooda/zanzilancer/adapters/profile/contract"
	"github.com/VivaanHooda/zanzilancer/core/ir"
)

// Store is an open result store with the executor's write operations. It is
// safe for concurrent use; writes are serialised.
type Store struct {
	db *sql.DB
	mu sync.Mutex
	// Now is the wall clock for created_at and ended_at.
	Now func() time.Time
}

// OpenStore opens the store at path (see Open).
func OpenStore(ctx context.Context, path string) (*Store, error) {
	db, err := Open(ctx, path)
	if err != nil {
		return nil, err
	}
	return &Store{db: db, Now: time.Now}, nil
}

// DB is the underlying database, for queries.
func (s *Store) DB() *sql.DB { return s.db }

// Close closes the store.
func (s *Store) Close() error { return s.db.Close() }

func (s *Store) now() string { return s.Now().UTC().Format(time.RFC3339Nano) }

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// tx runs f in a write transaction.
func (s *Store) tx(ctx context.Context, f func(*sql.Tx) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := f(tx); err != nil {
		return errors.Join(err, tx.Rollback())
	}
	return tx.Commit()
}

// AddCampaign writes the campaign row with the manifest verbatim. A non-empty
// rejected reason records a refused startup; nothing else may follow it.
func (s *Store) AddCampaign(ctx context.Context, m ir.Manifest, raw []byte, sha, rejected string) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO campaigns
		  (campaign_id, run_mode, manifest_json, manifest_sha, clean_room_sha, started_at, rejected_reason) VALUES (?,?,?,?,?,?,?)`,
			m.CampaignID, m.RunMode, string(raw), sha, m.CleanRoomSHA, m.StartedAt, sql.NullString{String: rejected, Valid: rejected != ""})
		if err != nil {
			return fmt.Errorf("store: campaign %s: %w", m.CampaignID, err)
		}
		return nil
	})
}

// AddEngineBuild writes an engine build once.
func (s *Store) AddEngineBuild(ctx context.Context, id string, e ir.EngineRef) error {
	null := func(v string) sql.NullString { return sql.NullString{String: v, Valid: v != ""} }
	return s.tx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO engine_builds
		  (engine_build_id, engine, version, source, mode, arch, emulated, backend, backend_version) VALUES (?,?,?,?,?,?,?,?,?)
		  ON CONFLICT DO NOTHING`, id, e.Name, e.Version, e.Source, e.Mode, null(e.Arch), b2i(e.Emulated != nil && *e.Emulated),
			null(e.Backend), null(e.BackendVersion))
		return err
	})
}

// AddConfig writes a config once. The same config id for another engine is an
// error: the id would no longer say which engine the axes belong to.
func (s *Store) AddConfig(ctx context.Context, id, engine string, c contract.Config) error {
	b, err := json.Marshal(c)
	if err != nil {
		return err
	}
	return s.tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO configs (config_id, engine, axes_json) VALUES (?,?,?) ON CONFLICT DO NOTHING`, id, engine, string(b)); err != nil {
			return err
		}
		var have string
		if err := tx.QueryRowContext(ctx, `SELECT engine FROM configs WHERE config_id=?`, id).Scan(&have); err != nil {
			return err
		}
		if have != engine {
			return fmt.Errorf("store: config %s belongs to engine %s, not %s", id, have, engine)
		}
		return nil
	})
}

// UnitDoc is a unit and the document to store. Operand and tuple order are part
// of a test case (a commuted rewrite differs in nothing else), so a unit is
// stored as written and never in canonical form.
type UnitDoc struct {
	Unit ir.Unit
	Raw  []byte // nil: encode Unit, which keeps every order
}

// AddUnits writes units of a campaign; units already present are kept.
func (s *Store) AddUnits(ctx context.Context, campaign string, us []UnitDoc) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		for _, doc := range us {
			u, b := doc.Unit, doc.Raw
			if b == nil {
				var buf bytes.Buffer
				enc := json.NewEncoder(&buf)
				enc.SetEscapeHTML(false)
				if err := enc.Encode(u); err != nil {
					return err
				}
				b = bytes.TrimSpace(buf.Bytes())
			}
			shape, err := ir.ShapeHash(u)
			if err != nil {
				return err
			}
			rels := 0
			for _, t := range u.Module.Types {
				rels += len(t.Relations)
			}
			// uint64 seeds above int64 do not fit the INTEGER column.
			if u.Seed > 1<<63-1 {
				return fmt.Errorf("store: unit %s: seed does not fit the store", u.UnitID)
			}
			// The clean-room trigger must abort, so only a repeated key is ignored.
			_, err = tx.ExecContext(ctx, `INSERT INTO units
			  (unit_id, campaign_id, seed, generator, admitted_stratified, derived_from_bug, shape_sha, n_tuples, n_relations, n_ops, unit_json, created_at)
			  VALUES (?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT (campaign_id, unit_id) DO NOTHING`,
				u.UnitID, campaign, int64(u.Seed), u.Provenance.Generator, b2i(u.AdmittedStratified), b2i(u.Provenance.DerivedFromBug), shape,
				len(u.Tuples), rels, len(u.Opseq), string(b), s.now())
			if err != nil {
				return fmt.Errorf("store: unit %s: %w", u.UnitID, err)
			}
		}
		return nil
	})
}

// AddObservations appends observations in one transaction.
func (s *Store) AddObservations(ctx context.Context, obs []ir.Observation) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		st, err := tx.PrepareContext(ctx, `INSERT INTO observations
		  (obs_id, campaign_id, unit_id, engine_build_id, config_id, query_source, query_index, batch_item_index, repeat_index,
		   op_cursor, revision_token, clock_ns, api, verdict, error_class, decision_json, latency_us) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`)
		if err != nil {
			return err
		}
		defer func() { _ = st.Close() }()
		for _, o := range obs {
			d, err := json.Marshal(o.Decision)
			if err != nil {
				return err
			}
			var class *string
			if o.Decision.Error != nil {
				class = &o.Decision.Error.Class
			}
			if _, err := st.ExecContext(ctx, o.ObsID, o.CampaignID, o.UnitID, o.EngineBuildID, o.ConfigID, o.QuerySource, o.QueryIndex,
				o.BatchItemIndex, o.RepeatIndex, o.OpCursor, o.RevisionToken, o.ClockNS, o.Decision.API, o.Decision.Verdict, class, string(d), o.LatencyUS); err != nil {
				return fmt.Errorf("store: observation %s: %w", o.ObsID, err)
			}
		}
		return nil
	})
}

// Observations returns the stored observations of some units of a campaign
// for one engine build, ordered by obs_id.
func (s *Store) Observations(ctx context.Context, campaign, build string, unitIDs []string) ([]ir.Observation, error) {
	if len(unitIDs) == 0 {
		return nil, nil
	}
	args := []any{campaign, build}
	for _, u := range unitIDs {
		args = append(args, u)
	}
	rows, err := s.db.QueryContext(ctx, `SELECT obs_id, campaign_id, unit_id, engine_build_id, config_id, query_source, query_index,
	  batch_item_index, repeat_index, op_cursor, revision_token, clock_ns, decision_json, latency_us FROM observations
	  WHERE campaign_id=? AND engine_build_id=? AND unit_id IN (?`+strings.Repeat(",?", len(unitIDs)-1)+`) ORDER BY obs_id`, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []ir.Observation
	for rows.Next() {
		var o ir.Observation
		var d string
		if err := rows.Scan(&o.ObsID, &o.CampaignID, &o.UnitID, &o.EngineBuildID, &o.ConfigID, &o.QuerySource, &o.QueryIndex,
			&o.BatchItemIndex, &o.RepeatIndex, &o.OpCursor, &o.RevisionToken, &o.ClockNS, &d, &o.LatencyUS); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(d), &o.Decision); err != nil {
			return nil, fmt.Errorf("store: observation %s: %w", o.ObsID, err)
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

// AddDiscrepancies appends discrepancies and returns how many were new. The
// same disc_id found again (a re-evaluation) is not an error.
func (s *Store) AddDiscrepancies(ctx context.Context, ds []ir.Discrepancy) (int, error) {
	added := 0
	err := s.tx(ctx, func(tx *sql.Tx) error {
		for _, d := range ds {
			at := s.now()
			if d.CreatedAt == "" {
				d.CreatedAt = at
			}
			b, err := json.Marshal(d)
			if err != nil {
				return err
			}
			r, err := tx.ExecContext(ctx, `INSERT INTO discrepancies
			  (disc_id, campaign_id, unit_id, family, invariant_id, direction, resolved_by, fault_class, signature_sha, run_mode, disc_json, created_at)
			  VALUES (?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT (disc_id) DO NOTHING`, d.DiscID, d.CampaignID, d.UnitID, d.Family, d.InvariantID,
				d.Direction, d.ResolvedBy, d.FaultClass, d.SignatureSHA, d.RunMode, string(b), d.CreatedAt)
			if err != nil {
				return fmt.Errorf("store: discrepancy %s: %w", d.DiscID, err)
			}
			n, err := r.RowsAffected()
			if err != nil {
				return err
			}
			added += int(n)
		}
		return nil
	})
	return added, err
}

// EndCampaign writes the final row of a campaign. summary is encoded as JSON.
func (s *Store) EndCampaign(ctx context.Context, campaign, status string, summary any) error {
	b, err := json.Marshal(summary)
	if err != nil {
		return err
	}
	return s.tx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO campaign_end (campaign_id, ended_at, status, summary_json) VALUES (?,?,?,?)`,
			campaign, s.now(), status, string(b))
		return err
	})
}

// Campaign is a stored campaign.
type Campaign struct {
	ID, RunMode string
	Manifest    []byte
	Rejected    string // reason, or ""
	Status      string // campaign_end.status, or "" if it has not ended
	Summary     []byte // campaign_end.summary_json
}

// Campaigns lists the campaigns of the store by id.
func (s *Store) Campaigns(ctx context.Context) ([]Campaign, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT c.campaign_id, c.run_mode, c.manifest_json, COALESCE(c.rejected_reason,''),
	  COALESCE(e.status,''), COALESCE(e.summary_json,'') FROM campaigns c LEFT JOIN campaign_end e USING (campaign_id) ORDER BY c.campaign_id`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Campaign
	for rows.Next() {
		var c Campaign
		var m, sum string
		if err := rows.Scan(&c.ID, &c.RunMode, &m, &c.Rejected, &c.Status, &sum); err != nil {
			return nil, err
		}
		c.Manifest, c.Summary = []byte(m), []byte(sum)
		out = append(out, c)
	}
	return out, rows.Err()
}

// Count is one line of a grouped count.
type Count struct {
	Key string
	N   int
}

// Counts are the exact row counts of one campaign.
type Counts struct {
	Units, Configs, Builds, Observations, Discrepancies int
	// Issued counts query issuances: a batch is one issuance with one
	// observation per item.
	Issued   int
	ByAPI    []Count
	ByAnswer []Count // verdict, "enumeration/tree", or engine error class
	ByFamily []Count
}

// CountsOf counts the rows of a campaign. Harness errors are one total, never
// per engine or per cause: limit-hit counts stay in the local store (D19).
func (s *Store) CountsOf(ctx context.Context, campaign string) (Counts, error) {
	var c Counts
	one := func(dst *int, q string) error { return s.db.QueryRowContext(ctx, q, campaign).Scan(dst) }
	group := func(dst *[]Count, q string) error {
		rows, err := s.db.QueryContext(ctx, q, campaign)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var k Count
			if err := rows.Scan(&k.Key, &k.N); err != nil {
				return err
			}
			*dst = append(*dst, k)
		}
		return rows.Err()
	}
	err := errors.Join(
		one(&c.Units, `SELECT count(*) FROM units WHERE campaign_id=?`),
		one(&c.Configs, `SELECT count(DISTINCT config_id) FROM observations WHERE campaign_id=?`),
		one(&c.Builds, `SELECT count(DISTINCT engine_build_id) FROM observations WHERE campaign_id=?`),
		one(&c.Observations, `SELECT count(*) FROM observations WHERE campaign_id=?`),
		one(&c.Issued, `SELECT count(*) FROM observations WHERE campaign_id=? AND COALESCE(batch_item_index,0)=0`),
		one(&c.Discrepancies, `SELECT count(*) FROM discrepancies WHERE campaign_id=?`),
		group(&c.ByAPI, `SELECT api, count(*) FROM observations WHERE campaign_id=? GROUP BY 1 ORDER BY 1`),
		group(&c.ByAnswer, `SELECT CASE WHEN verdict IS NOT NULL THEN verdict WHEN error_class='harness' THEN 'not an engine answer'
		   WHEN error_class IS NOT NULL THEN 'error:'||error_class ELSE 'enumeration/tree' END AS k, count(*)
		   FROM observations WHERE campaign_id=? GROUP BY k ORDER BY k`),
		group(&c.ByFamily, `SELECT family, count(*) FROM discrepancies WHERE campaign_id=? GROUP BY 1 ORDER BY 1`),
	)
	return c, err
}
