package toy

// FaultID names one switchable seeded fault. The config key is "fault.<id>".
type FaultID string

// The seeded faults. bench/seeded_faults/catalogue.json documents each one
// (mechanism, advisory, site, expected families); a test keeps the two in sync.
const (
	// Decision cache (cache.go).
	FaultCacheKeyOmitsContext    FaultID = "cache_key_omits_context"
	FaultCacheKeyNarrowsContext  FaultID = "cache_key_narrows_context"
	FaultCacheKeyDelimiter       FaultID = "cache_key_delimiter_collision"
	FaultCachePartialCycle       FaultID = "cache_partial_cycle_result"
	FaultCacheKeyCtxTupleCond    FaultID = "cache_key_omits_contextual_condition"
	FaultCacheKeyListStructure   FaultID = "cache_key_list_structure_lost"
	FaultCacheKeyOmitsRevision   FaultID = "cache_key_omits_revision"
	FaultCacheKeySubjectRelation FaultID = "cache_key_drops_subject_relation"

	// Read layer and store (reader.go, store.go).
	FaultCtxTupleRestriction   FaultID = "contextual_restriction_ignored"
	FaultUncondWildcard        FaultID = "unconditioned_wildcard_honoured"
	FaultCaseInsensitiveID     FaultID = "case_insensitive_subject_id"
	FaultWildcardUsersetQuery  FaultID = "wildcard_matches_userset_subject"
	FaultReverseIndexTombstone FaultID = "reverse_index_ignores_delete"

	// Request resolution and strategy A (resolve.go, topdown.go).
	FaultSubtractCycleEmpty  FaultID = "subtract_cycle_is_empty"
	FaultSubtractDepthEmpty  FaultID = "subtract_depth_error_is_empty"
	FaultCaveatedArrowBranch FaultID = "caveated_arrow_branch_lost"

	// Strategy B and the planner (fixpoint.go, planner.go).
	FaultInlineExclusion    FaultID = "strategy_b_inlines_exclusion_base"
	FaultFixpointSinglePass FaultID = "strategy_b_single_pass"
	FaultPlannerShapeKey    FaultID = "planner_shape_key_omits_type"

	// Batch (batch.go).
	FaultBatchDropsContext  FaultID = "batch_drops_item_context"
	FaultBatchListCollision FaultID = "batch_dedupe_list_collision"
	FaultBatchMisaligned    FaultID = "batch_dedupe_misaligned_fanout"

	// Enumeration (listobjects.go, listsubjects.go).
	FaultLOFirstEntrypoint FaultID = "list_objects_first_entrypoint_only"
	FaultLOIntersection    FaultID = "list_objects_intersection_unverified"
	FaultLOStreamFailOpen  FaultID = "list_objects_stream_fail_open"
	FaultLOPageBoundary    FaultID = "list_objects_page_boundary_drop"
	FaultLSExclusionLost   FaultID = "list_subjects_wildcard_exclusion_lost"
	FaultLSVisitedKey      FaultID = "list_subjects_visited_key_omits_object"

	// Revisions (instance.go).
	FaultTokenIgnored      FaultID = "revision_token_ignored"
	FaultSnapshotReadsHead FaultID = "exact_snapshot_reads_head"
)

var allFaults = []FaultID{
	FaultCacheKeyOmitsContext, FaultCacheKeyNarrowsContext, FaultCacheKeyDelimiter,
	FaultCachePartialCycle, FaultCacheKeyCtxTupleCond, FaultCacheKeyListStructure,
	FaultCacheKeyOmitsRevision, FaultCacheKeySubjectRelation,
	FaultCtxTupleRestriction, FaultUncondWildcard, FaultCaseInsensitiveID,
	FaultWildcardUsersetQuery, FaultReverseIndexTombstone,
	FaultSubtractCycleEmpty, FaultSubtractDepthEmpty, FaultCaveatedArrowBranch,
	FaultInlineExclusion, FaultFixpointSinglePass, FaultPlannerShapeKey,
	FaultBatchDropsContext, FaultBatchListCollision, FaultBatchMisaligned,
	FaultLOFirstEntrypoint, FaultLOIntersection, FaultLOStreamFailOpen,
	FaultLOPageBoundary, FaultLSExclusionLost, FaultLSVisitedKey,
	FaultTokenIgnored, FaultSnapshotReadsHead,
}

// Faults returns every fault id, in catalogue order.
func Faults() []FaultID { return append([]FaultID(nil), allFaults...) }

// faultSet is the set of enabled faults. The zero value is the correct engine.
type faultSet map[FaultID]bool

func (f faultSet) on(id FaultID) bool { return f[id] }
