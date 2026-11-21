package mariadb

import (
	"context"
	"errors"
	"strconv"

	"dbeer/helper/internal/tableedit"
)

var errMariaDBHashCreate = errors.New("Initial HASH partitioning requires an independent ordinary InnoDB table with one signed INT or BIGINT primary key, native defaults, and its original unpartitioned dictionary identity.")

func mariaDBHashCreateStatement(b tableedit.Baseline, original mariaDBHashLayout, draft tableedit.PhysicalDraft) (string, error) {
	key, ready := mariaDBFiniteRangeSource(b)
	if !ready || original.Count != 0 || original.Column != key || b.NativeTargetID == "" ||
		!draft.Valid() || draft.Target != b.Target || draft.Intent.Kind != tableedit.MariaDBHashCreateOperation {
		return "", errMariaDBHashCreate
	}
	return mariaDBDDLPrefix + "ALTER TABLE " + qualifiedRangeExchange(b.Target) +
		" ALGORITHM=COPY, LOCK=EXCLUSIVE PARTITION BY HASH (" + QuoteIdentifier(key) + ") PARTITIONS " +
		strconv.Itoa(draft.Intent.Count) + ";", nil
}

func (e mariaDBHashEvidence) statement(draft tableedit.PhysicalDraft) (string, error) {
	if draft.Intent.Kind == tableedit.MariaDBHashCreateOperation {
		return mariaDBHashCreateStatement(e.Original, e.Layout, draft)
	}
	return mariaDBHashResizeStatement(e.Original, e.Layout, draft)
}

func (s *Session) mariaDBHashCreateInspection(ctx context.Context, b tableedit.Baseline) (string, bool) {
	key, ready := mariaDBFiniteRangeSource(b)
	if !ready || b.NativeTargetID == "" {
		return "", false
	}
	_, err := s.mariaDBHashInspection(ctx, b, mariaDBHashLayout{Column: key})
	return key, err == nil
}

func mariaDBHashCreateSourceObject(b tableedit.Baseline, key string) tableedit.PhysicalObject {
	object := mariaDBFiniteRangeSourceObject(b)
	object.MariaDBHashCreateColumn = key
	return object
}

func (s *Session) prepareMariaDBHashCreate(ctx context.Context, draft tableedit.PhysicalDraft) (tableedit.PhysicalPlan, error) {
	if !draft.Valid() {
		return tableedit.PhysicalPlan{}, tableedit.ErrInvalid
	}
	b, err := s.StructureLoad(ctx, draft.Target)
	if err != nil {
		return tableedit.PhysicalPlan{}, err
	}
	key, ready := mariaDBFiniteRangeSourceKey(b)
	if !ready {
		return tableedit.PhysicalPlan{}, errMariaDBHashCreate
	}
	original := mariaDBHashLayout{Column: key}
	sql, err := mariaDBHashCreateStatement(b, original, draft)
	if err != nil {
		return tableedit.PhysicalPlan{}, err
	}
	ids, err := s.mariaDBHashInspection(ctx, b, original)
	if err != nil {
		return tableedit.PhysicalPlan{}, err
	}
	e := mariaDBHashEvidence{Original: b, Layout: original, IDs: ids}
	object := mariaDBHashCreateSourceObject(b, key)
	return tableedit.PhysicalPlan{Engine: "mariadb", ServerVersion: b.Facts.ServerVersion, Draft: draft,
		Objects: []tableedit.PhysicalObject{object}, SQL: []string{sql},
		Evidence: e, EvidenceDigest: e.digest(), TransactionMode: "implicitCommit",
		Locking:       "Apply holds the original owner's exclusive WRITE lock through COPY and verification. Lock waits are bounded to five seconds.",
		Prerequisites: []string{"An idle standalone MariaDB owner with native defaults, LOCK TABLES and complete InnoDB dictionary access."},
		Risks:         []string{mariaDBDDLRisk, "COPY replaces the original InnoDB dictionary identity, can block concurrent access and may require extra disk space. Apply verifies at most 8,192 rows and 2 MiB overall."},
		Consequences: []tableedit.Consequence{{Kind: "partitionLayout", Object: b.Target.Table,
			Message: "Copy the ordinary InnoDB table into exactly " + strconv.Itoa(draft.Intent.Count) + " default HASH partitions on " + key + "."}}}, nil
}
