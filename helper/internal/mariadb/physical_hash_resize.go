package mariadb

import (
	"context"
	"encoding/hex"
	"encoding/json"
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

const mariaDBHashResizeMaximum = 8

var errMariaDBHashResize = errors.New("HASH resize requires an ordinary independent InnoDB table with two to eight default HASH partitions on its signed integer primary key.")

type mariaDBHashLayout struct {
	Column string
	Count  int
}

func (l mariaDBHashLayout) partitions() mariaDBRangeLayout {
	result := mariaDBRangeLayout{Column: l.Column}
	for i := range l.Count {
		result.Partitions = append(result.Partitions, mariaDBRangePartition{Name: "p" + strconv.Itoa(i)})
	}
	return result
}

func mariaDBHashSource(b tableedit.Baseline) (mariaDBHashLayout, mariaDBNativeDefinition, bool) {
	var layout mariaDBHashLayout
	var native mariaDBNativeDefinition
	if b.Advanced == nil || !slices.Equal(b.Advanced.Kinds, []string{"mariaDBPartitions"}) || b.Facts == nil ||
		!reflect.DeepEqual(b.Facts.Table.Kind, sc.Known("partitioned")) {
		return layout, native, false
	}
	plain, known := mariaDBFiniteRangePlainFacts(b)
	if !known {
		return layout, native, false
	}
	source := b
	source.Facts, source.Advanced = &plain, nil
	column, valid := mariaDBFiniteRangeSourceKey(source)
	mode := mariaDBStructureMode(b)
	native, parsed := mariaDBNativeStructure(b.NativeDefinition, mode, b.Target.Table)
	if !valid || !parsed {
		return layout, native, false
	}
	for n := 2; n <= mariaDBHashResizeMaximum; n++ {
		tokens, ok := mariaIndexMetadataTokens("PARTITION BY HASH ("+QuoteIdentifier(column)+") PARTITIONS "+strconv.Itoa(n), mode, 0)
		if !ok || len(tokens) > len(native.suffix) {
			continue
		}
		cut := len(native.suffix) - len(tokens)
		if slices.Equal(native.suffix[cut:], mariaDBNativeTokens(tokens)) {
			native.suffix = native.suffix[:cut]
			return mariaDBHashLayout{Column: column, Count: n}, native, true
		}
	}
	return layout, native, false
}

func (s *Session) readMariaDBHashDictionary(b tableedit.Baseline, l mariaDBHashLayout) (map[string]mariaDBPartitionIdentity, error) {
	r, err := s.work.client.Execute(`SELECT PARTITION_NAME,CAST(PARTITION_ORDINAL_POSITION AS CHAR),PARTITION_METHOD,PARTITION_EXPRESSION,
PARTITION_DESCRIPTION,SUBPARTITION_NAME,SUBPARTITION_METHOD,TABLESPACE_NAME,NODEGROUP,PARTITION_COMMENT
FROM information_schema.PARTITIONS WHERE BINARY TABLE_SCHEMA=BINARY ? AND BINARY TABLE_NAME=BINARY ? AND PARTITION_NAME IS NOT NULL
ORDER BY PARTITION_ORDINAL_POSITION LIMIT 9`, b.Target.Schema, b.Target.Table)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	if r.RowNumber() != l.Count || r.ColumnNumber() != 10 || r.Warnings != 0 {
		return nil, tableedit.ErrStale
	}
	for i := range l.Count {
		values := r.Values[i]
		for j := 4; j <= 7; j++ {
			if values[j].Type != wire.FieldValueTypeNull {
				return nil, tableedit.ErrUnsupported
			}
		}
		name, e1 := r.GetString(i, 0)
		ordinal, e2 := r.GetString(i, 1)
		method, e3 := r.GetString(i, 2)
		expr, e4 := r.GetString(i, 3)
		group, e5 := r.GetString(i, 8)
		comment, e6 := r.GetString(i, 9)
		if e1 != nil || e2 != nil || e3 != nil || e4 != nil || e5 != nil || e6 != nil ||
			name != "p"+strconv.Itoa(i) || ordinal != strconv.Itoa(i+1) || method != "HASH" ||
			(expr != l.Column && expr != QuoteIdentifier(l.Column)) || group != "default" ||
			comment != "" || values[9].Type == wire.FieldValueTypeNull {
			return nil, tableedit.ErrUnsupported
		}
	}
	return s.readRangeTailIdentity(b, l.partitions())
}

type mariaDBHashResizeEvidence struct {
	Original tableedit.Baseline
	Layout   mariaDBHashLayout
	IDs      map[string]mariaDBPartitionIdentity
}

func mariaDBHashResizeStatement(b tableedit.Baseline, layout mariaDBHashLayout, draft tableedit.PhysicalDraft) (string, error) {
	if !draft.Valid() || draft.Target != b.Target || draft.Intent.Kind != tableedit.MariaDBHashResizeOperation ||
		draft.Intent.Count == layout.Count || draft.Intent.Count > mariaDBHashResizeMaximum {
		return "", errMariaDBHashResize
	}
	count := draft.Intent.Count - layout.Count
	clause := " ADD PARTITION PARTITIONS "
	if count < 0 {
		clause, count = " COALESCE PARTITION ", -count
	}
	return mariaDBDDLPrefix + "ALTER TABLE " + qualifiedRangeExchange(b.Target) + clause + strconv.Itoa(count) + ";", nil
}

func mariaDBHashObject(b tableedit.Baseline, l mariaDBHashLayout, ids map[string]mariaDBPartitionIdentity) tableedit.PhysicalObject {
	o := mariaDBPhysicalObject(b)
	o.Identity = tableedit.Fingerprint(ids)
	o.PartitionMethod, o.PartitionColumns, o.PartitionKeyCount = "hash", []string{l.Column}, 1
	o.Limitations = []string{"Native HASH resize redistributes existing rows and replaces the original partition identities."}
	for i := range l.Count {
		o.Partitions = append(o.Partitions, tableedit.PhysicalPartition{Name: "p" + strconv.Itoa(i), Method: "hash", Description: strconv.Itoa(i + 1)})
	}
	return o
}

func (s *Session) mariaDBHashInspection(ctx context.Context, b tableedit.Baseline, l mariaDBHashLayout) (map[string]mariaDBPartitionIdentity, error) {
	var ids map[string]mariaDBPartitionIdentity
	response := s.executeWith(ctx, protocol.Command{}, func(_ *collector, _ *wire.Result) error {
		if err := s.rangeTailControls(); err == nil {
			ids, err = s.readMariaDBHashDictionary(b, l)
			if err == nil {
				current, err := s.readMariaDBStructure(b.Target, s.readStructureFacts)
				if err == nil && current.Fingerprint == b.Fingerprint {
					check, err := s.readMariaDBHashDictionary(current, l)
					if err == nil && reflect.DeepEqual(check, ids) {
						return nil
					}
				}
			}
		}
		return &adapter.ConnectionError{Category: "validation", Message: errMariaDBHashResize.Error()}
	})
	if response.Type != "query.result" {
		return nil, errMariaDBHashResize
	}
	return ids, nil
}

func (s *Session) prepareMariaDBHashResize(ctx context.Context, draft tableedit.PhysicalDraft) (tableedit.PhysicalPlan, error) {
	b, err := s.StructureLoad(ctx, draft.Target)
	if err != nil {
		return tableedit.PhysicalPlan{}, err
	}
	l, _, ok := mariaDBHashSource(b)
	if !ok {
		return tableedit.PhysicalPlan{}, errMariaDBHashResize
	}
	sql, err := mariaDBHashResizeStatement(b, l, draft)
	if err != nil {
		return tableedit.PhysicalPlan{}, err
	}
	ids, err := s.mariaDBHashInspection(ctx, b, l)
	if err != nil {
		return tableedit.PhysicalPlan{}, err
	}
	e := mariaDBHashResizeEvidence{Original: b, Layout: l, IDs: ids}
	return tableedit.PhysicalPlan{Engine: "mariadb", ServerVersion: b.Facts.ServerVersion, Draft: draft,
		Objects: []tableedit.PhysicalObject{mariaDBHashObject(b, l, ids)}, SQL: []string{sql},
		Evidence: e, EvidenceDigest: tableedit.Fingerprint(e), TransactionMode: "implicitCommit",
		Locking:       "Apply holds an exclusive table WRITE lock during native resize and exact verification.",
		Prerequisites: []string{"An idle standalone MariaDB owner with native defaults, LOCK TABLES and complete InnoDB dictionary access."},
		Risks:         []string{mariaDBDDLRisk, "Reads and writes can block. The bounded proof captures at most 8,192 rows and 2 MiB across the entire table."},
		Consequences: []tableedit.Consequence{{Kind: "partitionLayout", Object: b.Target.Table,
			Message: "Redistribute the existing rows into exactly " + strconv.Itoa(draft.Intent.Count) + " default HASH partitions."}}}, nil
}

func mariaDBHashExpectedRows(rows *mariaDBStructureRows, l mariaDBHashLayout) (map[string]*mariaDBStructureRows, error) {
	key := slices.Index(rows.names, l.Column)
	if key < 0 || rows.counter != nil || l.Count < 2 || l.Count > mariaDBHashResizeMaximum {
		return nil, tableedit.ErrUnsupported
	}
	expected := map[string]*mariaDBStructureRows{}
	for i := range l.Count {
		expected["p"+strconv.Itoa(i)] = &mariaDBStructureRows{names: rows.names, rows: map[string]int{}, lastID: rows.lastID}
	}
	var columns []*string
	for row, copies := range rows.rows {
		if json.Unmarshal([]byte(row), &columns) != nil || key >= len(columns) || columns[key] == nil {
			return nil, tableedit.ErrUnsupported
		}
		encoded, err := hex.DecodeString(*columns[key])
		n, parseErr := strconv.ParseInt(string(encoded), 10, 64)
		if err != nil || parseErr != nil || strconv.FormatInt(n, 10) != string(encoded) {
			return nil, tableedit.ErrUnsupported
		}
		slot := n % int64(l.Count)
		if slot < 0 {
			slot = -slot
		}
		expected["p"+strconv.FormatInt(slot, 10)].rows[row] = copies
	}
	return expected, nil
}

func mariaDBHashDefinitionsPreserved(before, after tableedit.Baseline, expected mariaDBHashLayout) bool {
	_, original, validOriginal := mariaDBHashSource(before)
	current, native, validCurrent := mariaDBHashSource(after)
	if !validOriginal || !validCurrent {
		return false
	}
	a, knownOriginal := mariaDBFiniteRangePlainFacts(before)
	b, knownCurrent := mariaDBFiniteRangePlainFacts(after)
	return knownOriginal && knownCurrent && current == expected &&
		before.Target == after.Target && before.Scope == after.Scope && before.Guard == after.Guard &&
		reflect.DeepEqual(before.Columns, after.Columns) && reflect.DeepEqual(original, native) && reflect.DeepEqual(a, b)
}

func (s *Session) readMariaDBHashResizeState(ctx context.Context, e mariaDBHashResizeEvidence, expected mariaDBHashLayout) (tableedit.Baseline, map[string]mariaDBPartitionIdentity, error) {
	b, err := s.readLockedMariaDBStructure(ctx, e.Original.Target)
	if err != nil || !mariaDBHashDefinitionsPreserved(e.Original, b, expected) {
		return b, nil, tableedit.ErrStale
	}
	ids, err := s.readMariaDBHashDictionary(b, expected)
	return b, ids, err
}

func (s *Session) mariaDBHashInputPartitionsRetired(ids map[string]mariaDBPartitionIdentity) bool {
	if len(ids) < 2 || len(ids) > mariaDBHashResizeMaximum {
		return false
	}
	arguments := make([]any, 0, len(ids))
	for _, identity := range ids {
		if identity.TableID == 0 {
			return false
		}
		arguments = append(arguments, identity.TableID)
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(arguments)), ",")
	result, err := s.work.client.Execute("SELECT TABLE_ID FROM information_schema.INNODB_SYS_TABLES WHERE TABLE_ID IN ("+placeholders+") LIMIT 1", arguments...)
	if err != nil {
		return false
	}
	defer result.Close()
	return result.RowNumber() == 0 && result.ColumnNumber() == 1 && result.Warnings == 0
}

func (s *Session) applyMariaDBHashResize(ctx context.Context, p tableedit.PhysicalPlan, progress func(int, string)) tableedit.Execution {
	ctx, cancel := context.WithTimeout(ctx, ExecuteTimeout)
	defer cancel()
	e, ok := p.Evidence.(mariaDBHashResizeEvidence)
	refusal := tableedit.Execution{State: "notStarted", Message: "The original HASH table or bounded rows could not be verified. No native ALTER was sent."}
	if !ok || p.Engine != "mariadb" || p.EvidenceDigest != tableedit.Fingerprint(e) || len(p.SQL) != 1 {
		return refusal
	}
	sql, err := mariaDBHashResizeStatement(e.Original, e.Layout, p.Draft)
	if err != nil || sql != p.SQL[0] {
		return refusal
	}
	next := mariaDBHashLayout{Column: e.Layout.Column, Count: p.Draft.Intent.Count}
	dispatched, acknowledged, rejected := false, false, false
	var observation *tableedit.PhysicalObject
	conflict := func(message string) error { return &adapter.ConnectionError{Category: "conflict", Message: message} }
	const proofFailed = "MariaDB acknowledged the HASH resize, but exact row routing and rebuilt partition identities could not be verified."
	response := s.executeWith(ctx, protocol.Command{Type: "structure.physical.apply"}, func(_ *collector, _ *wire.Result) error {
		if s.TransactionStatus() != "idle" || s.rangeTailControls() != nil {
			return conflict(refusal.Message)
		}
		if err := s.acquireMariaDBStructureLock(e.Original, false); err != nil {
			return err
		}
		defer func() {
			if !s.releaseMariaDBStructureLock() {
				observation = nil
			}
		}()
		before, ids, err := s.readMariaDBHashResizeState(ctx, e, e.Layout)
		if err != nil || before.Fingerprint != e.Original.Fingerprint || !reflect.DeepEqual(ids, e.IDs) {
			return conflict(refusal.Message)
		}
		rows, err := s.captureMariaDBFiniteRangeSourceRows(before, e.Layout.partitions())
		if err != nil {
			return conflict(refusal.Message)
		}
		expected, err := mariaDBHashExpectedRows(rows, next)
		if err != nil {
			return conflict(refusal.Message)
		}
		warnings := false
		run := func() error {
			if progress != nil {
				progress(0, "running")
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			dispatched = true
			r, err := s.work.client.Execute(sql)
			if r != nil {
				warnings = r.Warnings != 0
				r.Close()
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
			if dispatched && ctx.Err() == nil && !s.closed.Load() && errors.As(err, &native) {
				retry, currentIDs, retryErr := s.readMariaDBHashResizeState(ctx, e, e.Layout)
				if retryErr == nil && reflect.DeepEqual(currentIDs, ids) {
					values, err := s.captureMariaDBFiniteRangeSourceRows(retry, e.Layout.partitions())
					rejected = err == nil && rows.preserved(values)
				}
			}
			return err
		}
		acknowledged = true
		if progress != nil {
			progress(0, "acknowledged")
		}
		after, afterIDs, err := s.readMariaDBHashResizeState(ctx, e, next)
		if err != nil || warnings || !s.mariaDBHashInputPartitionsRetired(ids) {
			return conflict(proofFailed)
		}
		rowBudget, byteBudget := mariaDBFiniteRangeRowLimit, mariaDBFiniteRangeByteLimit
		for name, wanted := range expected {
			actual, err := s.captureMariaDBStructureRowsForPartition(after, name, rowBudget, byteBudget)
			if err != nil || !wanted.preserved(actual) {
				return conflict(proofFailed)
			}
			for row, copies := range actual.rows {
				rowBudget -= copies
				byteBudget -= len(row) * copies
			}
		}
		result := mariaDBHashObject(after, next, afterIDs)
		observation = &result
		return nil
	})
	switch {
	case acknowledged && observation != nil:
		return tableedit.Execution{State: "applied", PhysicalObservation: observation}
	case acknowledged:
		return tableedit.Execution{State: "applied", Message: proofFailed}
	case !dispatched:
		return refusal
	case rejected && response.Connected && !response.OutcomeUnknown:
		return tableedit.Execution{State: "failed", Message: "MariaDB rejected the HASH resize and retained the exact original table and rows."}
	default:
		return tableedit.Execution{State: "unknown", Message: "The HASH resize acknowledgement is unknown. Reconcile explicitly without retrying."}
	}
}

func (s *Session) observeMariaDBHashResize(ctx context.Context, p tableedit.PhysicalPlan) ([]tableedit.PhysicalObject, error) {
	e, ok := p.Evidence.(mariaDBHashResizeEvidence)
	if !ok || p.EvidenceDigest != tableedit.Fingerprint(e) || !p.Draft.Valid() {
		return nil, tableedit.ErrStale
	}
	var observation *tableedit.PhysicalObject
	response := s.executeWith(ctx, protocol.Command{}, func(_ *collector, _ *wire.Result) error {
		unavailable := &adapter.ConnectionError{Category: "validation", Message: "Current HASH catalog observation is unavailable."}
		if s.TransactionStatus() != "idle" || s.rangeTailControls() != nil {
			return unavailable
		}
		if err := s.acquireMariaDBStructureLock(e.Original, true); err != nil {
			return err
		}
		defer func() {
			if !s.releaseMariaDBStructureLock() {
				observation = nil
			}
		}()
		current, err := s.readLockedMariaDBStructure(ctx, e.Original.Target)
		if err != nil {
			return unavailable
		}
		l, _, ready := mariaDBHashSource(current)
		if !ready || l.Count != e.Layout.Count && l.Count != p.Draft.Intent.Count || !mariaDBHashDefinitionsPreserved(e.Original, current, l) {
			return unavailable
		}
		ids, err := s.readMariaDBHashDictionary(current, l)
		if err != nil || l.Count == e.Layout.Count && !reflect.DeepEqual(ids, e.IDs) ||
			l.Count != e.Layout.Count && !s.mariaDBHashInputPartitionsRetired(e.IDs) {
			return unavailable
		}
		result := mariaDBHashObject(current, l, ids)
		result.Limitations = []string{"Current catalog observation only. It retains the original execution acknowledgement."}
		observation = &result
		return nil
	})
	if response.Type != "query.result" || observation == nil {
		return nil, tableedit.ErrStale
	}
	return []tableedit.PhysicalObject{*observation}, nil
}
