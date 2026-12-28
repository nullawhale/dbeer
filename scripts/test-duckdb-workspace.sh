#!/usr/bin/env bash
# Focused, non-window Swift workspace checks on disposable native files.
set -euo pipefail

repo_root="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$repo_root"
umask 077
mkdir -p build
work="$(mktemp -d "$repo_root/build/duckdb-workspace.XXXXXX")"
trap 'rm -rf -- "$work"' EXIT
./scripts/duckdb-go.sh build -o "$work/seed" ./internal/duckdb/testdata/workspace
fixtures="$work/fixtures"
"$work/seed" "$fixtures"

export DBEER_TEST_HELPER="$repo_root/build/DBeer.app/Contents/Helpers/dbeer-core"
export DBEER_TEST_DUCKDB_ANNOTATIONS="$fixtures/annotations.duckdb"
export DBEER_TEST_DUCKDB_PAGED_CATALOG_FILE="$fixtures/paged_catalog.duckdb"
export DBEER_TEST_DUCKDB_DEFINED_ROWS="$fixtures/defined_rows.duckdb"
export DBEER_TEST_DUCKDB_SYNC_SOURCE="$fixtures/sync_source.duckdb"
export DBEER_TEST_DUCKDB_SYNC_TARGET="$fixtures/sync_target.duckdb"
export DBEER_TEST_DUCKDB_APPEND_FILE="$fixtures/append.duckdb"
export DBEER_TEST_DUCKDB_PARQUET_IMPORT="$fixtures/import.parquet"
export DBEER_REQUIRE_DUCKDB_ATOMIC_MIGRATION=1 DBEER_TEST_DUCKDB_WRITE_PATH="$fixtures/writes.duckdb"
export DBEER_REQUIRE_DUCKDB_STRUCTURE_CREATE=1 DBEER_REQUIRE_DUCKDB_RECONSTRUCTION=1
export DBEER_REQUIRE_DUCKDB_COLUMN_APPEND=1 DBEER_REQUIRE_DUCKDB_PAYLOAD_WIDEN=1
export DBEER_TEST_DUCKDB_MULTIPLE_KEYS="$fixtures/multiple_keys.duckdb"
export DBEER_TEST_DUCKDB_ER_JOIN_PATH="$fixtures/JOIN FIXTURE.duckdb"
export DBEER_TEST_DUCKDB_EXACT_BROWSE="$fixtures/exact_browse.duckdb"
export DBEER_TEST_DUCKDB_ENUM_FILE="$fixtures/enum_values.duckdb"
export DBEER_TEST_DUCKDB_RECONSTRUCTION_VIEWS="$fixtures/reconstruction_views.duckdb"
export DBEER_TEST_DUCKDB_COMPOSITE_GRID_FILE="$fixtures/composite.duckdb"
export DBEER_REQUIRE_DUCKDB_ART_INDEX=1 DBEER_TEST_DUCKDB_ART_INDEX_FILE="$fixtures/duplicates.duckdb"
export DBEER_TEST_DUCKDB_UNIQUE_ART_INDEX_FILE="$fixtures/distinct_values.duckdb"
export DBEER_TEST_DUCKDB_TABLE_ACTIONS_FILE="$fixtures/table_actions.duckdb"
export DBEER_TEST_DUCKDB_TYPED_ART_FILE="$fixtures/ordered_art.duckdb"
export DBEER_REQUIRE_DUCKDB_TUNING_INSPECT=1 DBEER_TEST_DUCKDB_TUNING_FILE="$fixtures/tuning.duckdb"
export DBEER_TEST_DUCKDB_PROFILE_REPRESENTATIONS_FILE="$fixtures/profile_repr.duckdb"
export DBEER_TEST_DUCKDB_TUNING_TRIAL_FILE="$fixtures/tuning_trial.duckdb"
export DBEER_TEST_DUCKDB_TYPED_TUNING_FILE="$fixtures/tuning.duckdb"
export DBEER_TEST_DUCKDB_SCHEMA_ART_SOURCE="$fixtures/indexes.duckdb"
export DBEER_TEST_DUCKDB_SCHEMA_PLAN_SOURCE="$fixtures/plan_source.duckdb"
export DBEER_TEST_DUCKDB_SCHEMA_PLAN_TARGET="$fixtures/plan_target.duckdb"
export DBEER_TEST_DUCKDB_LOGICAL_FK="$fixtures/logical.duckdb"
export DBEER_TEST_DUCKDB_LOGICAL_EXTENDED="$fixtures/logical_extended.duckdb"
export DBEER_TEST_DUCKDB_SCALAR_SEARCH_FILE="$fixtures/search.duckdb"
export DBEER_TEST_DUCKDB_RELATIONS_READ="$fixtures/relations_read.duckdb"
export DBEER_TEST_DUCKDB_PREDICATES_FILE="$fixtures/predicates.duckdb"
export DBEER_TEST_DUCKDB_LINK_SOURCE="$fixtures/link_source.duckdb"
export DBEER_TEST_DUCKDB_LINK_TARGET="$fixtures/link_target.duckdb"
export DBEER_REQUIRE_DUCKDB_TYPED_PARAMETERS=1
export DBEER_REQUIRE_DUCKDB_RAW_EXPLAIN=1 DBEER_TEST_DUCKDB_RAW_EXPLAIN_FILE="$fixtures/raw_explain.duckdb"
export DBEER_REQUIRE_DUCKDB_WORKING_COPY_EXPLAIN=1 DBEER_TEST_DUCKDB_WORKING_COPY_FILE="$fixtures/working_copy.duckdb"

./scripts/test.sh \
    --filter '^DBeerTests\.DataComparison(Protocol|Model)Tests/' \
    --filter 'DuckDBDataComparisonTests/pairedWireRequiresNegotiatedReadOnlyScope' \
    --filter 'DuckDBScalarDataComparisonTests/sharedWireRequiresCompleteOrderedKeysAndAnOptedInOwner' \
    --filter '^DBeerTests\.DuckDBDataSyncTests/' \
    --filter 'DuckDBFreshSampleTests/profileRepresentationKeysAreExactAndSampleOnly' \
    --filter 'DuckDBFreshSampleTests/signedWorkspaceKeepsExactFrequencyKeysWithoutNumericConversion' \
    --filter 'DuckDBStorageInfoTests/sharedScopeKeepsNativeSegmentFieldsAndRequiresAnOrdinaryOwner' \
    --filter '^DBeerTests\.DuckDBCheckpointTests/' \
    --filter '^DBeerTests\.DuckDBParquetImportTests/' \
    --filter '^DBeerTests\.DuckDBTableActionsTests/' \
    --filter '^DBeerTests\.DuckDBSequenceCreateTests/' \
    --filter '^DBeerTests\.DuckDBEnumCreateTests/' \
    --filter '^DBeerTests\.DuckDBTypedARTIndexTests/' \
    --filter '^DBeerTests\.DuckDBTuningInspectTests/' \
    --filter 'DuckDBTransferTargetTests/signedModelAppendsOnlyToTheReviewedDestination' \
    --filter '^DBeerTests\.DuckDBTransferScalarTests/' \
    --filter '^DBeerTests\.DuckDBTransferFilePairTests/' \
    --filter '^DBeerTests\.DuckDBLocalMonitorTests/' \
    --filter '^DBeerTests\.DuckDBOperationSupportTests/' \
    --filter '^DBeerTests\.DuckDBRelationReadTests/' \
    --filter '^DBeerTests\.DuckDBSearchPredicateTests/' \
    --filter '^DBeerTests\.DuckDBLogicalLinkTests/' \
    --filter '^DBeerTests\.DuckDBTypedParameterTests/' \
    --filter '^DBeerTests\.DuckDBNativeEnumTests/' \
    --filter 'DuckDBRawExplainFormatsTests/normalQueryActionsKeepRawPlansOnTheReadOnlyOwner' \
    --filter '^DBeerTests\.DuckDBWorkingCopyExplainTests/' \
    --filter '^DBeerTests\.DuckDBJoinCompletionTests/' \
    --filter '^DBeerTests\.DuckDBERJoinTests/' \
    --filter '^DBeerTests\.DuckDBExactBrowseTests/' \
    --filter '^DBeerTests\.DuckDBReadOnlySchemaWatchTests/' \
    --filter '^DBeerTests\.DuckDB(ColumnDefinition|ReviewedTableRow|ReviewedScalarRow|ARTIndex|AtomicCreateMigration|StructureCreate|CreateConstraint|TypedCreateKeys|StructureDraft|StructureInspection|ColumnAppend|PayloadWiden|Reconstruction|ReconstructionMetadata|ReconstructionBackfill)Tests/' \
    --filter 'DuckDBSchemaBundleTests/normalModelExportsAndComparesOrderedARTIndexes' \
    --filter '^DBeerTests\.DuckDBSchemaCreatePlanTests/' \
    --filter '^DBeerTests\.DuckDBSchemaObjectsTests/' \
    --filter '^DBeerTests\.(DuckDBExplainProtocol|ExplainMetrics)Tests/' \
    --filter '^DBeerTests\.DuckDBCatalogMetadataTests/' \
    --filter '^DBeerTests\.CatalogMetadataProtocolTests/' \
    --filter 'DuckDBLogicalRestoreTests/sharedStandaloneFramesTieReviewAndApplyToANewFile' \
    --filter 'DuckDBLogicalRestoreTests/logicalBackupKeepsReviewSortedAndRestoresRelationships' \
    --filter 'DuckDBLogicalRestoreTests/logicalBackupRestoresTypedObjectsInANewFile' \
    --filter 'DuckDBSearchMatchTests/typedSearchOpensOnlyTheExactOriginalRowInAReadOnlyTab'
