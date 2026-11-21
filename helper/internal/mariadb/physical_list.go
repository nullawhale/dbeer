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

const mariaDBListPartitionLimit = 4

var errMariaDBListScope = &adapter.ConnectionError{
	Category: "validation",
	Message:  "MariaDB LIST requires an ordinary independent InnoDB table on its signed INT or BIGINT primary key, with two to four explicitly reviewed groups and at most eight exact keys per group.",
}
var errMariaDBListUnassigned = errors.New("MariaDB sent no ALTER because an existing key belongs to no reviewed LIST group.")

type mariaDBListGroup struct {
	Name   string
	Values []int64
}

type mariaDBListLayout struct {
	Column string
	Groups []mariaDBListGroup
}

type mariaDBListEvidence struct {
	Original tableedit.Baseline
	Before   mariaDBListLayout
	After    mariaDBListLayout
	IDs      map[string]mariaDBPartitionIdentity
}

func (l mariaDBListLayout) partitionNames() mariaDBRangeLayout {
	p := mariaDBRangeLayout{Column: l.Column}
	for _, group := range l.Groups {
		p.Partitions = append(p.Partitions, mariaDBRangePartition{Name: group.Name})
	}
	return p
}

func (g mariaDBListGroup) description() string {
	values := make([]string, len(g.Values))
	for i, value := range g.Values {
		values[i] = strconv.FormatInt(value, 10)
	}
	return strings.Join(values, ",")
}

func (g mariaDBListGroup) clause() string {
	return "PARTITION " + QuoteIdentifier(g.Name) + " VALUES IN (" + g.description() + ")"
}

func (l mariaDBListLayout) declaration() string {
	parts := make([]string, len(l.Groups))
	for i, g := range l.Groups {
		parts[i] = g.clause() + " ENGINE=InnoDB"
	}
	return "PARTITION BY LIST (" + QuoteIdentifier(l.Column) + ") (" + strings.Join(parts, ", ") + ")"
}

func (l mariaDBListLayout) routes() (map[int64]string, bool) {
	if len(l.Groups) < 2 || len(l.Groups) > mariaDBListPartitionLimit {
		return nil, false
	}
	names, routes := map[string]bool{}, map[int64]string{}
	for _, group := range l.Groups {
		name := strings.ToLower(group.Name)
		if !tableedit.MariaDBRangeTailName(group.Name) || names[name] || len(group.Values) == 0 || len(group.Values) > 8 {
			return nil, false
		}
		names[name] = true
		for i, v := range group.Values {
			if routes[v] != "" || i > 0 && v <= group.Values[i-1] {
				return nil, false
			}
			routes[v] = group.Name
		}
	}
	return routes, true
}

func mariaDBListPlain(b tableedit.Baseline, l mariaDBListLayout) (tableedit.Facts, mariaDBNativeDefinition, bool) {
	mode := mariaDBStructureMode(b)
	native, ok := mariaDBNativeStructure(b.NativeDefinition, mode, b.Target.Table)
	if !ok || b.Facts == nil {
		return tableedit.Facts{}, native, false
	}
	if len(l.Groups) == 0 {
		key, valid := mariaDBFiniteRangeSourceKey(b)
		return *b.Facts, native, valid && key == l.Column
	}
	if b.Advanced == nil || !slices.Equal(b.Advanced.Kinds, []string{"mariaDBPartitions"}) ||
		!reflect.DeepEqual(b.Facts.Table.Kind, sc.Known("partitioned")) {
		return tableedit.Facts{}, native, false
	}
	tokens, ok := mariaIndexMetadataTokens(l.declaration(), mode, 0)
	if !ok || len(tokens) > len(native.suffix) || !slices.Equal(native.suffix[len(native.suffix)-len(tokens):], mariaDBNativeTokens(tokens)) {
		return tableedit.Facts{}, native, false
	}
	native.suffix = native.suffix[:len(native.suffix)-len(tokens)]
	facts, current := mariaDBFiniteRangePlainFacts(b)
	b.Facts, b.Advanced = &facts, nil
	key, valid := mariaDBFiniteRangeSourceKey(b)
	return facts, native, current && valid && key == l.Column
}

func mariaDBListStatement(b tableedit.Baseline, before mariaDBListLayout, d tableedit.PhysicalDraft) (string, mariaDBListLayout, error) {
	next := mariaDBListLayout{Column: before.Column, Groups: slices.Clone(before.Groups)}
	facts, _, valid := mariaDBListPlain(b, before)
	if !valid || !d.Valid() || d.Target != b.Target {
		return "", next, errMariaDBListScope
	}
	creating := d.Intent.Kind == tableedit.MariaDBListCreateOperation
	if creating && (len(before.Groups) != 0 || d.Intent.Columns[0] != before.Column) ||
		!creating && (d.Intent.Kind != tableedit.MariaDBListAppendOperation || len(before.Groups) == 0) {
		return "", next, errMariaDBListScope
	}
	source := b
	source.Facts = &facts
	key, _ := tableedit.FindColumn(source, before.Column)
	bits := 64
	if key.Type.Value.Ref.Name == "int" {
		bits = 32
	}
	clauses := make([]string, len(d.Intent.Definitions))
	for i, definition := range d.Intent.Definitions {
		group := mariaDBListGroup{Name: definition.Name}
		for _, tuple := range definition.Bound.Values {
			value, err := strconv.ParseInt(*tuple[0].Value, 10, bits)
			if err != nil {
				return "", next, errMariaDBListScope
			}
			group.Values = append(group.Values, value)
		}
		next.Groups = append(next.Groups, group)
		clauses[i] = group.clause()
	}
	if _, valid := next.routes(); !valid {
		return "", next, errMariaDBListScope
	}
	sql := mariaDBDDLPrefix + "ALTER TABLE " + qualifiedRangeExchange(b.Target)
	if creating {
		return sql + " ALGORITHM=COPY, LOCK=EXCLUSIVE PARTITION BY LIST (" + QuoteIdentifier(before.Column) + ") (" + strings.Join(clauses, ", ") + ");", next, nil
	}
	return sql + " ADD PARTITION (" + clauses[0] + ");", next, nil
}

func (s *Session) readMariaDBListCatalog(b tableedit.Baseline, key string) (mariaDBListLayout, error) {
	layout := mariaDBListLayout{Column: key}
	r, err := s.work.client.Execute(`SELECT PARTITION_NAME,CAST(PARTITION_ORDINAL_POSITION AS CHAR),PARTITION_METHOD,PARTITION_EXPRESSION,
PARTITION_DESCRIPTION,SUBPARTITION_NAME,SUBPARTITION_METHOD,TABLESPACE_NAME,NODEGROUP,PARTITION_COMMENT
FROM information_schema.PARTITIONS WHERE BINARY TABLE_SCHEMA=BINARY ? AND BINARY TABLE_NAME=BINARY ? AND PARTITION_NAME IS NOT NULL
ORDER BY PARTITION_ORDINAL_POSITION LIMIT 5`, b.Target.Schema, b.Target.Table)
	if err != nil {
		return layout, err
	}
	defer r.Close()
	if r.RowNumber() < 2 || r.RowNumber() > mariaDBListPartitionLimit || r.ColumnNumber() != 10 || r.Warnings != 0 {
		return layout, errMariaDBListScope
	}
	for i, row := range r.Values {
		for j := 5; j <= 7; j++ {
			if row[j].Type != wire.FieldValueTypeNull {
				return layout, errMariaDBListScope
			}
		}
		name, e1 := r.GetString(i, 0)
		ordinal, e2 := r.GetString(i, 1)
		method, e3 := r.GetString(i, 2)
		expr, e4 := r.GetString(i, 3)
		description, e5 := r.GetString(i, 4)
		group, e6 := r.GetString(i, 8)
		comment, e7 := r.GetString(i, 9)
		if e1 != nil || e2 != nil || e3 != nil || e4 != nil || e5 != nil || e6 != nil || e7 != nil ||
			ordinal != strconv.Itoa(i+1) || method != "LIST" || (expr != key && expr != QuoteIdentifier(key)) ||
			group != "default" || comment != "" || row[9].Type == wire.FieldValueTypeNull {
			return layout, errMariaDBListScope
		}
		entry := mariaDBListGroup{Name: strings.Clone(name)}
		for _, v := range strings.Split(description, ",") {
			v = strings.TrimSpace(v)
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil || strconv.FormatInt(n, 10) != v {
				return layout, errMariaDBListScope
			}
			entry.Values = append(entry.Values, n)
		}
		layout.Groups = append(layout.Groups, entry)
	}
	if _, valid := layout.routes(); !valid {
		return layout, errMariaDBListScope
	}
	return layout, nil
}

func mariaDBListObject(b tableedit.Baseline, layout mariaDBListLayout, ids map[string]mariaDBPartitionIdentity) tableedit.PhysicalObject {
	if len(layout.Groups) == 0 {
		object := mariaDBFiniteRangeSourceObject(b)
		object.MariaDBFiniteRangeColumn = layout.Column
		return object
	}
	o := mariaDBPhysicalObject(b)
	o.Identity = tableedit.Fingerprint(ids)
	o.PartitionMethod, o.PartitionColumns, o.PartitionKeyCount = "list", []string{layout.Column}, 1
	o.Limitations = []string{"Finite LIST accepts only the explicitly assigned signed primary keys."}
	for _, group := range layout.Groups {
		o.Partitions = append(o.Partitions, tableedit.PhysicalPartition{Name: group.Name, Method: "list", Description: group.description()})
	}
	return o
}

func (s *Session) prepareMariaDBList(ctx context.Context, d tableedit.PhysicalDraft) (tableedit.PhysicalPlan, error) {
	if !d.Valid() {
		return tableedit.PhysicalPlan{}, tableedit.ErrInvalid
	}
	b, err := s.StructureLoad(ctx, d.Target)
	if err != nil {
		return tableedit.PhysicalPlan{}, err
	}
	creating := d.Intent.Kind == tableedit.MariaDBListCreateOperation
	if b.Facts == nil || creating != (b.Advanced == nil) {
		return tableedit.PhysicalPlan{}, errMariaDBListScope
	}
	plain := b
	if !creating {
		facts, ok := mariaDBFiniteRangePlainFacts(b)
		if !ok {
			return tableedit.PhysicalPlan{}, errMariaDBListScope
		}
		plain.Facts, plain.Advanced = &facts, nil
	}
	key, valid := mariaDBFiniteRangeSourceKey(plain)
	if !valid {
		return tableedit.PhysicalPlan{}, errMariaDBListScope
	}
	input := mariaDBListLayout{Column: key}
	var ids map[string]mariaDBPartitionIdentity
	result := s.executeWith(ctx, protocol.Command{}, func(_ *collector, _ *wire.Result) error {
		if err := s.rangeTailControls(); err != nil {
			return err
		}
		if creating {
			if b.NativeTargetID == "" {
				return errMariaDBListScope
			}
			var e error
			ids, e = s.readRangeTailIdentity(b, input.partitionNames())
			return e
		}
		var err error
		input, err = s.readMariaDBListCatalog(b, key)
		if err != nil {
			return err
		}
		ids, err = s.readRangeTailIdentity(b, input.partitionNames())
		return err
	})
	if result.Type != "query.result" {
		return tableedit.PhysicalPlan{}, errMariaDBListScope
	}
	sql, output, err := mariaDBListStatement(b, input, d)
	if err != nil {
		return tableedit.PhysicalPlan{}, err
	}
	message := "Adds the reviewed empty LIST group for its new keys and retains every original partition and row."
	if creating {
		message = "Rebuilds the table into the reviewed LIST groups. Every existing and future key must belong to one reviewed group."
	}
	proof := mariaDBListEvidence{Original: b, Before: input, After: output, IDs: ids}
	return tableedit.PhysicalPlan{Engine: "mariadb", ServerVersion: b.Facts.ServerVersion, Draft: d,
		Objects: []tableedit.PhysicalObject{mariaDBListObject(b, input, ids)}, SQL: []string{sql},
		Evidence: proof, EvidenceDigest: tableedit.Fingerprint(proof), TransactionMode: "implicitCommit",
		Locking:       "Apply holds the original owner's WRITE lock until exact row and dictionary verification finishes. Lock waits are bounded to five seconds.",
		Prerequisites: []string{"Standalone InnoDB, strict mode, visible native catalog and dictionary, SELECT, ALTER and LOCK TABLES are required."},
		Risks:         []string{mariaDBDDLRisk, "The exclusive lock can block other access. Apply limits exact row proof to 8,192 rows and 2 MiB overall."},
		Consequences:  []tableedit.Consequence{{Kind: "partitionLayout", Object: b.Target.Table, Message: message}}}, nil
}

func (s *Session) readMariaDBListState(ctx context.Context, original tableedit.Baseline, input, expected mariaDBListLayout) (tableedit.Baseline, map[string]mariaDBPartitionIdentity, error) {
	current, err := s.readLockedMariaDBStructure(ctx, original.Target)
	if err != nil || current.Target != original.Target || current.Scope != original.Scope {
		return current, nil, tableedit.ErrStale
	}
	before, beforeNative, a := mariaDBListPlain(original, input)
	after, afterNative, b := mariaDBListPlain(current, expected)
	if !a || !b || !reflect.DeepEqual(before, after) || !reflect.DeepEqual(beforeNative, afterNative) {
		return current, nil, tableedit.ErrStale
	}
	if len(expected.Groups) == 0 {
		id, err := s.readMariaDBTableIdentity(current.Target)
		if err != nil || id != original.NativeTargetID {
			return current, nil, tableedit.ErrStale
		}
	} else {
		layout, err := s.readMariaDBListCatalog(current, expected.Column)
		if err != nil || !reflect.DeepEqual(layout, expected) {
			return current, nil, tableedit.ErrStale
		}
	}
	identities, err := s.readRangeTailIdentity(current, expected.partitionNames())
	return current, identities, err
}

func mariaDBListRoutedRows(rows *mariaDBStructureRows, layout mariaDBListLayout) (map[string]*mariaDBStructureRows, error) {
	routes, valid := layout.routes()
	column := slices.Index(rows.names, layout.Column)
	if !valid || column < 0 || rows.counter != nil || rows.lastID == nil {
		return nil, errMariaDBListScope
	}
	expected := make(map[string]*mariaDBStructureRows, len(layout.Groups))
	for _, group := range layout.Groups {
		expected[group.Name] = &mariaDBStructureRows{names: rows.names, rows: map[string]int{}, lastID: rows.lastID}
	}
	var fields []*string
	for row, count := range rows.rows {
		if json.Unmarshal([]byte(row), &fields) != nil || column >= len(fields) || fields[column] == nil {
			return nil, errMariaDBListScope
		}
		raw, decodeErr := hex.DecodeString(*fields[column])
		key, parseErr := strconv.ParseInt(string(raw), 10, 64)
		if decodeErr != nil || parseErr != nil || string(raw) != strconv.FormatInt(key, 10) {
			return nil, errMariaDBListScope
		}
		group := routes[key]
		if group == "" {
			return nil, errMariaDBListUnassigned
		}
		expected[group].rows[row] = count
	}
	return expected, nil
}

func (s *Session) captureMariaDBListRows(b tableedit.Baseline, layout mariaDBListLayout) (*mariaDBStructureRows, error) {
	if len(layout.Groups) == 0 {
		return s.captureMariaDBStructureRowsForPartition(b, "", mariaDBFiniteRangeRowLimit, mariaDBFiniteRangeByteLimit)
	}
	return s.captureMariaDBFiniteRangeSourceRows(b, layout.partitionNames())
}

func (s *Session) mariaDBListRowsMatch(b tableedit.Baseline, layout mariaDBListLayout, expected map[string]*mariaDBStructureRows) bool {
	rowBudget, byteBudget := mariaDBFiniteRangeRowLimit, mariaDBFiniteRangeByteLimit
	for _, group := range layout.Groups {
		rows, err := s.captureMariaDBStructureRowsForPartition(b, group.Name, rowBudget, byteBudget)
		if err != nil || !expected[group.Name].preserved(rows) {
			return false
		}
		for row, copies := range rows.rows {
			rowBudget -= copies
			byteBudget -= len(row) * copies
		}
	}
	return true
}

func (s *Session) applyMariaDBList(ctx context.Context, p tableedit.PhysicalPlan, progress func(int, string)) tableedit.Execution {
	refused := tableedit.Execution{State: "notStarted", Message: "The original locked LIST table, definition or rows could not be verified. No native ALTER was sent."}
	e, ok := p.Evidence.(mariaDBListEvidence)
	if !ok || p.Engine != "mariadb" || p.EvidenceDigest != tableedit.Fingerprint(e) || len(p.SQL) != 1 {
		return refused
	}
	sql, next, err := mariaDBListStatement(e.Original, e.Before, p.Draft)
	creating := len(e.Before.Groups) == 0
	if err != nil || sql != p.SQL[0] || !reflect.DeepEqual(next, e.After) ||
		len(e.IDs) != len(e.Before.Groups) || creating && e.Original.NativeTargetID == "" {
		return refused
	}
	ctx, cancel := context.WithTimeout(ctx, ExecuteTimeout)
	defer cancel()
	var dispatched, acknowledged, rejected bool
	var observation *tableedit.PhysicalObject
	conflict := &adapter.ConnectionError{Category: "conflict", Message: refused.Message}
	response := s.executeWith(ctx, protocol.Command{Type: "structure.physical.apply"}, func(_ *collector, _ *wire.Result) error {
		if s.TransactionStatus() != "idle" || s.rangeTailControls() != nil {
			return conflict
		}
		if err := s.acquireMariaDBStructureLock(e.Original, false); err != nil {
			return err
		}
		defer func() {
			if !s.releaseMariaDBStructureLock() {
				observation = nil
			}
		}()
		before, ids, err := s.readMariaDBListState(ctx, e.Original, e.Before, e.Before)
		if err != nil || before.Fingerprint != e.Original.Fingerprint || !reflect.DeepEqual(ids, e.IDs) {
			return conflict
		}
		rows, err := s.captureMariaDBListRows(before, e.Before)
		if err != nil {
			return err
		}
		expected, err := mariaDBListRoutedRows(rows, next)
		if errors.Is(err, errMariaDBListUnassigned) {
			refused.Message = err.Error()
		}
		if err != nil || !creating && !s.mariaDBListRowsMatch(before, e.Before, expected) {
			return conflict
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
			result, err := s.work.client.Execute(sql)
			warnings = result == nil || result.Warnings != 0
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
			if dispatched && ctx.Err() == nil && !s.closed.Load() && errors.As(err, &native) {
				current, currentIDs, readErr := s.readMariaDBListState(ctx, e.Original, e.Before, e.Before)
				if readErr == nil && current.Fingerprint == before.Fingerprint && reflect.DeepEqual(ids, currentIDs) {
					values, err := s.captureMariaDBListRows(current, e.Before)
					rejected = err == nil && rows.preserved(values) && (creating || s.mariaDBListRowsMatch(current, e.Before, expected))
				}
			}
			return err
		}
		acknowledged = true
		if progress != nil {
			progress(0, "acknowledged")
		}
		if warnings {
			return conflict
		}
		after, currentIDs, err := s.readMariaDBListState(ctx, e.Original, e.Before, next)
		if err != nil || !s.mariaDBListRowsMatch(after, next, expected) {
			return conflict
		}
		if creating && !s.mariaDBFiniteRangeOriginalRetired(e.Original, currentIDs) {
			return conflict
		}
		for name, id := range ids {
			if currentIDs[name] != id {
				return conflict
			}
		}
		object := mariaDBListObject(after, next, currentIDs)
		observation = &object
		return nil
	})
	switch {
	case acknowledged && observation != nil:
		return tableedit.Execution{State: "applied", PhysicalObservation: observation}
	case acknowledged:
		return tableedit.Execution{State: "applied", Message: "MariaDB acknowledged the LIST ALTER, but exact rows, definition, partition identities or lock release could not be verified. Reconcile without retrying."}
	case !dispatched:
		return refused
	case rejected && response.Connected && !response.OutcomeUnknown:
		return tableedit.Execution{State: "failed", Message: "MariaDB rejected the LIST ALTER and retained the exact original table and rows."}
	default:
		return tableedit.Execution{State: "unknown", Message: "The MariaDB LIST ALTER may have been applied. Reconcile without retrying."}
	}
}

func (s *Session) inspectMariaDBListAppend(ctx context.Context, b tableedit.Baseline) (tableedit.PhysicalObject, error) {
	if b.Facts == nil || b.Advanced == nil {
		return tableedit.PhysicalObject{}, errMariaDBListScope
	}
	plain, valid := mariaDBFiniteRangePlainFacts(b)
	if !valid {
		return tableedit.PhysicalObject{}, errMariaDBListScope
	}
	source := b
	source.Facts, source.Advanced = &plain, nil
	key, valid := mariaDBFiniteRangeSourceKey(source)
	if !valid {
		return tableedit.PhysicalObject{}, errMariaDBListScope
	}
	var layout mariaDBListLayout
	response := s.executeWith(ctx, protocol.Command{}, func(_ *collector, _ *wire.Result) error {
		var err error
		layout, err = s.readMariaDBListCatalog(b, key)
		return err
	})
	if response.Type != "query.result" || len(layout.Groups) >= mariaDBListPartitionLimit {
		return tableedit.PhysicalObject{}, errMariaDBListScope
	}
	if _, _, valid := mariaDBListPlain(b, layout); !valid {
		return tableedit.PhysicalObject{}, errMariaDBListScope
	}
	ids, err := s.rangeTailInspection(ctx, b, layout.partitionNames())
	if err != nil {
		return tableedit.PhysicalObject{}, err
	}
	return mariaDBListObject(b, layout, ids), nil
}

func (s *Session) observeMariaDBList(ctx context.Context, p tableedit.PhysicalPlan) ([]tableedit.PhysicalObject, error) {
	e, ok := p.Evidence.(mariaDBListEvidence)
	if !ok || p.Engine != "mariadb" || p.Draft.Target != e.Original.Target || p.EvidenceDigest != tableedit.Fingerprint(e) {
		return nil, tableedit.ErrStale
	}
	b, err := s.StructureLoad(ctx, p.Draft.Target)
	if err != nil {
		return nil, err
	}
	original, originalNative, valid := mariaDBListPlain(e.Original, e.Before)
	if !valid {
		return nil, tableedit.ErrStale
	}
	// Explicit reconciliation reports current evidence and keeps the original acknowledgement.
	for _, layout := range []mariaDBListLayout{e.Before, e.After} {
		current, native, valid := mariaDBListPlain(b, layout)
		if !valid || !reflect.DeepEqual(current, original) || !reflect.DeepEqual(native, originalNative) {
			continue
		}
		if len(layout.Groups) == 0 {
			if b.NativeTargetID != e.Original.NativeTargetID {
				return nil, tableedit.ErrStale
			}
			return []tableedit.PhysicalObject{mariaDBFiniteRangeSourceObject(b)}, nil
		}
		ids, err := s.rangeTailInspection(ctx, b, layout.partitionNames())
		if err != nil {
			return nil, err
		}
		for name, originalID := range e.IDs {
			if ids[name] != originalID {
				return nil, tableedit.ErrStale
			}
		}
		return []tableedit.PhysicalObject{mariaDBListObject(b, layout, ids)}, nil
	}
	return nil, tableedit.ErrStale
}
