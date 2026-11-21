package mariadb

import (
	"context"
	"errors"
	"math"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"dbeer/helper/internal/adapter"
	"dbeer/helper/internal/protocol"
	sc "dbeer/helper/internal/schemacompare"
	"dbeer/helper/internal/tableedit"
	wire "github.com/go-mysql-org/go-mysql/mysql"
)

func mariaDBFiniteRangeRemoveStatement(b tableedit.Baseline, d tableedit.PhysicalDraft) (string, mariaDBRangeLayout, error) {
	layout, valid := mariaDBFiniteRangeRemoveSource(b)
	if !valid || !d.Valid() || d.Target != b.Target || d.Intent.Kind != tableedit.MariaDBFiniteRangeRemoveOperation {
		return "", mariaDBRangeLayout{}, tableedit.ErrUnsupported
	}
	target := QuoteIdentifier(b.Target.Schema) + "." + QuoteIdentifier(b.Target.Table)
	return mariaDBDDLPrefix + "ALTER TABLE " + target + " ALGORITHM=COPY, LOCK=EXCLUSIVE REMOVE PARTITIONING;", layout, nil
}

func mariaDBFiniteRangeRemoveSource(b tableedit.Baseline) (mariaDBRangeLayout, bool) {
	layout, valid := mariaDBPhysicalRangeLayout(b)
	if !valid || len(layout.Partitions) < 2 || len(layout.Partitions) > 4 ||
		!reflect.DeepEqual(b.Facts.Table.Kind, sc.Known("partitioned")) {
		return layout, false
	}
	for _, partition := range layout.Partitions {
		if partition.UpperBound == strconv.FormatInt(math.MinInt64, 10) {
			return layout, false
		}
	}
	facts, known := mariaDBFiniteRangePlainFacts(b)
	if !known {
		return layout, false
	}
	// Reuse ordinary-table eligibility after removing only the proven partition catalog fields.
	b.Facts, b.Advanced = &facts, nil
	key, eligible := mariaDBFiniteRangeSourceKey(b)
	return layout, eligible && key == layout.Column
}

const mariaDBFiniteRangeRemoveLimitation = "Only a plain InnoDB table with two to four finite signed-integer RANGE partitions can be rebuilt as an unpartitioned table."

func mariaDBFiniteRangeRemoveObject(b tableedit.Baseline, layout mariaDBRangeLayout, identities map[string]mariaDBPartitionIdentity) tableedit.PhysicalObject {
	object := mariaDBFiniteRangeObject(b, layout, identities)
	object.Limitations = []string{mariaDBFiniteRangeRemoveLimitation}
	return object
}

func (s *Session) prepareMariaDBFiniteRangeRemove(ctx context.Context, d tableedit.PhysicalDraft) (tableedit.PhysicalPlan, error) {
	if !d.Valid() {
		return tableedit.PhysicalPlan{}, tableedit.ErrInvalid
	}
	baseline, err := s.StructureLoad(ctx, d.Target)
	if err != nil {
		return tableedit.PhysicalPlan{}, err
	}
	sql, layout, err := mariaDBFiniteRangeRemoveStatement(baseline, d)
	if err != nil {
		return tableedit.PhysicalPlan{}, errors.New(mariaDBFiniteRangeRemoveLimitation)
	}
	identities, err := s.rangeTailInspection(ctx, baseline, layout)
	if err != nil {
		return tableedit.PhysicalPlan{}, err
	}
	proof := mariaDBFiniteRangeEvidence{Baseline: baseline, Layout: layout, OriginalPartitions: identities}
	return tableedit.PhysicalPlan{
		Engine: "mariadb", ServerVersion: baseline.Facts.ServerVersion, Draft: d,
		Objects: []tableedit.PhysicalObject{mariaDBFiniteRangeRemoveObject(baseline, layout, identities)},
		SQL:     []string{sql}, Evidence: proof, EvidenceDigest: tableedit.Fingerprint(proof), TransactionMode: "implicitCommit",
		Locking:       "Apply holds the original owner's exclusive WRITE lock through COPY and verification. Lock waits are bounded to five seconds.",
		Prerequisites: []string{"Standalone InnoDB, strict mode, native lock defaults, SELECT, ALTER, LOCK TABLES and complete catalog and InnoDB dictionary visibility are required."},
		Risks:         []string{mariaDBDDLRisk, "COPY retires all original partition dictionary identities. It can block concurrent access and require additional disk space. Apply limits exact row proof to 8,192 rows and 2 MiB overall."},
		Consequences: []tableedit.Consequence{{Kind: "partitionLayout", Object: baseline.Target.Table,
			Message: "Rebuilds all reviewed partitions as one unpartitioned table, preserves their rows and indexes, and removes the final exclusive key cutoff."}},
	}, nil
}

func (s *Session) captureMariaDBFiniteRangeSourceRows(b tableedit.Baseline, layout mariaDBRangeLayout) (*mariaDBStructureRows, error) {
	total := &mariaDBStructureRows{rows: map[string]int{}}
	rowBudget, byteBudget := mariaDBFiniteRangeRowLimit, mariaDBFiniteRangeByteLimit
	for i, partition := range layout.Partitions {
		rows, err := s.captureMariaDBStructureRowsForPartition(b, partition.Name, rowBudget, byteBudget)
		if err != nil {
			return nil, err
		}
		if i == 0 {
			total.names, total.counter, total.lastID = rows.names, rows.counter, rows.lastID
		}
		if rows.counter != nil || !slices.Equal(total.names, rows.names) || !reflect.DeepEqual(total.lastID, rows.lastID) {
			return nil, tableedit.ErrStale
		}
		for row, count := range rows.rows {
			total.rows[row] += count
			rowBudget -= count
			byteBudget -= len(row) * count
		}
	}
	return total, nil
}

func (s *Session) mariaDBFiniteRangeRemovedIdentity(current tableedit.Baseline, evidence mariaDBFiniteRangeEvidence) (string, error) {
	if !mariaDBFiniteRangeDefinitionsPreserved(current, evidence.Baseline, evidence.Layout) {
		return "", tableedit.ErrStale
	}
	newID, err := s.readMariaDBTableIdentity(current.Target)
	if err != nil {
		return "", err
	}
	if _, err := s.readRangeTailIdentity(current, mariaDBRangeLayout{}); err != nil {
		return "", err
	}
	args := make([]any, 0, len(evidence.OriginalPartitions))
	for _, partition := range evidence.Layout.Partitions {
		oldID := evidence.OriginalPartitions[partition.Name].TableID
		if oldID == 0 || strconv.FormatUint(oldID, 10) == newID {
			return "", tableedit.ErrStale
		}
		args = append(args, oldID)
	}
	in := strings.TrimSuffix(strings.Repeat("?,", len(args)), ",")
	result, err := s.work.client.Execute("SELECT TABLE_ID FROM information_schema.INNODB_SYS_TABLES WHERE TABLE_ID IN ("+in+") LIMIT 1", args...)
	if err != nil {
		return "", err
	}
	defer result.Close()
	if result.RowNumber() != 0 || result.ColumnNumber() != 1 || result.Warnings != 0 {
		return "", tableedit.ErrStale
	}
	return newID, nil
}

func (s *Session) mariaDBFiniteRangeRemoveResult(after tableedit.Baseline, evidence mariaDBFiniteRangeEvidence, before *mariaDBStructureRows) (*tableedit.PhysicalObject, error) {
	id, err := s.mariaDBFiniteRangeRemovedIdentity(after, evidence)
	if err != nil {
		return nil, err
	}
	afterRows, err := s.captureMariaDBStructureRowsForPartition(after, "", mariaDBFiniteRangeRowLimit, mariaDBFiniteRangeByteLimit)
	if err != nil {
		return nil, err
	}
	if !before.preserved(afterRows) {
		return nil, tableedit.ErrStale
	}
	after.NativeTargetID = id
	object := mariaDBFiniteRangeSourceObject(after)
	return &object, nil
}

func (s *Session) observeMariaDBFiniteRangeRemove(ctx context.Context, p tableedit.PhysicalPlan) ([]tableedit.PhysicalObject, error) {
	evidence, ok := p.Evidence.(mariaDBFiniteRangeEvidence)
	if !ok || p.Engine != "mariadb" || p.Draft.Target != evidence.Baseline.Target ||
		p.EvidenceDigest != tableedit.Fingerprint(evidence) || len(evidence.OriginalPartitions) != len(evidence.Layout.Partitions) {
		return nil, tableedit.ErrStale
	}
	current, err := s.StructureLoad(ctx, p.Draft.Target)
	if err != nil {
		return nil, err
	}
	if current.Fingerprint == evidence.Baseline.Fingerprint {
		ids, err := s.rangeTailInspection(ctx, current, evidence.Layout)
		if err != nil || !reflect.DeepEqual(ids, evidence.OriginalPartitions) {
			return nil, tableedit.ErrStale
		}
		return []tableedit.PhysicalObject{mariaDBFiniteRangeRemoveObject(current, evidence.Layout, ids)}, nil
	}
	if current.NativeTargetID == "" {
		return nil, tableedit.ErrStale
	}
	response := s.executeWith(ctx, protocol.Command{}, func(_ *collector, _ *wire.Result) error {
		id, err := s.mariaDBFiniteRangeRemovedIdentity(current, evidence)
		if err == nil && id == current.NativeTargetID {
			fresh, err := s.readMariaDBStructure(current.Target, s.readStructureFacts)
			if err == nil && fresh.Fingerprint == current.Fingerprint {
				again, err := s.readMariaDBTableIdentity(current.Target)
				if err == nil && again == id {
					return nil
				}
			}
		}
		return &adapter.ConnectionError{Category: "conflict", Message: "The current MariaDB definition or dictionary identity differs from the reviewed removal."}
	})
	if response.Type != "query.result" {
		return nil, tableedit.ErrStale
	}
	object := mariaDBFiniteRangeSourceObject(current)
	object.Limitations = []string{"Current catalog observation only. The original acknowledgement and lock-held row verification cannot be recovered."}
	return []tableedit.PhysicalObject{object}, nil
}
