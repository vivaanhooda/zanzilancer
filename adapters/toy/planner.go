package toy

// Strategy names (axis planner.strategy).
const (
	strategyAuto = "auto"
	strategyA    = "A"
	strategyB    = "B"
)

// planKey is the shape under which the planner learns.
type planKey struct {
	model string
	key   relKey
}

// shapeStats is what the planner has learnt about one shape: whether the
// direct-lookup fast path applies, and the running cost of both strategies.
type shapeStats struct {
	directOnly bool
	calls      int
	runs       [2]int
	cost       [2]int
}

// planner picks a strategy per request. Like OpenFGA's, it is adaptive: it
// tries both strategies first, then prefers the cheaper one and explores the
// other every exploreEvery-th call. It is deterministic, so a unit replays
// exactly; repeating a query defeats it.
type planner struct {
	stats map[planKey]*shapeStats
}

const exploreEvery = 5

func newPlanner() *planner { return &planner{stats: map[planKey]*shapeStats{}} }

func (p *planner) shape(q *request, n node) *shapeStats {
	k := planKey{q.m.id, n.key()}
	if q.fault.on(FaultPlannerShapeKey) {
		k.key.typ = "" // shapes of equally named relations are shared
	}
	st := p.stats[k]
	if st == nil {
		st = &shapeStats{directOnly: q.m.rels[n.key()].directOnly()}
		p.stats[k] = st
	}
	return st
}

// next returns the index of the strategy to run (0 = A, 1 = B).
func (s *shapeStats) next() int {
	s.calls++
	for i := range s.runs {
		if s.runs[i] == 0 {
			return i
		}
	}
	best := 0
	if s.cost[1]*s.runs[0] < s.cost[0]*s.runs[1] {
		best = 1
	}
	if s.calls%exploreEvery == 0 {
		return 1 - best
	}
	return best
}

func (s *shapeStats) record(i, cost int) {
	s.runs[i]++
	s.cost[i] += cost
}

// decide answers ⟦n⟧(subject): it resolves, plans and evaluates.
func (q *request) decide(n node) (verdict, error) {
	res, err := q.resolve(n)
	if err != nil {
		return deny, err
	}
	run := [2]func(*request, *resolution) (verdict, int){evalTopDown, evalFixpoint}
	switch q.eng.cfg.strategy {
	case strategyA:
		v, _ := run[0](q, res)
		return v, nil
	case strategyB:
		v, _ := run[1](q, res)
		return v, nil
	}
	st := q.eng.planner.shape(q, n)
	if st.directOnly {
		return q.direct(q.m.rels[n.key()], n.id), nil
	}
	i := st.next()
	v, cost := run[i](q, res)
	st.record(i, cost)
	return v, nil
}
