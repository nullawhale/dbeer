package mariadb

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"

	"dbeer/helper/internal/adapter"
	"dbeer/helper/internal/protocol"
	sc "dbeer/helper/internal/schemacompare"
	"dbeer/helper/internal/tableedit"
	wire "github.com/go-mysql-org/go-mysql/mysql"
)

const mariaDBFiniteRangeRowLimit = 8192
const mariaDBFiniteRangeByteLimit = 2 << 20

type mariaDBFiniteRangeEvidence struct {
	Baseline           tableedit.Baseline
	Layout             mariaDBRangeLayout
	OriginalPartitions map[string]mariaDBPartitionIdentity `json:",omitempty"`
}

func mariaDBFiniteRangeSource(b tableedit.Baseline) (string, bool) {
	key, valid := mariaDBFiniteRangeSourceKey(b)
	if !valid {
		return "", false
	}
	_, native := mariaDBNativeStructure(b.NativeDefinition, mariaDBStructureMode(b), b.Target.Table)
	return key, native
}

func mariaDBFiniteRangeSourceKey(b tableedit.Baseline) (string, bool) {
	if !mariaDBOnlineIndexEligible(b) || mariaDBCheckDropTable(b) != nil ||
		!b.Facts.Table.Options.Complete || !reflect.DeepEqual(b.Facts.Table.Kind, sc.Known("table")) ||
		slices.ContainsFunc(b.Facts.Table.Options.Items, func(o sc.Option) bool { return o.Name == "createOptions" }) ||
		len(b.Keys) != 1 || len(b.Facts.Table.Constraints.Items) != 1 || len(b.Facts.Incoming) != 0 ||
		mariaDBStructureModeHas(b, "NO_DIR_IN_CREATE") ||
		!tableedit.MariaDBRangeTailName(b.Target.Schema) || !tableedit.MariaDBRangeTailName(b.Target.Table) {
		return "", false
	}
	key := b.Keys[0]
	if key.Kind != "primary" || key.Name != "PRIMARY" || !key.Supported || len(key.Columns) != 1 ||
		!tableedit.MariaDBRangeTailName(key.Columns[0]) {
		return "", false
	}
	for _, index := range b.Indexes {
		if !index.Supported || index.Unique && (index.Name != "PRIMARY" || index.Owner != "PRIMARY") {
			return "", false
		}
	}
	for _, column := range b.Facts.Table.Columns.Items {
		if column.Type.Value == nil || !MariaDBEditableKind(column.Type.Value.Ref.Name) ||
			column.Generated.Value == nil || column.Generated.Value.Kind != "none" ||
			column.Identity.Value == nil || column.Identity.Value.Kind != "none" {
			return "", false
		}
	}
	column, ok := tableedit.FindColumn(b, key.Columns[0])
	if !ok || column.Nullable.Value == nil || *column.Nullable.Value ||
		(column.Type.Value.Ref.Name != "int" && column.Type.Value.Ref.Name != "bigint") ||
		column.Type.Value.Modifiers.Value == nil || column.Type.Value.Modifiers.Value.Unsigned {
		return "", false
	}
	return key.Columns[0], true
}

func mariaDBFiniteRangeStatement(b tableedit.Baseline, d tableedit.PhysicalDraft) (string, mariaDBRangeLayout, error) {
	column, ok := mariaDBFiniteRangeSource(b)
	if !ok || !d.Valid() || d.Target != b.Target || d.Intent.Kind != tableedit.MariaDBFiniteRangeCreateOperation || d.Intent.Columns[0] != column {
		return "", mariaDBRangeLayout{}, tableedit.ErrUnsupported
	}
	layout := mariaDBRangeLayout{Column: column}
	defaultGroup := "default"
	var clauses []string
	for _, definition := range d.Intent.Definitions {
		partition := mariaDBRangePartition{Name: definition.Name, UpperBound: *definition.Bound.To[0].Value, NodeGroup: &defaultGroup}
		layout.Partitions = append(layout.Partitions, partition)
		clauses = append(clauses, mariaDBRangeTailClause(partition))
	}
	target := QuoteIdentifier(b.Target.Schema) + "." + QuoteIdentifier(b.Target.Table)
	return mariaDBDDLPrefix + "ALTER TABLE " + target + " ALGORITHM=COPY, LOCK=EXCLUSIVE PARTITION BY RANGE (" +
		QuoteIdentifier(column) + ") (" + strings.Join(clauses, ", ") + ");", layout, nil
}

func mariaDBFiniteRangeSourceObject(b tableedit.Baseline) tableedit.PhysicalObject {
	object := mariaDBPhysicalObject(b)
	object.Identity = tableedit.Fingerprint(b.NativeTargetID)
	return object
}

func (s *Session) mariaDBFiniteRangeInspection(ctx context.Context, b tableedit.Baseline) (tableedit.PhysicalObject, bool) {
	if b.NativeTargetID == "" {
		return tableedit.PhysicalObject{}, false
	}
	column, ok := mariaDBFiniteRangeSource(b)
	if !ok || !s.mariaDBFiniteRangeControls(ctx) {
		return tableedit.PhysicalObject{}, false
	}
	object := mariaDBFiniteRangeSourceObject(b)
	object.MariaDBFiniteRangeColumn = column
	return object, true
}

func mariaDBFiniteRangeObject(b tableedit.Baseline, layout mariaDBRangeLayout, identities map[string]mariaDBPartitionIdentity) tableedit.PhysicalObject {
	object := mariaDBRangeTailObject(b, layout)
	object.Identity = tableedit.Fingerprint(identities)
	object.Limitations = []string{"Finite RANGE limits future writes to keys below the final exclusive cutoff."}
	return object
}

func (s *Session) prepareMariaDBFiniteRangeCreate(ctx context.Context, d tableedit.PhysicalDraft) (tableedit.PhysicalPlan, error) {
	if !d.Valid() {
		return tableedit.PhysicalPlan{}, tableedit.ErrInvalid
	}
	baseline, err := s.StructureLoad(ctx, d.Target)
	if err != nil {
		return tableedit.PhysicalPlan{}, err
	}
	sql, layout, err := mariaDBFiniteRangeStatement(baseline, d)
	if err != nil || baseline.NativeTargetID == "" {
		return tableedit.PhysicalPlan{}, errors.New("Finite RANGE creation requires a plain InnoDB table with one signed INT or BIGINT primary key and stable native dictionary identity.")
	}
	if !s.mariaDBFiniteRangeControls(ctx) {
		return tableedit.PhysicalPlan{}, tableedit.ErrUnsupported
	}
	proof := mariaDBFiniteRangeEvidence{Baseline: baseline, Layout: layout}
	object := mariaDBFiniteRangeSourceObject(baseline)
	object.MariaDBFiniteRangeColumn = layout.Column
	cutoff := layout.Partitions[len(layout.Partitions)-1].UpperBound
	return tableedit.PhysicalPlan{
		Engine: "mariadb", ServerVersion: baseline.Facts.ServerVersion, Draft: d,
		Objects: []tableedit.PhysicalObject{object},
		SQL:     []string{sql}, Evidence: proof, EvidenceDigest: tableedit.Fingerprint(proof), TransactionMode: "implicitCommit",
		Locking:       "Apply holds the original owner's exclusive WRITE lock through COPY and verification. Lock waits are bounded to five seconds.",
		Prerequisites: []string{"Standalone InnoDB, strict mode, native lock defaults, SELECT, ALTER, LOCK TABLES and complete catalog and InnoDB dictionary visibility are required."},
		Risks:         []string{mariaDBDDLRisk, "COPY replaces the original InnoDB dictionary identity. It can block concurrent access and require additional disk space. Apply limits exact row proof to 8,192 rows and 2 MiB overall."},
		Consequences: []tableedit.Consequence{{Kind: "partitionLayout", Object: baseline.Target.Table,
			Message: "Rebuilds the table into the reviewed finite RANGE partitions. Existing and future keys must be below the final exclusive cutoff of " + cutoff + "."}},
	}, nil
}

func (s *Session) mariaDBFiniteRangeControls(ctx context.Context) bool {
	response := s.executeWith(ctx, protocol.Command{}, func(_ *collector, _ *wire.Result) error {
		if err := s.rangeTailControls(); err != nil {
			return &adapter.ConnectionError{Category: "validation", Message: "Finite RANGE COPY requires a standalone session with native lock and algorithm defaults."}
		}
		return nil
	})
	return response.Type == "query.result"
}

func mariaDBFiniteRangeDefinitionsPreserved(before, after tableedit.Baseline, layout mariaDBRangeLayout) bool {
	observed, ok := mariaDBPhysicalRangeLayout(after)
	if !ok || !reflect.DeepEqual(layout, observed) || before.Target != after.Target || before.Scope != after.Scope ||
		!before.Facts.Table.Options.Complete || !after.Facts.Table.Options.Complete ||
		!reflect.DeepEqual(after.Facts.Table.Kind, sc.Known("partitioned")) {
		return false
	}
	original, ok := mariaDBNativeStructure(before.NativeDefinition, mariaDBStructureMode(before), before.Target.Table)
	partitioned, valid := mariaDBRangeTailNative(after, observed)
	if !ok || !valid || !reflect.DeepEqual(original, partitioned) {
		return false
	}
	current, ok := mariaDBFiniteRangePlainFacts(after)
	return ok && reflect.DeepEqual(*before.Facts, current)
}

func mariaDBFiniteRangePlainFacts(partitioned tableedit.Baseline) (tableedit.Facts, bool) {
	current := *partitioned.Facts
	current.Table.Kind = sc.Known("table")
	current.EngineContext = slices.DeleteFunc(slices.Clone(current.EngineContext), func(o sc.Option) bool { return o.Name == mariaDBRangeLayoutFact })
	if !slices.Contains(current.Table.Options.Items, sc.Option{Name: "createOptions", Value: "partitioned"}) {
		return current, false
	}
	current.Table.Options.Items = slices.DeleteFunc(slices.Clone(current.Table.Options.Items), func(o sc.Option) bool {
		return o.Name == "nativePartitionDefinition" || o == (sc.Option{Name: "createOptions", Value: "partitioned"})
	})
	return current, true
}

func mariaDBFiniteRangeExpectedRows(rows *mariaDBStructureRows, layout mariaDBRangeLayout) (map[string]*mariaDBStructureRows, error) {
	column := slices.Index(rows.names, layout.Column)
	if column < 0 || rows.counter != nil {
		return nil, tableedit.ErrUnsupported
	}
	expected := make(map[string]*mariaDBStructureRows, len(layout.Partitions))
	bounds := make([]int64, len(layout.Partitions))
	for i, partition := range layout.Partitions {
		bound, err := strconv.ParseInt(partition.UpperBound, 10, 64)
		if err != nil {
			return nil, err
		}
		bounds[i] = bound
		expected[partition.Name] = &mariaDBStructureRows{names: rows.names, rows: map[string]int{}, lastID: rows.lastID}
	}
	for row, count := range rows.rows {
		var fields []*string
		if json.Unmarshal([]byte(row), &fields) != nil || column >= len(fields) || fields[column] == nil {
			return nil, tableedit.ErrUnsupported
		}
		raw, err := hex.DecodeString(*fields[column])
		if err != nil {
			return nil, tableedit.ErrUnsupported
		}
		value, err := strconv.ParseInt(string(raw), 10, 64)
		if err != nil || strconv.FormatInt(value, 10) != string(raw) {
			return nil, tableedit.ErrUnsupported
		}
		i := sort.Search(len(bounds), func(i int) bool { return bounds[i] > value })
		if i == len(bounds) {
			return nil, errMariaDBFiniteRangeCutoff
		}
		expected[layout.Partitions[i].Name].rows[row] = count
	}
	return expected, nil
}

var errMariaDBFiniteRangeCutoff = errors.New("MariaDB sent no ALTER because an existing key is at or above the reviewed exclusive upper cutoff.")

func (s *Session) mariaDBFiniteRangeOriginalRetired(b tableedit.Baseline, identities map[string]mariaDBPartitionIdentity) bool {
	id, err := strconv.ParseUint(b.NativeTargetID, 10, 64)
	if err != nil || id == 0 {
		return false
	}
	for _, identity := range identities {
		if identity.TableID == id {
			return false
		}
	}
	result, err := s.work.client.Execute("SELECT TABLE_ID FROM information_schema.INNODB_SYS_TABLES WHERE TABLE_ID=? OR BINARY NAME=BINARY ? LIMIT 1",
		b.NativeTargetID, b.Target.Schema+"/"+b.Target.Table)
	if err != nil {
		return false
	}
	defer result.Close()
	return result.RowNumber() == 0 && result.ColumnNumber() == 1 && result.Warnings == 0
}

func (s *Session) applyMariaDBFiniteRangeCopy(ctx context.Context, p tableedit.PhysicalPlan, progress func(int, string)) tableedit.Execution {
	evidence, ok := p.Evidence.(mariaDBFiniteRangeEvidence)
	invalid := tableedit.Execution{State: "notStarted", Message: "The retained finite MariaDB RANGE plan is invalid."}
	if !ok || p.Engine != "mariadb" || len(p.SQL) != 1 || p.EvidenceDigest != tableedit.Fingerprint(evidence) {
		return invalid
	}
	before := evidence.Baseline
	removing := p.Draft.Intent.Kind == tableedit.MariaDBFiniteRangeRemoveOperation
	statement := mariaDBFiniteRangeStatement
	if removing {
		statement = mariaDBFiniteRangeRemoveStatement
	}
	sql, layout, err := statement(before, p.Draft)
	if err != nil || sql != p.SQL[0] || !reflect.DeepEqual(layout, evidence.Layout) ||
		removing && len(evidence.OriginalPartitions) != len(layout.Partitions) ||
		!removing && (before.NativeTargetID == "" || len(evidence.OriginalPartitions) != 0) {
		return invalid
	}
	ctx, cancel := context.WithTimeout(ctx, ExecuteTimeout)
	defer cancel()
	var dispatched, acknowledged, rejected, nativeWarnings bool
	var refused string
	var observation *tableedit.PhysicalObject
	const unverified = "MariaDB acknowledged the ALTER, but the new dictionary identity, exact rows or release of the original lock could not be verified. Reconcile without retrying."
	response := s.executeWith(ctx, protocol.Command{Type: "structure.physical.apply"}, func(_ *collector, _ *wire.Result) error {
		conflict := &adapter.ConnectionError{Category: "conflict", Message: "The current MariaDB lock, target or row proof differs from the reviewed prerequisites."}
		if s.TransactionStatus() != "idle" {
			return conflict
		}
		if err := s.rangeTailControls(); err != nil {
			return conflict
		}
		if err := s.acquireMariaDBStandaloneWriteLock(before); err != nil {
			return err
		}
		defer func() {
			if s.closed.Load() {
				return
			}
			result, err := s.work.client.Execute("UNLOCK TABLES")
			if result != nil {
				result.Close()
			}
			if err != nil {
				observation = nil
				s.Close()
			}
		}()
		locked, err := s.readLockedMariaDBStructure(ctx, before.Target)
		if err != nil || locked.Fingerprint != before.Fingerprint {
			return conflict
		}
		if !s.mariaDBFiniteRangeCopySourceMatches(locked, evidence, removing) {
			return conflict
		}
		var rows *mariaDBStructureRows
		var expected map[string]*mariaDBStructureRows
		if removing {
			rows, err = s.captureMariaDBFiniteRangeSourceRows(locked, layout)
		} else {
			rows, err = s.captureMariaDBStructureRowsForPartition(locked, "", mariaDBFiniteRangeRowLimit, mariaDBFiniteRangeByteLimit)
			if err == nil {
				expected, err = mariaDBFiniteRangeExpectedRows(rows, layout)
			}
		}
		if err != nil {
			if errors.Is(err, errMariaDBFiniteRangeCutoff) {
				refused = err.Error()
				return conflict
			}
			return err
		}
		run := func() error {
			if progress != nil {
				progress(0, "running")
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			dispatched = true
			result, err := s.work.client.Execute(sql)
			nativeWarnings = result == nil || result.Warnings != 0
			if result != nil {
				result.Close()
			}
			return err
		}
		if s.structureExecuteOverride != nil {
			err = s.structureExecuteOverride(run)
		} else {
			err = run()
		}
		if err != nil {
			var native *wire.MyError
			if dispatched && !acknowledged && !s.closed.Load() && errors.As(err, &native) {
				current, readErr := s.readLockedMariaDBStructure(ctx, before.Target)
				rejected = readErr == nil && current.Fingerprint == locked.Fingerprint &&
					s.mariaDBFiniteRangeCopySourceMatches(current, evidence, removing)
			}
			return err
		}
		acknowledged = true
		if progress != nil {
			progress(0, "acknowledged")
		}
		if nativeWarnings {
			return conflict
		}
		after, err := s.readLockedMariaDBStructure(ctx, before.Target)
		if err != nil {
			return conflict
		}
		if removing {
			object, err := s.mariaDBFiniteRangeRemoveResult(after, evidence, rows)
			observation = object
			return err
		}
		if !mariaDBFiniteRangeDefinitionsPreserved(locked, after, layout) {
			return conflict
		}
		identities, err := s.readRangeTailIdentity(after, layout)
		if err != nil || !s.mariaDBFiniteRangeOriginalRetired(before, identities) {
			return conflict
		}
		observedRows, err := s.captureMariaDBPartitionRows(after)
		if err != nil {
			return err
		}
		for _, partition := range layout.Partitions {
			if !expected[partition.Name].preserved(observedRows[partition.Name]) {
				return conflict
			}
		}
		object := mariaDBFiniteRangeObject(after, layout, identities)
		observation = &object
		return nil
	})
	switch {
	case acknowledged && observation != nil:
		return tableedit.Execution{State: "applied", PhysicalObservation: observation}
	case acknowledged:
		return tableedit.Execution{State: "applied", Message: unverified}
	case !dispatched:
		if refused == "" {
			refused = "MariaDB sent no ALTER. A reviewed lock, dictionary, definition or exact row prerequisite could not be verified."
		}
		return tableedit.Execution{State: "notStarted", Message: refused}
	case rejected && response.Connected && !response.OutcomeUnknown:
		return tableedit.Execution{State: "failed", Message: "MariaDB rejected the reviewed ALTER (SQLSTATE " + response.SQLState + "). Reconcile without retrying."}
	default:
		return tableedit.Execution{State: "unknown", Message: "The reviewed ALTER may have been applied. Reconcile without retrying."}
	}
}

func (s *Session) mariaDBFiniteRangeCopySourceMatches(b tableedit.Baseline, evidence mariaDBFiniteRangeEvidence, removing bool) bool {
	if removing {
		ids, err := s.readRangeTailIdentity(b, evidence.Layout)
		return err == nil && reflect.DeepEqual(ids, evidence.OriginalPartitions)
	}
	identity, err := s.readMariaDBTableIdentity(b.Target)
	if err != nil || identity != evidence.Baseline.NativeTargetID {
		return false
	}
	_, err = s.readRangeTailIdentity(b, mariaDBRangeLayout{})
	return err == nil
}

func (s *Session) observeMariaDBFiniteRangeCreate(ctx context.Context, p tableedit.PhysicalPlan) ([]tableedit.PhysicalObject, error) {
	evidence, ok := p.Evidence.(mariaDBFiniteRangeEvidence)
	if !ok || p.Draft.Target != evidence.Baseline.Target || p.EvidenceDigest != tableedit.Fingerprint(evidence) {
		return nil, tableedit.ErrStale
	}
	current, err := s.StructureLoad(ctx, p.Draft.Target)
	if err != nil {
		return nil, err
	}
	if _, ok := mariaDBFiniteRangeSource(current); ok && current.NativeTargetID != "" {
		return []tableedit.PhysicalObject{mariaDBFiniteRangeSourceObject(current)}, nil
	}
	layout, ok := mariaDBPhysicalRangeLayout(current)
	if !ok || !reflect.DeepEqual(layout, evidence.Layout) {
		return nil, tableedit.ErrUnsupported
	}
	identities, err := s.rangeTailInspection(ctx, current, layout)
	if err != nil {
		return nil, err
	}
	return []tableedit.PhysicalObject{mariaDBFiniteRangeObject(current, layout, identities)}, nil
}
