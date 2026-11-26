package toy

import (
	"encoding/json"
	"strconv"
	"strings"

	"github.com/VivaanHooda/zanzilancer/core/ir"
)

// batchItemQuery merges a batch-level query with one item: the item's context
// wins per key, contextual tuples are concatenated.
func batchItemQuery(batch, item ir.Query, f faultSet) ir.Query {
	merged := item
	merged.Context = ir.Context{}
	for k, v := range batch.Context {
		merged.Context[k] = v
	}
	if !f.on(FaultBatchDropsContext) {
		for k, v := range item.Context {
			merged.Context[k] = v
		}
	}
	merged.ContextualTuples = append(append([]ir.Tuple{}, batch.ContextualTuples...), item.ContextualTuples...)
	return merged
}

// batchCheck answers every item, in item order. With batch.dedupe, equal
// items are evaluated once and the result is fanned out.
func (e *engine) batchCheck(batch ir.Query, rev int64) []ir.Decision {
	items := make([]ir.Query, len(batch.Items))
	for i, it := range batch.Items {
		items[i] = batchItemQuery(batch, it, e.fault)
	}
	answer := func(it ir.Query) ir.Decision { return e.check(it, rev, "batch_check_item", true) }
	out := make([]ir.Decision, len(items))
	if !e.cfg.dedupe {
		for i, it := range items {
			out[i] = answer(it)
		}
		return out
	}
	// unique[u] is the u-th distinct item; slot[i] is the unique result item i
	// gets. results is sized for the worst case; unused slots read as DENY.
	results := make([]ir.Decision, len(items))
	for i := range results {
		results[i] = pointDecision("batch_check_item", deny)
	}
	slot := make([]int, len(items))
	first := map[string]int{}
	unique := 0
	for i, it := range items {
		k := batchKey(it, e.fault)
		if u, dup := first[k]; dup {
			slot[i] = u
			continue
		}
		results[unique] = answer(it)
		slot[i] = unique
		if e.fault.on(FaultBatchMisaligned) {
			// Later duplicates are pointed at the first occurrence's
			// position in the request instead of its result slot.
			first[k] = i
		} else {
			first[k] = unique
		}
		unique++
	}
	for i := range items {
		out[i] = results[slot[i]]
	}
	return out
}

// batchKey identifies equal items.
func batchKey(it ir.Query, f faultSet) string {
	var k keyWriter
	if it.Object != nil {
		k.field(it.Object.Type)
		k.field(it.Object.ID)
	}
	k.field(it.Relation)
	if it.Subject != nil {
		k.subject(*it.Subject, nil)
	}
	if f.on(FaultBatchListCollision) {
		k.field(bracketedContext(it.Context))
	} else {
		k.field(contextString(it.Context))
	}
	k.field(contextualString(it.ContextualTuples, true))
	return k.b.String()
}

// bracketedContext renders lists as [a,b] with unquoted elements, so one
// element that contains a comma looks like two.
func bracketedContext(ctx ir.Context) string {
	var k keyWriter
	for _, name := range sortedKeys(ctx) {
		k.field(name)
		var list []json.RawMessage
		if json.Unmarshal(ctx[name], &list) != nil {
			k.field(compactJSON(ctx[name]))
			continue
		}
		parts := make([]string, len(list))
		for i, x := range list {
			parts[i] = compactJSON(x)
			if s, err := strconv.Unquote(parts[i]); err == nil {
				parts[i] = s
			}
		}
		k.field("[" + strings.Join(parts, ",") + "]")
	}
	return k.b.String()
}
