package toy

import (
	"bytes"
	"encoding/json"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/VivaanHooda/zanzilancer/core/ir"
)

// cacheTTL bounds the lifetime of a cached decision (injected clock).
const cacheTTL = 10 * time.Second

type cacheEntry struct {
	v       verdict
	expires time.Time
}

// decisionCache maps a subproblem key to its final verdict.
type decisionCache struct {
	entries      map[string]cacheEntry
	hits, misses int
}

func newDecisionCache() *decisionCache { return &decisionCache{entries: map[string]cacheEntry{}} }

func (q *request) cacheGet(n node, res *resolution) (verdict, bool) {
	if !q.eng.cfg.cache || len(res.cut) > 0 {
		return deny, false
	}
	c := q.eng.cache
	e, ok := c.entries[q.cacheKey(n)]
	if !ok || q.eng.clock.now.After(e.expires) {
		c.misses++
		return deny, false
	}
	c.hits++
	return e.v, true
}

func (q *request) cachePut(n node, res *resolution, v verdict) {
	if !q.eng.cfg.cache || len(res.cut) > 0 {
		return
	}
	q.eng.cache.entries[q.cacheKey(n)] = cacheEntry{v, q.eng.clock.now.Add(cacheTTL)}
}

// keyWriter builds injection-free keys: every field is length-prefixed.
type keyWriter struct{ b strings.Builder }

func (k *keyWriter) field(s string) {
	k.b.WriteString(strconv.Itoa(len(s)))
	k.b.WriteByte(':')
	k.b.WriteString(s)
}

// cacheKey is the decision-cache key of n under q: model, revision, object,
// relation, subject, context, contextual tuples.
func (q *request) cacheKey(n node) string {
	var k keyWriter
	k.field(q.m.id)
	if !q.fault.on(FaultCacheKeyOmitsRevision) {
		k.field(strconv.FormatInt(q.snap.rev, 10))
	}
	k.field(n.typ)
	k.field(n.id)
	k.field(n.rel)
	k.subject(q.subject, q.fault)
	if q.fault.on(FaultCacheKeyNarrowsContext) {
		// Only the parameters of n's own conditions are kept; conditions
		// reached through usersets and arrows are forgotten.
		k.field(q.contextKey(q.ownContext(n)))
	} else {
		k.field(q.requestContextKey())
	}
	k.field(q.contextualKey())
	return k.b.String()
}

func (k *keyWriter) subject(s ir.Subject, f faultSet) {
	k.field(s.Type)
	k.field(s.ID)
	k.field(strconv.FormatBool(s.Wildcard))
	if !f.on(FaultCacheKeySubjectRelation) {
		k.field(s.Relation)
	}
}

// requestContextKey is the (memoised) key of the whole request context.
func (q *request) requestContextKey() string {
	if q.ctxKey == nil {
		s := q.contextKey(q.ctx)
		q.ctxKey = &s
	}
	return *q.ctxKey
}

// ownContext restricts the request context to the parameters of the
// conditions in n's type restrictions.
func (q *request) ownContext(n node) ir.Context {
	out := ir.Context{}
	for _, a := range q.m.rels[n.key()].allowed {
		if a.Condition == "" {
			continue
		}
		for _, p := range q.m.conds[a.Condition].Params {
			if v, ok := q.ctx[p.Name]; ok {
				out[p.Name] = v
			}
		}
	}
	return out
}

// contextKey serialises a context.
func (q *request) contextKey(ctx ir.Context) string {
	switch {
	case q.fault.on(FaultCacheKeyOmitsContext):
		return ""
	case q.fault.on(FaultCacheKeyDelimiter):
		return delimitedContext(ctx)
	case q.bulk && q.fault.on(FaultCacheKeyListStructure):
		return flattenedContext(ctx)
	}
	return contextString(ctx)
}

func sortedKeys(ctx ir.Context) []string {
	keys := make([]string, 0, len(ctx))
	for k := range ctx {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// contextString is the correct, injection-free context serialisation.
func contextString(ctx ir.Context) string {
	var k keyWriter
	for _, name := range sortedKeys(ctx) {
		k.field(name)
		k.field(compactJSON(ctx[name]))
	}
	return k.b.String()
}

// compactJSON normalises whitespace.
func compactJSON(raw json.RawMessage) string {
	var b bytes.Buffer
	if json.Compact(&b, raw) != nil {
		return string(raw)
	}
	return b.String()
}

// delimitedContext joins 'key:'value pairs with commas and writes strings
// unescaped, so a value can imitate the delimiter.
func delimitedContext(ctx ir.Context) string {
	var b strings.Builder
	for i, name := range sortedKeys(ctx) {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString("'" + name + ":'")
		var s string
		if json.Unmarshal(ctx[name], &s) == nil {
			b.WriteString(s)
		} else {
			b.WriteString(compactJSON(ctx[name]))
		}
	}
	return b.String()
}

// flattenedContext hashes names and list elements as one flat sequence, so
// list boundaries are lost.
func flattenedContext(ctx ir.Context) string {
	var k keyWriter
	for _, name := range sortedKeys(ctx) {
		k.field(strconv.Quote(name))
		var list []json.RawMessage
		if json.Unmarshal(ctx[name], &list) == nil {
			for _, x := range list {
				k.field(compactJSON(x))
			}
		} else {
			k.field(compactJSON(ctx[name]))
		}
	}
	return k.b.String()
}

// contextualKey serialises the request's contextual tuples, order included.
func (q *request) contextualKey() string {
	if q.extraKey == nil {
		s := contextualString(q.extra, !q.fault.on(FaultCacheKeyCtxTupleCond))
		q.extraKey = &s
	}
	return *q.extraKey
}

func contextualString(ts []ir.Tuple, withCondition bool) string {
	var k keyWriter
	for _, t := range ts {
		for _, s := range []string{t.Object.Type, t.Object.ID, t.Relation, ir.SubjectString(t.Subject)} {
			k.field(s)
		}
		if withCondition && t.Condition != nil {
			k.field(t.Condition.Name)
			k.field(contextString(t.Condition.Context))
		} else {
			k.field("")
			k.field("")
		}
	}
	return k.b.String()
}
