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

const mariaDBRangeTruncateLimitation = "Truncate one selected finite RANGE partition. MariaDB removes its rows permanently and retains the partition name, boundaries and all other partitions."

const mariaDBRangeTailDropLimitation = "Only the empty final partition may be removed. Apply confirms emptiness while holding an exclusive table write lock and verifies every remaining boundary, dictionary identity and bounded row witness."

func mariaDBRangeTailCanDrop(b tableedit.Baseline, layout mariaDBRangeLayout) bool {
	if len(layout.Partitions) < 2 {
		return false
	}
	for _, deps := range b.Facts.Dependents {
		if len(deps) != 0 {
			return false
		}
	}
	return true
}

func mariaDBRangeTailSQL(b tableedit.Baseline, layout mariaDBRangeLayout, d tableedit.PhysicalDraft) (string, mariaDBRangePartition, error) {
	if !d.Valid() || d.Target != b.Target {
		return "", mariaDBRangePartition{}, tableedit.ErrUnsupported
	}
	alter := mariaDBDDLPrefix + "ALTER TABLE " + QuoteIdentifier(b.Target.Schema) + "." + QuoteIdentifier(b.Target.Table)
	if d.Intent.Kind == tableedit.MariaDBRangeTailSplitOperation {
		children, err := mariaDBRangeTailSplitPartitions(b, layout, d.Intent)
		if err != nil {
			return "", mariaDBRangePartition{}, err
		}
		tail := layout.Partitions[len(layout.Partitions)-1]
		return alter + " REORGANIZE PARTITION " + QuoteIdentifier(tail.Name) + " INTO (" +
			mariaDBRangeTailClause(children[0]) + ", " + mariaDBRangeTailClause(children[1]) + ");", tail, nil
	}
	if d.Intent.Kind == tableedit.MariaDBRangeTailDropOperation {
		if !mariaDBRangeTailCanDrop(b, layout) {
			return "", mariaDBRangePartition{}, tableedit.ErrUnsupported
		}
		tail := layout.Partitions[len(layout.Partitions)-1]
		if d.Intent.Partitions[0] != tail.Name {
			return "", mariaDBRangePartition{}, errors.New("Select the exact name of the current final RANGE partition.")
		}
		return alter + " DROP PARTITION " + QuoteIdentifier(tail.Name) + ";", tail, nil
	}
	if d.Intent.Kind == tableedit.MariaDBRangeInteriorDropOperation {
		i := mariaDBRangeInteriorDropIndex(b, layout, d.Intent.Partitions[0])
		if i < 0 {
			return "", mariaDBRangePartition{}, errors.New("Select one interior partition in a fully observed finite RANGE layout without dependent objects, triggers or AUTO_INCREMENT.")
		}
		partition := layout.Partitions[i]
		return alter + " DROP PARTITION " + QuoteIdentifier(partition.Name) + ";", partition, nil
	}
	if d.Intent.Kind == tableedit.MariaDBRangeTruncateOperation {
		if !mariaDBRangeTailCanDrop(b, layout) {
			return "", mariaDBRangePartition{}, tableedit.ErrUnsupported
		}
		i := slices.IndexFunc(layout.Partitions, func(p mariaDBRangePartition) bool {
			return p.Name == d.Intent.Partitions[0]
		})
		if i < 0 {
			return "", mariaDBRangePartition{}, errors.New("Select one exact name in the reviewed finite RANGE layout.")
		}
		partition := layout.Partitions[i]
		return alter + " TRUNCATE PARTITION " + QuoteIdentifier(partition.Name) + ";", partition, nil
	}
	if d.Intent.Kind != tableedit.MariaDBRangeTailOperation || len(layout.Partitions) == 0 || len(layout.Partitions) >= mariaDBRangePartitionLimit {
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
	return alter + " ADD PARTITION (" + mariaDBRangeTailClause(partition) + ");", partition, nil
}

func (s *Session) rangeTailControls() error {
	r, err := s.work.client.Execute("SELECT @@SESSION.alter_algorithm,@@SESSION.autocommit,@@SESSION.innodb_table_locks,@@GLOBAL.wsrep_provider,@@GLOBAL.innodb_force_recovery")
	if err != nil {
		return err
	}
	defer r.Close()
	if r.RowNumber() != 1 || r.ColumnNumber() != 5 || r.Warnings != 0 {
		return tableedit.ErrUnsupported
	}
	for i, want := range []string{"DEFAULT", "1", "1", "none", "0"} {
		value, err := r.GetString(0, i)
		if err != nil || value != want {
			return errors.New("RANGE tail operations require native defaults, active InnoDB table locking and a standalone MariaDB server in normal mode.")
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
	if r.RowNumber() != len(layout.Partitions) || r.ColumnNumber() != 3 || r.Warnings != 0 {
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
		return nil, errors.New("RANGE tail operations require already active native defaults, standalone InnoDB and direct native partition dictionary access.")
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
	object := mariaDBRangeTailObject(b, layout)
	effect := "Adds one initially empty tail partition. Existing integer ranges and native partition identities must remain unchanged. The new partition extends the existing exclusive cutoff of " + layout.Partitions[len(layout.Partitions)-1].UpperBound + " to an exclusive upper bound of " + partition.UpperBound + "."
	if d.Intent.Kind == tableedit.MariaDBRangeTailDropOperation {
		object.Limitations = []string{mariaDBRangeTailDropLimitation}
		effect = "Removes only the empty final partition and lowers the exclusive table cutoff from " + partition.UpperBound +
			" to " + layout.Partitions[len(layout.Partitions)-2].UpperBound + ". Future values outside the remaining ranges will be rejected."
	}
	if d.Intent.Kind == tableedit.MariaDBRangeTailSplitOperation {
		object.Limitations = []string{mariaDBRangeTailSplitLimitation}
		children := d.Intent.Definitions
		effect = "Splits " + partition.Name + " at exclusive boundary " + *children[0].Bound.To[0].Value +
			". Native reorganization can move existing rows between the new partitions. The exclusive table cutoff stays at " + partition.UpperBound + "."
	}
	kind := "partitionLayout"
	if d.Intent.Kind == tableedit.MariaDBRangeTruncateOperation {
		object.Identity = tableedit.Fingerprint(ids)
		object.Limitations = []string{mariaDBRangeTruncateLimitation}
		effect = "Permanently removes all rows from " + partition.Name + ". The existing ranges and every other partition are retained."
		kind = "dataLoss"
	}
	if d.Intent.Kind == tableedit.MariaDBRangeInteriorDropOperation {
		i := mariaDBRangeInteriorDropIndex(b, layout, partition.Name)
		object.Identity = tableedit.Fingerprint(ids)
		object.Limitations = []string{mariaDBRangeInteriorDropLimitation}
		effect = "Permanently discards every row in " + partition.Name + " and removes its boundary. Future values from " +
			layout.Partitions[i-1].UpperBound + " inclusive to " + partition.UpperBound + " exclusive route to " +
			layout.Partitions[i+1].Name + ". The exclusive table cutoff remains " + layout.Partitions[len(layout.Partitions)-1].UpperBound + "."
		kind = "dataLoss"
	}
	return tableedit.PhysicalPlan{Engine: "mariadb", ServerVersion: b.Facts.ServerVersion, Draft: d, Objects: []tableedit.PhysicalObject{object},
		SQL: []string{sql}, Evidence: evidence, EvidenceDigest: tableedit.Fingerprint(evidence), TransactionMode: "implicitCommit",
		Locking:       "Apply holds an exclusive WRITE table lock during the bounded row and partition checks. Each lock acquisition waits at most five seconds. MariaDB chooses the ALTER algorithm and lock level using its native defaults.",
		Prerequisites: []string{"An idle dedicated session on standalone MariaDB, native defaults, SELECT, ALTER, LOCK TABLES and complete catalog and InnoDB dictionary access are required."},
		Risks:         []string{mariaDBDDLRisk, "Preview reads catalogs only. Apply reads the existing partitions under an exclusive table lock and can block reads and writes. Proof is limited to 8,192 rows and 2 MiB per partition. No automatic retry is performed."},
		Consequences: []tableedit.Consequence{{Kind: kind, Object: partition.Name,
			Message: effect}}}, nil
}

func mariaDBRangeTailPreserved(before, after tableedit.Baseline, added mariaDBRangePartition) bool {
	b, bok := mariaDBPhysicalRangeLayout(before)
	a, aok := mariaDBPhysicalRangeLayout(after)
	if !bok || !aok || a.Column != b.Column || len(a.Partitions) != len(b.Partitions)+1 ||
		!reflect.DeepEqual(b.Partitions, a.Partitions[:len(b.Partitions)]) || !reflect.DeepEqual(added, a.Partitions[len(b.Partitions)]) {
		return false
	}
	return mariaDBRangePhysicalDefinitionPreserved(before, after, b, a)
}

func mariaDBRangePhysicalDefinitionPreserved(before, after tableedit.Baseline, b, a mariaDBRangeLayout) bool {
	if a.Column != b.Column || before.Target != after.Target || before.Scope != after.Scope || before.Guard != after.Guard ||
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
	sql, tail, err := mariaDBRangeTailSQL(b, layout, p.Draft)
	if !ok || err != nil || p.SQL[0] != sql {
		return invalid
	}
	removing := p.Draft.Intent.Kind == tableedit.MariaDBRangeTailDropOperation
	splitting := p.Draft.Intent.Kind == tableedit.MariaDBRangeTailSplitOperation
	truncating := p.Draft.Intent.Kind == tableedit.MariaDBRangeTruncateOperation
	droppingInterior := p.Draft.Intent.Kind == tableedit.MariaDBRangeInteriorDropOperation
	dataLoss := truncating || droppingInterior
	requiresLockedObservation := removing || splitting || dataLoss
	var children [2]mariaDBRangePartition
	if splitting {
		children, err = mariaDBRangeTailSplitPartitions(b, layout, p.Draft.Intent)
		if err != nil {
			return invalid
		}
	}
	qualified := QuoteIdentifier(b.Target.Schema) + "." + QuoteIdentifier(b.Target.Table)
	var refusalMessage string
	var observation *tableedit.PhysicalObject
	dispatched, acknowledged, changedAfterError, verified := false, false, false, false
	const proofFailed = "MariaDB acknowledged the ALTER, but preservation of the reviewed layout, original native partition identities or exact rows could not be verified. Reconcile without retrying."
	guard := func(message string) error {
		if dataLoss && !dispatched {
			refusalMessage = message
		}
		return &adapter.ConnectionError{Category: "conflict", Message: message}
	}
	response := s.executeWith(ctx, protocol.Command{Type: "structure.physical.apply"}, func(_ *collector, _ *wire.Result) (opErr error) {
		if s.TransactionStatus() != "idle" {
			return guard("An idle dedicated MariaDB session is required.")
		}
		if err := s.rangeTailControls(); err != nil {
			if droppingInterior && errors.Is(err, tableedit.ErrUnsupported) {
				return guard("Native defaults and standalone InnoDB write-lock settings are required.")
			}
			return err
		}
		readLocked := func() (tableedit.Baseline, error) {
			if requiresLockedObservation {
				return s.readLockedMariaDBStructure(ctx, b.Target)
			}
			return s.readMariaDBStructure(b.Target, s.readStructureFacts)
		}
		nativeWarnings := false
		execute := func(statement string) error {
			result, err := s.work.client.Execute(statement)
			if result != nil {
				if requiresLockedObservation && statement == sql && result.Warnings != 0 {
					nativeWarnings = true
				}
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
		fresh, err := readLocked()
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
		if removing && (oldRows[tail.Name] == nil || len(oldRows[tail.Name].rows) != 0) {
			refusalMessage = "MariaDB sent no ALTER because the selected final partition was not proven empty under the write lock."
			return guard(refusalMessage)
		}
		if droppingInterior && (oldRows[tail.Name] == nil || len(oldRows[tail.Name].rows) == 0) {
			return guard("MariaDB sent no ALTER because the selected interior partition was not proven populated under the write lock.")
		}
		var childRows [2]*mariaDBStructureRows
		if splitting {
			childRows, err = mariaDBRangeTailRowsForSplit(oldRows[tail.Name], layout.Column, children[0].UpperBound)
			if err != nil {
				refusalMessage = "MariaDB sent no ALTER because exact signed split values could not be proven under the write lock."
				return guard(refusalMessage)
			}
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
			if dispatched && errors.As(err, &native) && !s.closed.Load() {
				current, e := readLocked()
				changedAfterError = e != nil || current.Fingerprint != fresh.Fingerprint
				if requiresLockedObservation && !changedAfterError {
					currentIDs, e := s.readRangeTailIdentity(current, layout)
					changedAfterError = e != nil || !reflect.DeepEqual(currentIDs, ids)
				}
				if dataLoss && !changedAfterError {
					currentRows, e := s.captureMariaDBPartitionRows(current)
					changedAfterError = e != nil || len(currentRows) != len(oldRows)
					for name, rows := range oldRows {
						changedAfterError = changedAfterError || !rows.preserved(currentRows[name])
					}
				}
			}
			return err
		}
		acknowledged = true
		if progress != nil {
			progress(0, "acknowledged")
		}
		after, err := readLocked()
		if err != nil {
			return guard(proofFailed)
		}
		if !splitting && !dataLoss {
			short, long := fresh, after
			if removing {
				short, long = after, fresh
			}
			if !mariaDBRangeTailPreserved(short, long, tail) {
				return guard(proofFailed)
			}
		}
		afterLayout, observedLayout := mariaDBPhysicalRangeLayout(after)
		if !observedLayout || droppingInterior && !mariaDBRangeInteriorDropPreserved(fresh, after, layout, afterLayout, tail.Name) {
			return guard(proofFailed)
		}
		afterIDs, err := s.readRangeTailIdentity(after, afterLayout)
		if err != nil {
			return guard(proofFailed)
		}
		afterRows, err := s.captureMariaDBPartitionRows(after)
		if err != nil {
			return guard(proofFailed)
		}
		if splitting {
			if !mariaDBRangeTailSplitPreserved(fresh, after, layout, afterLayout, tail, children, ids, afterIDs, oldRows, afterRows, childRows) {
				return guard(proofFailed)
			}
			verified = !nativeWarnings
			if verified {
				object := mariaDBRangeTailObject(after, afterLayout)
				object.Limitations = []string{mariaDBRangeTailSplitLimitation}
				observation = &object
			}
			return nil
		}
		var truncatedIdentity string
		if truncating {
			if fresh.Fingerprint != after.Fingerprint || !reflect.DeepEqual(layout, afterLayout) ||
				!mariaDBRangePhysicalDefinitionPreserved(fresh, after, layout, afterLayout) ||
				afterIDs[tail.Name].TableID == 0 || afterRows[tail.Name] == nil || len(afterRows[tail.Name].rows) != 0 {
				return guard(proofFailed)
			}
			for _, original := range ids {
				if afterIDs[tail.Name].TableID == original.TableID {
					return guard(proofFailed)
				}
			}
			truncatedIdentity = tableedit.Fingerprint(afterIDs)
			delete(ids, tail.Name)
			delete(oldRows, tail.Name)
			delete(afterIDs, tail.Name)
			delete(afterRows, tail.Name)
		} else if removing || droppingInterior {
			delete(ids, tail.Name)
			delete(oldRows, tail.Name)
		} else {
			if afterIDs[tail.Name].TableID == 0 || afterRows[tail.Name] == nil || len(afterRows[tail.Name].rows) != 0 {
				return guard(proofFailed)
			}
			delete(afterIDs, tail.Name)
		}
		if !reflect.DeepEqual(ids, afterIDs) || ((removing || dataLoss) && len(oldRows) != len(afterRows)) {
			return guard(proofFailed)
		}
		for partition, rows := range oldRows {
			if !rows.preserved(afterRows[partition]) {
				return guard(proofFailed)
			}
		}
		verified = !nativeWarnings
		if (removing || dataLoss) && verified {
			object := mariaDBRangeTailObject(after, afterLayout)
			limitation := mariaDBRangeTailDropLimitation
			if truncating {
				object.Identity = truncatedIdentity
				limitation = mariaDBRangeTruncateLimitation
			}
			if droppingInterior {
				object.Identity = tableedit.Fingerprint(afterIDs)
				limitation = mariaDBRangeInteriorDropLimitation
			}
			object.Limitations = []string{limitation}
			observation = &object
		}
		return nil
	})
	switch {
	case acknowledged && verified:
		return tableedit.Execution{State: "applied", PhysicalObservation: observation}
	case acknowledged:
		return tableedit.Execution{State: "applied", Message: proofFailed}
	case !dispatched:
		if refusalMessage != "" {
			return tableedit.Execution{State: "notStarted", Message: refusalMessage}
		}
		return tableedit.Execution{State: "notStarted", Message: "MariaDB sent no ALTER. The current native lock, catalog or row evidence could not satisfy the reviewed prerequisites."}
	case changedAfterError || response.OutcomeUnknown || !response.Connected:
		return tableedit.Execution{State: "unknown", Message: "The reviewed ALTER may have been applied. Reconcile without retrying."}
	default:
		return tableedit.Execution{State: "failed", Message: "MariaDB rejected the reviewed ALTER (SQLSTATE " + response.SQLState + "). No retry was performed."}
	}
}
