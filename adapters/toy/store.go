package toy

import (
	"strings"
	"time"

	"github.com/VivaanHooda/zanzilancer/core/ir"
)

// entry is one tuple version: live at revisions [created, deleted).
type entry struct {
	tuple   ir.Tuple
	created int64
	deleted int64 // 0 = still live
}

func (e *entry) liveAt(rev int64) bool {
	return e.created <= rev && (e.deleted == 0 || rev < e.deleted)
}

// objectRel is the forward index key.
type objectRel struct{ typ, id, rel string }

// store is the revisioned (MVCC) tuple store. Nothing is ever removed;
// deletes set entry.deleted. Both indexes keep write order.
type store struct {
	head    int64
	forward map[objectRel][]*entry
	reverse map[ir.Subject][]*entry
	// byTarget indexes entries by the subject's object (relation dropped),
	// which is what arrows traverse.
	byTarget map[ir.ObjectRef][]*entry
	// commits[i] is the commit time of revision i+1.
	commits []time.Time
}

func newStore() *store {
	return &store{forward: map[objectRel][]*entry{}, reverse: map[ir.Subject][]*entry{}, byTarget: map[ir.ObjectRef][]*entry{}}
}

func (s *store) commit(now time.Time) int64 {
	s.head++
	s.commits = append(s.commits, now)
	return s.head
}

// live finds the stored tuple with t's key (object, relation, subject). The
// condition is not part of the key.
func (s *store) live(t ir.Tuple) *entry {
	for _, e := range s.forward[objectRel{t.Object.Type, t.Object.ID, t.Relation}] {
		if e.deleted == 0 && e.tuple.Subject == t.Subject {
			return e
		}
	}
	return nil
}

// write commits ts in one revision. A tuple with a stored key replaces it.
func (s *store) write(ts []ir.Tuple, now time.Time) int64 {
	rev := s.commit(now)
	for _, t := range ts {
		if old := s.live(t); old != nil {
			old.deleted = rev
		}
		e := &entry{tuple: t, created: rev}
		k := objectRel{t.Object.Type, t.Object.ID, t.Relation}
		s.forward[k] = append(s.forward[k], e)
		s.reverse[t.Subject] = append(s.reverse[t.Subject], e)
		if !t.Subject.Wildcard {
			o := ir.ObjectRef{Type: t.Subject.Type, ID: t.Subject.ID}
			s.byTarget[o] = append(s.byTarget[o], e)
		}
	}
	return rev
}

// remove deletes the tuples with the given keys in one revision.
func (s *store) remove(ts []ir.Tuple, now time.Time) int64 {
	rev := s.commit(now)
	for _, t := range ts {
		if old := s.live(t); old != nil {
			old.deleted = rev
		}
	}
	return rev
}

// replicaRevision is the newest revision a read replica that lags the primary
// by replicaLag has applied at time now.
func (s *store) replicaRevision(now time.Time) int64 {
	rev := int64(0)
	for i, at := range s.commits {
		if !at.Add(replicaLag).After(now) {
			rev = int64(i) + 1
		}
	}
	return rev
}

// replicaLag models the replication delay of a follower read.
const replicaLag = time.Second

// snapshot is a read view at one revision.
type snapshot struct {
	st    *store
	rev   int64
	fault faultSet
}

// tuplesOf returns the tuples o#rel.
func (v snapshot) tuplesOf(typ, id, rel string) []ir.Tuple {
	var out []ir.Tuple
	for _, e := range v.st.forward[objectRel{typ, id, rel}] {
		if e.liveAt(v.rev) {
			out = append(out, e.tuple)
		}
	}
	return out
}

// tuplesFor returns the tuples o#rel@s (point lookup).
func (v snapshot) tuplesFor(typ, id, rel string, s ir.Subject) []ir.Tuple {
	var out []ir.Tuple
	for _, t := range v.tuplesOf(typ, id, rel) {
		same := t.Subject == s
		if v.fault.on(FaultCaseInsensitiveID) {
			// The id column of the point-lookup index has a
			// case-insensitive collation.
			same = t.Subject.Type == s.Type && t.Subject.Relation == s.Relation &&
				t.Subject.Wildcard == s.Wildcard && strings.EqualFold(t.Subject.ID, s.ID)
		}
		if same {
			out = append(out, t)
		}
	}
	return out
}

// bySubject returns the tuples whose subject is exactly s (reverse index).
func (v snapshot) bySubject(s ir.Subject) []ir.Tuple { return v.reverseLive(v.st.reverse[s]) }

// byTarget returns the tuples whose subject is an object o or a userset on o.
func (v snapshot) byTarget(o ir.ObjectRef) []ir.Tuple { return v.reverseLive(v.st.byTarget[o]) }

func (v snapshot) reverseLive(es []*entry) []ir.Tuple {
	var out []ir.Tuple
	for _, e := range es {
		live := e.liveAt(v.rev)
		if v.fault.on(FaultReverseIndexTombstone) {
			// Deletes are not propagated to the reverse index.
			live = e.created <= v.rev
		}
		if live {
			out = append(out, e.tuple)
		}
	}
	return out
}

// subjectsOfType returns every live tuple's subject of the type, in no
// particular order.
func (v snapshot) subjectsOfType(typ string) []ir.Subject {
	var out []ir.Subject
	for s, es := range v.st.reverse {
		if s.Type != typ {
			continue
		}
		for _, e := range es {
			if e.liveAt(v.rev) {
				out = append(out, s)
				break
			}
		}
	}
	return out
}
