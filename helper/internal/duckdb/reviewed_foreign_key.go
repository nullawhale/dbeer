//go:build cgo && darwin && arm64

package duckdb

import (
	"context"

	"dbeer/helper/internal/tableedit"
)

const reviewedForeignKeyChildShape = reviewedBigintTableColumns + `
	  AND (SELECT system.main.count(*) FROM target_constraints WHERE constraint_type = 'FOREIGN KEY') = 1
	  AND NOT EXISTS (SELECT 1 FROM target_constraints k
	                  WHERE k.constraint_type NOT IN ('PRIMARY KEY', 'FOREIGN KEY')
	                    AND NOT ` + reviewedChangeKeyNotNull + `)` + reviewedChangeNoSecondaryIndexes + reviewedBigintNoForeignReferences

const reviewedForeignKeyParentShape = reviewedBigintTableColumns + reviewedChangeShapeFilter + ` LIMIT 2`

func (s *Session) SupportsDuckDBReviewedForeignKey() bool {
	return ReviewedForeignKeyAvailable() && s.SupportsReviewedChanges() && !s.SupportsRetainedStructureStatus() &&
		!s.transferSourceVerified
}

func (s *Session) reviewedForeignKeyChangeTable(ctx context.Context, schema, table string) (reviewedChangeTable, error) {
	child, err := s.reviewedBigintTable(ctx, schema, table, reviewedForeignKeyChildShape, true)
	if err != nil {
		return reviewedChangeTable{}, err
	}
	_, keys, err := s.catalogQuery(ctx, catalogForeignKeys, child.target.Catalog, child.schemaOID, child.tableOID)
	if err != nil {
		return reviewedChangeTable{}, err
	}
	if len(keys) != 1 || len(keys[0]) != 6 || keys[0][1] != schema ||
		keys[0][3] != child.target.Value || keys[0][5] != "1" {
		return reviewedChangeTable{}, errReviewedChangeShape
	}
	parentName, ok := keys[0][2].(string)
	parentKey, keyOK := keys[0][4].(string)
	if !ok || !keyOK || !validReviewedChangeName(parentName) || !validReviewedChangeName(parentKey) {
		return reviewedChangeTable{}, errReviewedChangeShape
	}
	_, parent, err := s.catalogQuery(ctx, reviewedForeignKeyParentShape, schema, parentName)
	if err != nil {
		return reviewedChangeTable{}, err
	}
	if len(parent) != 1 || len(parent[0]) != 12 {
		return reviewedChangeTable{}, errReviewedChangeShape
	}
	row := parent[0]
	parentOID, oidOK := row[5].(int64)
	definition, definitionOK := row[6].(string)
	if row[0] != child.target.Catalog || row[1] != child.databaseOID || row[2] != schema || row[3] != child.schemaOID ||
		row[4] != parentName || !oidOK || parentOID == child.tableOID || !definitionOK || definition == "" ||
		row[7] != parentKey || row[8] != "BIGINT" || row[9] != false || row[10] != true || row[11] != true {
		return reviewedChangeTable{}, errReviewedChangeShape
	}
	child.foreignKeyParent = reviewedForeignKeyParent{schema: schema, table: parentName, column: parentKey}
	child.identity = tableedit.Fingerprint([]any{"duckdb-reviewed-foreign-key-source-v1", child.identity, row[:7], keys[0]})
	return child, nil
}
