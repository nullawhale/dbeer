package mariadb

import (
	"context"
	"strconv"

	"dbeer/helper/internal/tableedit"
)

const mariaDBKeyPlacementScope = "MariaDB determines KEY partition placement. Apply verifies the exact row multiset across all resulting partitions under the original write lock."

func mariaDBDefaultPartitionCreateStatement(b tableedit.Baseline, original mariaDBDefaultPartitionLayout, draft tableedit.PhysicalDraft) (string, error) {
	method, create := mariaDBDefaultPartitionIntent(draft.Intent.Kind)
	key, ready := mariaDBFiniteRangeSource(b)
	if !create || method == "" || method != original.Method || !ready || original.Count != 0 ||
		original.Column != key || b.NativeTargetID == "" || !draft.Valid() || draft.Target != b.Target {
		return "", tableedit.ErrUnsupported
	}
	return mariaDBDDLPrefix + "ALTER TABLE " + qualifiedRangeExchange(b.Target) +
		" ALGORITHM=COPY, LOCK=EXCLUSIVE PARTITION BY " + method + " (" + QuoteIdentifier(key) + ") PARTITIONS " +
		strconv.Itoa(draft.Intent.Count) + ";", nil
}

func (e mariaDBDefaultPartitionEvidence) statement(draft tableedit.PhysicalDraft) (string, error) {
	if _, create := mariaDBDefaultPartitionIntent(draft.Intent.Kind); create {
		return mariaDBDefaultPartitionCreateStatement(e.Original, e.Layout, draft)
	}
	return mariaDBDefaultPartitionResizeStatement(e.Original, e.Layout, draft)
}

func (s *Session) mariaDBDefaultPartitionCreateInspection(ctx context.Context, b tableedit.Baseline, method string) (string, bool) {
	key, ready := mariaDBFiniteRangeSource(b)
	if !ready || b.NativeTargetID == "" {
		return "", false
	}
	_, err := s.mariaDBDefaultPartitionInspection(ctx, b, mariaDBDefaultPartitionLayout{Method: method, Column: key})
	return key, err == nil
}

func mariaDBHashCreateSourceObject(b tableedit.Baseline, key string) tableedit.PhysicalObject {
	object := mariaDBFiniteRangeSourceObject(b)
	object.MariaDBHashCreateColumn = key
	return object
}

func (s *Session) prepareMariaDBDefaultPartitionCreate(ctx context.Context, draft tableedit.PhysicalDraft, method string) (tableedit.PhysicalPlan, error) {
	if !draft.Valid() {
		return tableedit.PhysicalPlan{}, tableedit.ErrInvalid
	}
	b, err := s.StructureLoad(ctx, draft.Target)
	if err != nil {
		return tableedit.PhysicalPlan{}, err
	}
	key, ready := mariaDBFiniteRangeSourceKey(b)
	if !ready || b.NativeTargetID == "" {
		return tableedit.PhysicalPlan{}, mariaDBDefaultPartitionRefusal(method, true)
	}
	original := mariaDBDefaultPartitionLayout{Method: method, Column: key}
	sql, err := mariaDBDefaultPartitionCreateStatement(b, original, draft)
	if err != nil {
		return tableedit.PhysicalPlan{}, err
	}
	ids, err := s.mariaDBDefaultPartitionInspection(ctx, b, original)
	if err != nil {
		return tableedit.PhysicalPlan{}, err
	}
	e := mariaDBDefaultPartitionEvidence{Original: b, Layout: original, IDs: ids}
	object := mariaDBFiniteRangeSourceObject(b)
	risks := []string{mariaDBDDLRisk, "COPY replaces the original InnoDB dictionary identity, can block concurrent access and may require extra disk space. Apply verifies at most 8,192 rows and 2 MiB overall."}
	if method == mariaDBHashMethod {
		object = mariaDBHashCreateSourceObject(b, key)
	} else {
		object.MariaDBKeyCreateColumn = key
		risks = append(risks, mariaDBKeyPlacementScope)
	}
	return tableedit.PhysicalPlan{Engine: "mariadb", ServerVersion: b.Facts.ServerVersion, Draft: draft,
		Objects: []tableedit.PhysicalObject{object}, SQL: []string{sql},
		Evidence: e, EvidenceDigest: e.digest(), TransactionMode: "implicitCommit",
		Locking:       "Apply holds the original owner's exclusive WRITE lock through COPY and verification. Lock waits are bounded to five seconds.",
		Prerequisites: []string{"An idle standalone MariaDB owner with native defaults, LOCK TABLES and complete InnoDB dictionary access."},
		Risks:         risks,
		Consequences: []tableedit.Consequence{{Kind: "partitionLayout", Object: b.Target.Table,
			Message: "Copy the ordinary InnoDB table into exactly " + strconv.Itoa(draft.Intent.Count) + " default " + method + " partitions on " + key + "."}}}, nil
}
