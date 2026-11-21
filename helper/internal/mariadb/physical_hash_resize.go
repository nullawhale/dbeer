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

const (
	mariaDBDefaultPartitionMaximum = 8
	mariaDBHashMethod              = "HASH"
	mariaDBKeyMethod               = "KEY"
)

func mariaDBDefaultPartitionIntent(kind string) (method string, create bool) {
	switch kind {
	case tableedit.MariaDBHashCreateOperation:
		return mariaDBHashMethod, true
	case tableedit.MariaDBHashResizeOperation:
		return mariaDBHashMethod, false
	case tableedit.MariaDBKeyCreateOperation:
		return mariaDBKeyMethod, true
	case tableedit.MariaDBKeyResizeOperation:
		return mariaDBKeyMethod, false
	default:
		return "", false
	}
}

func mariaDBDefaultPartitionRefusal(method string, create bool) error {
	if create {
		return errors.New("Initial " + method + " partitioning requires an independent ordinary InnoDB table with one signed INT or BIGINT primary key, native defaults, and its original unpartitioned dictionary identity.")
	}
	return errors.New(method + " resize requires an ordinary independent InnoDB table with two to eight default " + method + " partitions on its signed integer primary key.")
}

type mariaDBDefaultPartitionLayout struct {
	Method string
	Column string
	Count  int
}

func (l mariaDBDefaultPartitionLayout) partitions() mariaDBRangeLayout {
	result := mariaDBRangeLayout{Column: l.Column}
	for i := range l.Count {
		result.Partitions = append(result.Partitions, mariaDBRangePartition{Name: "p" + strconv.Itoa(i)})
	}
	return result
}

func mariaDBDefaultPartitionSource(b tableedit.Baseline, method string) (mariaDBDefaultPartitionLayout, mariaDBNativeDefinition, bool) {
	var layout mariaDBDefaultPartitionLayout
	var native mariaDBNativeDefinition
	if method != mariaDBHashMethod && method != mariaDBKeyMethod {
		return layout, native, false
	}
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
	for n := 2; n <= mariaDBDefaultPartitionMaximum; n++ {
		tokens, ok := mariaIndexMetadataTokens("PARTITION BY "+method+" ("+QuoteIdentifier(column)+") PARTITIONS "+strconv.Itoa(n), mode, 0)
		if !ok || len(tokens) > len(native.suffix) {
			continue
		}
		cut := len(native.suffix) - len(tokens)
		if slices.Equal(native.suffix[cut:], mariaDBNativeTokens(tokens)) {
			native.suffix = native.suffix[:cut]
			return mariaDBDefaultPartitionLayout{Method: method, Column: column, Count: n}, native, true
		}
	}
	return layout, native, false
}

func (s *Session) readMariaDBDefaultPartitionDictionary(b tableedit.Baseline, l mariaDBDefaultPartitionLayout) (map[string]mariaDBPartitionIdentity, error) {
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
			name != "p"+strconv.Itoa(i) || ordinal != strconv.Itoa(i+1) || method != l.Method ||
			(expr != l.Column && expr != QuoteIdentifier(l.Column)) || group != "default" ||
			comment != "" || values[9].Type == wire.FieldValueTypeNull {
			return nil, tableedit.ErrUnsupported
		}
	}
	return s.readRangeTailIdentity(b, l.partitions())
}

type mariaDBDefaultPartitionEvidence struct {
	Original tableedit.Baseline
	Layout   mariaDBDefaultPartitionLayout
	IDs      map[string]mariaDBPartitionIdentity
}

func (e mariaDBDefaultPartitionEvidence) digest() string {
	if e.Layout.Count == 0 {
		return tableedit.Fingerprint([]any{e, e.Original.NativeTargetID})
	}
	return tableedit.Fingerprint(e)
}

func mariaDBDefaultPartitionResizeStatement(b tableedit.Baseline, layout mariaDBDefaultPartitionLayout, draft tableedit.PhysicalDraft) (string, error) {
	method, create := mariaDBDefaultPartitionIntent(draft.Intent.Kind)
	if method == "" || create || method != layout.Method || !draft.Valid() || draft.Target != b.Target ||
		draft.Intent.Count == layout.Count || layout.Count < 2 || layout.Count > mariaDBDefaultPartitionMaximum {
		return "", tableedit.ErrUnsupported
	}
	count := draft.Intent.Count - layout.Count
	clause := " ADD PARTITION PARTITIONS "
	if count < 0 {
		clause, count = " COALESCE PARTITION ", -count
	}
	return mariaDBDDLPrefix + "ALTER TABLE " + qualifiedRangeExchange(b.Target) + clause + strconv.Itoa(count) + ";", nil
}

func mariaDBDefaultPartitionObject(b tableedit.Baseline, l mariaDBDefaultPartitionLayout, ids map[string]mariaDBPartitionIdentity) tableedit.PhysicalObject {
	o := mariaDBPhysicalObject(b)
	o.Identity = tableedit.Fingerprint(ids)
	o.PartitionMethod, o.PartitionColumns, o.PartitionKeyCount = strings.ToLower(l.Method), []string{l.Column}, 1
	o.Limitations = []string{"Native " + l.Method + " resize redistributes existing rows and replaces the original partition identities."}
	if l.Method == mariaDBKeyMethod {
		o.Limitations = append(o.Limitations, mariaDBKeyPlacementScope)
	}
	for i := range l.Count {
		o.Partitions = append(o.Partitions, tableedit.PhysicalPartition{Name: "p" + strconv.Itoa(i), Method: o.PartitionMethod, Description: strconv.Itoa(i + 1)})
	}
	return o
}

func (s *Session) mariaDBDefaultPartitionInspection(ctx context.Context, b tableedit.Baseline, l mariaDBDefaultPartitionLayout) (map[string]mariaDBPartitionIdentity, error) {
	refusal := mariaDBDefaultPartitionRefusal(l.Method, l.Count == 0)
	var ids map[string]mariaDBPartitionIdentity
	response := s.executeWith(ctx, protocol.Command{}, func(_ *collector, _ *wire.Result) error {
		if err := s.rangeTailControls(); err == nil {
			ids, err = s.readMariaDBDefaultPartitionIdentity(b, l)
			if err == nil {
				current, err := s.readMariaDBStructure(b.Target, s.readStructureFacts)
				if err == nil && current.Fingerprint == b.Fingerprint {
					// The direct metadata read does not attach an expected table dictionary ID.
					check, err := s.readMariaDBDefaultPartitionIdentity(b, l)
					if err == nil && reflect.DeepEqual(check, ids) {
						return nil
					}
				}
			}
		}
		return &adapter.ConnectionError{Category: "validation", Message: refusal.Error()}
	})
	if response.Type != "query.result" {
		return nil, refusal
	}
	return ids, nil
}

func (s *Session) prepareMariaDBDefaultPartitionResize(ctx context.Context, draft tableedit.PhysicalDraft, method string) (tableedit.PhysicalPlan, error) {
	b, err := s.StructureLoad(ctx, draft.Target)
	if err != nil {
		return tableedit.PhysicalPlan{}, err
	}
	l, _, ok := mariaDBDefaultPartitionSource(b, method)
	if !ok {
		return tableedit.PhysicalPlan{}, mariaDBDefaultPartitionRefusal(method, false)
	}
	sql, err := mariaDBDefaultPartitionResizeStatement(b, l, draft)
	if err != nil {
		return tableedit.PhysicalPlan{}, err
	}
	ids, err := s.mariaDBDefaultPartitionInspection(ctx, b, l)
	if err != nil {
		return tableedit.PhysicalPlan{}, err
	}
	e := mariaDBDefaultPartitionEvidence{Original: b, Layout: l, IDs: ids}
	risks := []string{mariaDBDDLRisk, "Reads and writes can block. The bounded proof captures at most 8,192 rows and 2 MiB across the entire table."}
	if method == mariaDBKeyMethod {
		risks = append(risks, mariaDBKeyPlacementScope)
	}
	return tableedit.PhysicalPlan{Engine: "mariadb", ServerVersion: b.Facts.ServerVersion, Draft: draft,
		Objects: []tableedit.PhysicalObject{mariaDBDefaultPartitionObject(b, l, ids)}, SQL: []string{sql},
		Evidence: e, EvidenceDigest: e.digest(), TransactionMode: "implicitCommit",
		Locking:       "Apply holds an exclusive table WRITE lock during native resize and exact verification.",
		Prerequisites: []string{"An idle standalone MariaDB owner with native defaults, LOCK TABLES and complete InnoDB dictionary access."},
		Risks:         risks,
		Consequences: []tableedit.Consequence{{Kind: "partitionLayout", Object: b.Target.Table,
			Message: "Redistribute the existing rows into exactly " + strconv.Itoa(draft.Intent.Count) + " default " + method + " partitions."}}}, nil
}

func mariaDBHashExpectedRows(rows *mariaDBStructureRows, l mariaDBDefaultPartitionLayout) (map[string]*mariaDBStructureRows, error) {
	key := slices.Index(rows.names, l.Column)
	if l.Method != mariaDBHashMethod || key < 0 || rows.counter != nil || l.Count < 2 || l.Count > mariaDBDefaultPartitionMaximum {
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

// Both transitions compare the partition-independent native definition and complete typed facts.
func mariaDBDefaultPartitionDefinition(b tableedit.Baseline, method string) (mariaDBNativeDefinition, tableedit.Facts, bool) {
	if b.Advanced == nil {
		if _, ready := mariaDBFiniteRangeSourceKey(b); !ready {
			return mariaDBNativeDefinition{}, tableedit.Facts{}, false
		}
		native, valid := mariaDBNativeStructure(b.NativeDefinition, mariaDBStructureMode(b), b.Target.Table)
		return native, *b.Facts, valid
	}
	_, native, parsed := mariaDBDefaultPartitionSource(b, method)
	if !parsed {
		return mariaDBNativeDefinition{}, tableedit.Facts{}, false
	}
	facts, known := mariaDBFiniteRangePlainFacts(b)
	return native, facts, known
}

func mariaDBDefaultPartitionDefinitionsPreserved(before, after tableedit.Baseline, expected mariaDBDefaultPartitionLayout) bool {
	original, facts, valid := mariaDBDefaultPartitionDefinition(before, expected.Method)
	current, native, ready := mariaDBDefaultPartitionSource(after, expected.Method)
	if !valid || !ready || current != expected {
		return false
	}
	plain, known := mariaDBFiniteRangePlainFacts(after)
	// Initial conversion adds the partitioned CREATE_OPTIONS marker and changes display-only authoring candidates.
	if before.Advanced != nil && (before.Guard != after.Guard || !reflect.DeepEqual(before.Columns, after.Columns)) {
		return false
	}
	return known && before.Target == after.Target && before.Scope == after.Scope &&
		reflect.DeepEqual(original, native) && reflect.DeepEqual(facts, plain)
}

func (s *Session) readMariaDBDefaultPartitionIdentity(b tableedit.Baseline, l mariaDBDefaultPartitionLayout) (map[string]mariaDBPartitionIdentity, error) {
	if l.Count != 0 {
		return s.readMariaDBDefaultPartitionDictionary(b, l)
	}
	id, err := s.readMariaDBTableIdentity(b.Target)
	if err != nil || b.NativeTargetID == "" || id != b.NativeTargetID {
		return nil, tableedit.ErrStale
	}
	return s.readRangeTailIdentity(b, l.partitions())
}

func (s *Session) mariaDBDefaultPartitionStateIdentity(b tableedit.Baseline, e mariaDBDefaultPartitionEvidence, expected mariaDBDefaultPartitionLayout) (map[string]mariaDBPartitionIdentity, error) {
	if expected.Count == 0 {
		if expected != e.Layout || b.Target != e.Original.Target || b.Fingerprint != e.Original.Fingerprint {
			return nil, tableedit.ErrStale
		}
		return s.readMariaDBDefaultPartitionIdentity(e.Original, expected)
	}
	if !mariaDBDefaultPartitionDefinitionsPreserved(e.Original, b, expected) {
		return nil, tableedit.ErrStale
	}
	return s.readMariaDBDefaultPartitionIdentity(b, expected)
}

func (s *Session) readMariaDBDefaultPartitionState(ctx context.Context, e mariaDBDefaultPartitionEvidence, expected mariaDBDefaultPartitionLayout) (tableedit.Baseline, map[string]mariaDBPartitionIdentity, error) {
	b, err := s.readLockedMariaDBStructure(ctx, e.Original.Target)
	if err != nil {
		return b, nil, err
	}
	ids, err := s.mariaDBDefaultPartitionStateIdentity(b, e, expected)
	return b, ids, err
}

func (s *Session) captureMariaDBDefaultPartitionSourceRows(b tableedit.Baseline, l mariaDBDefaultPartitionLayout) (*mariaDBStructureRows, error) {
	if l.Count == 0 {
		return s.captureMariaDBStructureRowsForPartition(b, "", mariaDBFiniteRangeRowLimit, mariaDBFiniteRangeByteLimit)
	}
	return s.captureMariaDBFiniteRangeSourceRows(b, l.partitions())
}

func (s *Session) mariaDBDefaultPartitionRowsPreserved(after tableedit.Baseline, layout mariaDBDefaultPartitionLayout, rows *mariaDBStructureRows, expected map[string]*mariaDBStructureRows) bool {
	if layout.Method == mariaDBKeyMethod {
		actual, err := s.captureMariaDBDefaultPartitionSourceRows(after, layout)
		return err == nil && rows.preserved(actual)
	}
	if layout.Method != mariaDBHashMethod || len(expected) != layout.Count {
		return false
	}
	rowBudget, byteBudget := mariaDBFiniteRangeRowLimit, mariaDBFiniteRangeByteLimit
	for name, wanted := range expected {
		actual, err := s.captureMariaDBStructureRowsForPartition(after, name, rowBudget, byteBudget)
		if err != nil || !wanted.preserved(actual) {
			return false
		}
		for row, copies := range actual.rows {
			rowBudget -= copies
			byteBudget -= len(row) * copies
		}
	}
	return true
}

func (s *Session) mariaDBDefaultPartitionInputRetired(e mariaDBDefaultPartitionEvidence, current map[string]mariaDBPartitionIdentity) bool {
	if e.Layout.Count == 0 {
		return s.mariaDBFiniteRangeOriginalRetired(e.Original, current)
	}
	return s.mariaDBDefaultPartitionIDsRetired(e.IDs)
}

func (s *Session) mariaDBDefaultPartitionIDsRetired(ids map[string]mariaDBPartitionIdentity) bool {
	if len(ids) < 2 || len(ids) > mariaDBDefaultPartitionMaximum {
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

func (s *Session) applyMariaDBDefaultPartitionChange(ctx context.Context, p tableedit.PhysicalPlan, progress func(int, string)) tableedit.Execution {
	ctx, cancel := context.WithTimeout(ctx, ExecuteTimeout)
	defer cancel()
	e, ok := p.Evidence.(mariaDBDefaultPartitionEvidence)
	method, create := mariaDBDefaultPartitionIntent(p.Draft.Intent.Kind)
	operation, source := method+" resize", "original "+method+" table"
	if create {
		operation, source = "initial "+method+" conversion", "original unpartitioned table"
	}
	refusal := tableedit.Execution{State: "notStarted", Message: "The " + source + " or bounded rows could not be verified. No native ALTER was sent."}
	if !ok || p.Engine != "mariadb" || p.EvidenceDigest != e.digest() || len(e.IDs) != e.Layout.Count || len(p.SQL) != 1 {
		return refusal
	}
	sql, err := e.statement(p.Draft)
	if err != nil || sql != p.SQL[0] {
		return refusal
	}
	next := mariaDBDefaultPartitionLayout{Method: e.Layout.Method, Column: e.Layout.Column, Count: p.Draft.Intent.Count}
	dispatched, acknowledged, rejected := false, false, false
	var observation *tableedit.PhysicalObject
	conflict := func(message string) error { return &adapter.ConnectionError{Category: "conflict", Message: message} }
	rowProof := "exact row routing"
	if method == mariaDBKeyMethod {
		rowProof = "exact retained rows across the resulting partitions"
	}
	proofFailed := "MariaDB acknowledged the " + operation + ", but " + rowProof + " and rebuilt partition identities could not be verified."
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
		before, ids, err := s.readMariaDBDefaultPartitionState(ctx, e, e.Layout)
		if err != nil || before.Fingerprint != e.Original.Fingerprint || !reflect.DeepEqual(ids, e.IDs) {
			return conflict(refusal.Message)
		}
		rows, err := s.captureMariaDBDefaultPartitionSourceRows(before, e.Layout)
		if err != nil {
			return conflict(refusal.Message)
		}
		var expected map[string]*mariaDBStructureRows
		if method == mariaDBHashMethod {
			expected, err = mariaDBHashExpectedRows(rows, next)
			if err != nil {
				return conflict(refusal.Message)
			}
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
			warnings = r == nil || r.Warnings != 0
			if r != nil {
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
				retry, currentIDs, retryErr := s.readMariaDBDefaultPartitionState(ctx, e, e.Layout)
				if retryErr == nil && retry.Fingerprint == before.Fingerprint && reflect.DeepEqual(currentIDs, ids) {
					values, err := s.captureMariaDBDefaultPartitionSourceRows(retry, e.Layout)
					rejected = err == nil && rows.preserved(values)
				}
			}
			return err
		}
		acknowledged = true
		if progress != nil {
			progress(0, "acknowledged")
		}
		after, afterIDs, err := s.readMariaDBDefaultPartitionState(ctx, e, next)
		if err != nil || warnings || !s.mariaDBDefaultPartitionInputRetired(e, afterIDs) {
			return conflict(proofFailed)
		}
		if !s.mariaDBDefaultPartitionRowsPreserved(after, next, rows, expected) {
			return conflict(proofFailed)
		}
		result := mariaDBDefaultPartitionObject(after, next, afterIDs)
		if e.Layout.Count == 0 {
			result.Limitations = []string{"The original ordinary InnoDB identity was replaced by the verified default " + method + " partitions."}
			if method == mariaDBKeyMethod {
				result.Limitations = append(result.Limitations, mariaDBKeyPlacementScope)
			}
		}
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
		return tableedit.Execution{State: "failed", Message: "MariaDB rejected the " + operation + " and retained the exact original table and rows."}
	default:
		return tableedit.Execution{State: "unknown", Message: "The " + operation + " acknowledgement is unknown. Reconcile explicitly without retrying."}
	}
}

func (s *Session) observeMariaDBDefaultPartitionChange(ctx context.Context, p tableedit.PhysicalPlan) ([]tableedit.PhysicalObject, error) {
	e, ok := p.Evidence.(mariaDBDefaultPartitionEvidence)
	if !ok || p.Engine != "mariadb" || p.EvidenceDigest != e.digest() || len(e.IDs) != e.Layout.Count || len(p.SQL) != 1 {
		return nil, tableedit.ErrStale
	}
	if sql, err := e.statement(p.Draft); err != nil || sql != p.SQL[0] {
		return nil, tableedit.ErrStale
	}
	next := mariaDBDefaultPartitionLayout{Method: e.Layout.Method, Column: e.Layout.Column, Count: p.Draft.Intent.Count}
	var observation *tableedit.PhysicalObject
	response := s.executeWith(ctx, protocol.Command{}, func(_ *collector, _ *wire.Result) error {
		unavailable := &adapter.ConnectionError{Category: "validation", Message: "Current " + e.Layout.Method + " catalog observation is unavailable."}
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
		l := mariaDBDefaultPartitionLayout{Method: e.Layout.Method, Column: e.Layout.Column}
		if current.Advanced != nil {
			var ready bool
			l, _, ready = mariaDBDefaultPartitionSource(current, e.Layout.Method)
			if !ready {
				return unavailable
			}
		}
		if l != e.Layout && l != next {
			return unavailable
		}
		ids, err := s.mariaDBDefaultPartitionStateIdentity(current, e, l)
		if err != nil || l == e.Layout && (current.Fingerprint != e.Original.Fingerprint || !reflect.DeepEqual(ids, e.IDs)) ||
			l == next && !s.mariaDBDefaultPartitionInputRetired(e, ids) {
			return unavailable
		}
		var result tableedit.PhysicalObject
		if l.Count == 0 {
			result = mariaDBFiniteRangeSourceObject(e.Original)
		} else {
			result = mariaDBDefaultPartitionObject(current, l, ids)
		}
		result.Limitations = []string{"Current catalog observation only. It retains the original execution acknowledgement."}
		observation = &result
		return nil
	})
	if response.Type != "query.result" || observation == nil {
		return nil, tableedit.ErrStale
	}
	return []tableedit.PhysicalObject{*observation}, nil
}
