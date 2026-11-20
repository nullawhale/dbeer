package mariadb

import (
	"context"
	"errors"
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

type mariaDBPartitionIdentity struct{ TableID, Space uint64 }

type mariaDBRangeTailEvidence struct {
	Baseline tableedit.Baseline
	Physical map[string]mariaDBPartitionIdentity
}

func mariaDBPhysicalRangeLayout(b tableedit.Baseline) (mariaDBRangeLayout, bool) {
	layout, ok := retainedMariaDBRangeLayout(b)
	if !ok || !b.Facts.Proof || mariaDBStructureModeHas(b, "NO_DIR_IN_CREATE") || !tableedit.MariaDBRangeTailName(b.Target.Schema) || !tableedit.MariaDBRangeTailName(b.Target.Table) ||
		len(b.Facts.Incoming) != 0 || len(b.Facts.Dependents[""]) != 0 {
		return layout, false
	}
	for _, partition := range layout.Partitions {
		if !tableedit.MariaDBRangeTailName(partition.Name) || partition.UpperBound == "MAXVALUE" ||
			partition.Tablespace != nil || partition.NodeGroup == nil || *partition.NodeGroup != "default" || partition.Comment != "" {
			return layout, false
		}
	}
	_, ok = mariaDBRangeTailNative(b, layout)
	return layout, ok
}

func mariaDBRangeTailClause(p mariaDBRangePartition) string {
	return "PARTITION " + QuoteIdentifier(p.Name) + " VALUES LESS THAN (" + p.UpperBound + ")"
}

func mariaDBRangeTailNative(b tableedit.Baseline, layout mariaDBRangeLayout) (mariaDBNativeDefinition, bool) {
	mode := mariaDBStructureMode(b)
	native, ok := mariaDBNativeStructure(b.NativeDefinition, mode, b.Target.Table)
	if !ok {
		return native, false
	}
	parts := make([]string, 0, len(layout.Partitions))
	for _, p := range layout.Partitions {
		parts = append(parts, mariaDBRangeTailClause(p)+" ENGINE=InnoDB")
	}
	want, ok := mariaIndexMetadataTokens("PARTITION BY RANGE ("+QuoteIdentifier(layout.Column)+") ("+strings.Join(parts, ",")+")", mode, 0)
	if !ok || len(want) > len(native.suffix) {
		return native, false
	}
	cut := len(native.suffix) - len(want)
	if !slices.Equal(native.suffix[cut:], mariaDBNativeTokens(want)) {
		return native, false
	}
	native.suffix = native.suffix[:cut]
	return native, true
}

func mariaDBRangeTailObject(b tableedit.Baseline, layout mariaDBRangeLayout) tableedit.PhysicalObject {
	o := mariaDBPhysicalObject(b)
	o.PartitionMethod, o.PartitionColumns, o.PartitionKeyCount = "range", []string{layout.Column}, 1
	o.Limitations = []string{"Only one empty tail can be appended to the reviewed signed-integer RANGE layout. Apply verifies the retained native partition identities and exact bounded rows while holding a table write lock."}
	for _, p := range layout.Partitions {
		o.Partitions = append(o.Partitions, tableedit.PhysicalPartition{Name: p.Name, Method: "range", Description: p.UpperBound})
	}
	return o
}

func mariaDBRangeTailSQL(b tableedit.Baseline, layout mariaDBRangeLayout, d tableedit.PhysicalDraft) (string, mariaDBRangePartition, error) {
	if !d.Valid() || d.Target != b.Target || d.Intent.Kind != tableedit.MariaDBRangeTailOperation || len(layout.Partitions) == 0 || len(layout.Partitions) >= mariaDBRangePartitionLimit {
		return "", mariaDBRangePartition{}, tableedit.ErrUnsupported
	}
	definition := d.Intent.Definitions[0]
	bound := *definition.Bound.To[0].Value
	upper, e1 := strconv.ParseInt(bound, 10, 64)
	last, e2 := strconv.ParseInt(layout.Partitions[len(layout.Partitions)-1].UpperBound, 10, 64)
	if e1 != nil || e2 != nil || upper <= last || !tableedit.MariaDBRangeTailName(definition.Name) ||
		slices.ContainsFunc(layout.Partitions, func(p mariaDBRangePartition) bool { return strings.EqualFold(definition.Name, p.Name) }) {
		return "", mariaDBRangePartition{}, errors.New("Choose a new partition name and one signed integer upper bound strictly above the current finite tail.")
	}
	defaultGroup := "default"
	partition := mariaDBRangePartition{Name: definition.Name, UpperBound: bound, NodeGroup: &defaultGroup}
	return mariaDBDDLPrefix + "ALTER TABLE " + QuoteIdentifier(b.Target.Schema) + "." + QuoteIdentifier(b.Target.Table) +
		" ADD PARTITION (" + mariaDBRangeTailClause(partition) + ");", partition, nil
}

func (s *Session) rangeTailControls() error {
	r, err := s.work.client.Execute("SELECT @@SESSION.alter_algorithm,@@SESSION.autocommit,@@SESSION.innodb_table_locks,@@GLOBAL.wsrep_provider")
	if err != nil {
		return err
	}
	defer r.Close()
	if r.RowNumber() != 1 || r.ColumnNumber() != 4 {
		return tableedit.ErrUnsupported
	}
	for i, want := range []string{"DEFAULT", "1", "1", "none"} {
		value, err := r.GetString(0, i)
		if err != nil || value != want {
			return errors.New("RANGE tail append requires native defaults, active InnoDB table locking and a standalone MariaDB server.")
		}
	}
	return nil
}

func (s *Session) readRangeTailIdentity(b tableedit.Baseline, layout mariaDBRangeLayout) (map[string]mariaDBPartitionIdentity, error) {
	prefix := b.Target.Schema + "/" + b.Target.Table + "#P#"
	r, err := s.work.client.Execute(`SELECT NAME,TABLE_ID,SPACE FROM information_schema.INNODB_SYS_TABLES WHERE BINARY LEFT(NAME,CHAR_LENGTH(?))=BINARY ? LIMIT 17`, prefix, prefix)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	if r.RowNumber() != len(layout.Partitions) || r.ColumnNumber() != 3 {
		return nil, tableedit.ErrStale
	}
	out, ids := map[string]mariaDBPartitionIdentity{}, map[uint64]bool{}
	for i := 0; i < r.RowNumber(); i++ {
		name, e1 := r.GetString(i, 0)
		id, e2 := r.GetUint(i, 1)
		space, e3 := r.GetUint(i, 2)
		if e1 != nil || e2 != nil || e3 != nil || id == 0 || ids[id] || !strings.HasPrefix(name, prefix) {
			return nil, tableedit.ErrUnsupported
		}
		ids[id] = true
		out[strings.Clone(strings.TrimPrefix(name, prefix))] = mariaDBPartitionIdentity{id, space}
	}
	for _, p := range layout.Partitions {
		if _, ok := out[p.Name]; !ok {
			return nil, tableedit.ErrStale
		}
	}
	return out, nil
}

func (s *Session) rangeTailInspection(ctx context.Context, b tableedit.Baseline, layout mariaDBRangeLayout) (map[string]mariaDBPartitionIdentity, error) {
	var ids map[string]mariaDBPartitionIdentity
	var err error
	response := s.executeWith(ctx, protocol.Command{}, func(_ *collector, _ *wire.Result) error {
		err = s.rangeTailControls()
		if err == nil {
			ids, err = s.readRangeTailIdentity(b, layout)
		}
		if err == nil {
			var fresh tableedit.Baseline
			fresh, err = s.readMariaDBStructure(b.Target, s.readStructureFacts)
			if err == nil && fresh.Fingerprint != b.Fingerprint {
				err = tableedit.ErrStale
			}
		}
		if err == nil {
			var current map[string]mariaDBPartitionIdentity
			current, err = s.readRangeTailIdentity(b, layout)
			if err == nil && !reflect.DeepEqual(current, ids) {
				err = tableedit.ErrStale
			}
		}
		if err != nil {
			return &adapter.ConnectionError{Category: "validation", Message: err.Error()}
		}
		return nil
	})
	if err != nil || response.Type != "query.result" {
		return nil, errors.New("RANGE tail append requires the already active native defaults, standalone InnoDB and direct native partition dictionary access.")
	}
	return ids, nil
}

func (s *Session) prepareMariaDBRangeTail(ctx context.Context, d tableedit.PhysicalDraft) (tableedit.PhysicalPlan, error) {
	if !d.Valid() {
		return tableedit.PhysicalPlan{}, tableedit.ErrInvalid
	}
	b, err := s.StructureLoad(ctx, d.Target)
	if err != nil {
		return tableedit.PhysicalPlan{}, err
	}
	layout, ok := mariaDBPhysicalRangeLayout(b)
	if !ok {
		return tableedit.PhysicalPlan{}, tableedit.ErrUnsupported
	}
	sql, partition, err := mariaDBRangeTailSQL(b, layout, d)
	if err != nil {
		return tableedit.PhysicalPlan{}, err
	}
	ids, err := s.rangeTailInspection(ctx, b, layout)
	if err != nil {
		return tableedit.PhysicalPlan{}, err
	}
	evidence := mariaDBRangeTailEvidence{Baseline: b, Physical: ids}
	return tableedit.PhysicalPlan{Engine: "mariadb", ServerVersion: b.Facts.ServerVersion, Draft: d, Objects: []tableedit.PhysicalObject{mariaDBRangeTailObject(b, layout)},
		SQL: []string{sql}, Evidence: evidence, EvidenceDigest: tableedit.Fingerprint(evidence), TransactionMode: "implicitCommit",
		Locking:       "Apply holds an exclusive WRITE table lock during the bounded row and partition checks. Each lock acquisition waits at most five seconds. MariaDB chooses the ALTER algorithm and lock level using its native defaults.",
		Prerequisites: []string{"An idle dedicated session on standalone MariaDB, native defaults, SELECT, ALTER, LOCK TABLES and complete catalog and InnoDB dictionary access are required."},
		Risks:         []string{mariaDBDDLRisk, "Preview reads catalogs only. Apply reads the existing partitions under an exclusive table lock and can block reads and writes. Proof is limited to 8,192 rows and 2 MiB per partition. No automatic retry is performed."},
		Consequences: []tableedit.Consequence{{Kind: "partitionLayout", Object: partition.Name,
			Message: "Adds one initially empty tail partition. Existing integer ranges and native partition identities must remain unchanged. The new partition extends the existing exclusive cutoff of " + layout.Partitions[len(layout.Partitions)-1].UpperBound + " to an exclusive upper bound of " + partition.UpperBound + "."}}}, nil
}

func mariaDBRangeTailPreserved(before, after tableedit.Baseline, added mariaDBRangePartition) bool {
	b, bok := mariaDBPhysicalRangeLayout(before)
	a, aok := mariaDBPhysicalRangeLayout(after)
	if !bok || !aok || a.Column != b.Column || len(a.Partitions) != len(b.Partitions)+1 ||
		!reflect.DeepEqual(b.Partitions, a.Partitions[:len(b.Partitions)]) || !reflect.DeepEqual(added, a.Partitions[len(b.Partitions)]) ||
		before.Target != after.Target || before.Scope != after.Scope || before.Guard != after.Guard ||
		!reflect.DeepEqual(before.Advanced, after.Advanced) || !reflect.DeepEqual(before.Columns, after.Columns) {
		return false
	}
	bn, bok := mariaDBRangeTailNative(before, b)
	an, aok := mariaDBRangeTailNative(after, a)
	if !bok || !aok || !reflect.DeepEqual(bn, an) {
		return false
	}
	stripPartition := func(f tableedit.Facts) tableedit.Facts {
		f.EngineContext = slices.DeleteFunc(slices.Clone(f.EngineContext), func(o sc.Option) bool { return o.Name == mariaDBRangeLayoutFact })
		f.Table.Options.Items = slices.DeleteFunc(slices.Clone(f.Table.Options.Items), func(o sc.Option) bool { return o.Name == "nativePartitionDefinition" })
		return f
	}
	return reflect.DeepEqual(stripPartition(*before.Facts), stripPartition(*after.Facts))
}

func (s *Session) applyMariaDBRangeTail(ctx context.Context, p tableedit.PhysicalPlan, progress func(int, string)) tableedit.Execution {
	ctx, cancel := context.WithTimeout(ctx, ExecuteTimeout)
	defer cancel()
	e, ok := p.Evidence.(mariaDBRangeTailEvidence)
	invalid := tableedit.Execution{State: "notStarted", Message: "The retained MariaDB RANGE tail plan is invalid."}
	if !ok || p.Engine != "mariadb" || len(p.SQL) != 1 || p.EvidenceDigest != tableedit.Fingerprint(e) {
		return invalid
	}
	b := e.Baseline
	layout, ok := mariaDBPhysicalRangeLayout(b)
	sql, added, err := mariaDBRangeTailSQL(b, layout, p.Draft)
	if !ok || err != nil || p.SQL[0] != sql {
		return invalid
	}
	qualified := QuoteIdentifier(b.Target.Schema) + "." + QuoteIdentifier(b.Target.Table)
	dispatched, acknowledged, changedAfterError, verified := false, false, false, false
	const proofFailed = "MariaDB acknowledged the ALTER, but preservation of the reviewed layout, original native partition identities or exact rows could not be verified. Reconcile without retrying."
	guard := func(message string) error { return &adapter.ConnectionError{Category: "conflict", Message: message} }
	response := s.executeWith(ctx, protocol.Command{Type: "structure.physical.apply"}, func(_ *collector, _ *wire.Result) (opErr error) {
		if s.TransactionStatus() != "idle" {
			return guard("An idle dedicated MariaDB session is required.")
		}
		if err := s.rangeTailControls(); err != nil {
			return err
		}
		execute := func(statement string) error {
			result, err := s.work.client.Execute(statement)
			if result != nil {
				result.Close()
			}
			return err
		}
		defer func() {
			if !s.closed.Load() {
				if err := execute("UNLOCK TABLES"); err != nil {
					s.Close()
					if opErr == nil {
						opErr = err
						verified = false
					}
				}
			}
		}()
		if err := execute("LOCK TABLES " + qualified + " WRITE WAIT 5"); err != nil {
			return err
		}
		fresh, err := s.readMariaDBStructure(b.Target, s.readStructureFacts)
		if err != nil || fresh.Fingerprint != b.Fingerprint {
			return guard("The reviewed RANGE table changed or complete native metadata could not be observed under its write lock.")
		}
		ids, err := s.readRangeTailIdentity(fresh, layout)
		if err != nil || !reflect.DeepEqual(ids, e.Physical) {
			return guard("The original InnoDB partition dictionary identities could not be retained.")
		}
		oldRows, err := s.captureMariaDBPartitionRows(fresh)
		if err != nil || ctx.Err() != nil {
			return guard("Exact bounded per-partition rows could not be captured before native ALTER dispatch.")
		}
		run := func() error {
			if progress != nil {
				progress(0, "running")
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			dispatched = true
			return execute(sql)
		}
		if s.structureExecuteOverride != nil {
			err = s.structureExecuteOverride(run)
		} else {
			err = run()
		}
		if err != nil {
			var native *wire.MyError
			if errors.As(err, &native) && !s.closed.Load() {
				current, e := s.readMariaDBStructure(b.Target, s.readStructureFacts)
				changedAfterError = e != nil || current.Fingerprint != fresh.Fingerprint
			}
			return err
		}
		acknowledged = true
		if progress != nil {
			progress(0, "acknowledged")
		}
		after, err := s.readMariaDBStructure(b.Target, s.readStructureFacts)
		if err != nil || !mariaDBRangeTailPreserved(fresh, after, added) {
			return guard(proofFailed)
		}
		afterLayout, _ := retainedMariaDBRangeLayout(after)
		afterIDs, err := s.readRangeTailIdentity(after, afterLayout)
		if err != nil || len(afterIDs) != len(ids)+1 {
			return guard(proofFailed)
		}
		delete(afterIDs, added.Name)
		if !reflect.DeepEqual(ids, afterIDs) {
			return guard(proofFailed)
		}
		afterRows, err := s.captureMariaDBPartitionRows(after)
		if err != nil || afterRows[added.Name] == nil || len(afterRows[added.Name].rows) != 0 {
			return guard(proofFailed)
		}
		for partition, rows := range oldRows {
			if !rows.preserved(afterRows[partition]) {
				return guard(proofFailed)
			}
		}
		verified = true
		return nil
	})
	switch {
	case acknowledged && verified:
		return tableedit.Execution{State: "applied"}
	case acknowledged:
		return tableedit.Execution{State: "applied", Message: proofFailed}
	case !dispatched:
		return tableedit.Execution{State: "notStarted", Message: "MariaDB sent no ALTER. The current native lock, catalog or row evidence could not satisfy the reviewed prerequisites."}
	case changedAfterError || response.OutcomeUnknown || !response.Connected:
		return tableedit.Execution{State: "unknown", Message: "The reviewed ALTER may have been applied. Reconcile without retrying."}
	default:
		return tableedit.Execution{State: "failed", Message: "MariaDB rejected the reviewed ALTER (SQLSTATE " + response.SQLState + "). No retry was performed."}
	}
}
