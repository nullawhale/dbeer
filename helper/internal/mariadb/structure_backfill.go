package mariadb

import (
	"context"
	"errors"
	"strconv"
	"strings"

	"dbeer/helper/internal/adapter"
	sc "dbeer/helper/internal/schemacompare"
	"dbeer/helper/internal/tableedit"
	wire "github.com/go-mysql-org/go-mysql/mysql"
)

type mariaDBBackfillProof struct {
	original *mariaDBStructureRows
	updated  *mariaDBStructureRows
}

// Reuse the locked ADD witness through UPDATE and NOT NULL. A concurrent
// exact-definition swap can otherwise change which original rows the names denote.
func (s *Session) captureMariaDBBackfillBefore(b tableedit.Baseline, proof *mariaDBBackfillProof, excluded []string) (*mariaDBStructureRows, error) {
	retained, err := s.captureMariaDBStructureRows(b, excluded...)
	if err != nil {
		return nil, err
	}
	if proof.original == nil {
		proof.original = retained
		return retained, nil
	}
	expected := proof.original
	if len(excluded) == 0 {
		expected = proof.updated
	}
	if !expected.preserved(retained) {
		return nil, &adapter.ConnectionError{Category: "conflict", Message: "Original or backfilled rows changed between phases. Reconcile before further work."}
	}
	if len(excluded) == 1 {
		q := QuoteIdentifier(b.Target.Schema) + "." + QuoteIdentifier(b.Target.Table)
		prefilled, err := s.work.client.Execute("SELECT 1 FROM " + q + " WHERE " + QuoteIdentifier(excluded[0]) + " IS NOT NULL LIMIT 1")
		if err != nil {
			return nil, err
		}
		defer prefilled.Close()
		if prefilled.RowNumber() != 0 {
			return nil, &adapter.ConnectionError{Category: "conflict", Message: "The new column already contains a value. Reconcile before running the backfill expression."}
		}
	}
	return retained, nil
}

func (s *Session) prepareMariaDBRequiredBackfill(ctx context.Context, b tableedit.Baseline, d tableedit.Draft) (tableedit.Prepared, error) {
	var out tableedit.Prepared
	if b.Target.Create || b.Advanced != nil || d.Reconstruct || len(d.ColumnOrder) != 0 || len(d.Columns) != 1 || len(d.Backfills) != 1 {
		return out, errors.New("MariaDB supports one required-column backfill on an existing ordinary InnoDB table. Physical reordering and reconstruction are deferred.")
	}
	if b.Facts == nil || !b.Facts.Proof || !b.Facts.Table.Columns.Complete || !b.Facts.Table.Constraints.Complete || !b.Facts.Table.Indexes.Complete ||
		b.Facts.Table.Storage.Value == nil || *b.Facts.Table.Storage.Value != "InnoDB" {
		return out, errors.New("MariaDB backfill requires complete fresh InnoDB table and dependency facts.")
	}
	triggerFree := false
	for _, fact := range b.Facts.EngineContext {
		if fact.Name == "ownedTriggerCount" {
			triggerFree = fact.Value == "0"
			break
		}
	}
	if !triggerFree {
		return out, errors.New("MariaDB backfill requires proof that the table has no owned triggers.")
	}
	for _, constraint := range b.Facts.Table.Constraints.Items {
		if constraint.Kind.Value == nil || *constraint.Kind.Value == "check" || *constraint.Kind.Value == "c" {
			return out, errors.New("This MariaDB backfill workflow requires a table without CHECK expressions.")
		}
	}
	if !mariaDBStructureModeHas(b, "STRICT_ALL_TABLES") && !mariaDBStructureModeHas(b, "STRICT_TRANS_TABLES") {
		return out, errors.New("MariaDB backfill requires an already active strict SQL mode.")
	}
	column := d.Columns[0]
	if column.Type.Kind != "integer" && column.Type.Kind != "bigint" {
		return out, errors.New("This MariaDB backfill workflow supports new signed INT and BIGINT columns.")
	}
	if _, err := tableedit.ReconstructionOrder(b, d); err != nil {
		return out, err
	}
	for _, retained := range b.Facts.Table.Columns.Items {
		if retained.Type.Value == nil || !mariaDBBackfillRetainedType(retained.Type.Value.Ref.Name) ||
			retained.Generated.Value == nil || retained.Generated.Value.Kind != "none" ||
			retained.Identity.Value == nil || retained.Identity.Value.Kind != "none" ||
			retained.OnUpdate.State != "known" || retained.OnUpdate.Value != nil {
			return out, errors.New("A retained MariaDB column has generation, identity, automatic ON UPDATE, or a type without an exact backfill preservation proof.")
		}
	}
	expression, err := mariaDBIntegerExpression(b, d.Backfills[0].Expression, "")
	if err != nil {
		return out, err
	}
	nullable := column
	nullable.Nullable = true
	out, err = s.StructurePrepare(ctx, b, tableedit.Draft{AuthoringVersion: 2, Columns: []tableedit.Column{nullable}})
	if err != nil {
		return out, err
	}
	if len(out.SQL) != 1 || len(out.Conditions) != 1 {
		return tableedit.Prepared{}, tableedit.ErrUnsupported
	}
	out.SQL[0] = strings.TrimSuffix(out.SQL[0], ";") + ", ALGORITHM=NOCOPY;"
	definition, err := mariaDBStructureColumn(column)
	if err != nil {
		return out, err
	}
	q := QuoteIdentifier(b.Target.Schema) + "." + QuoteIdentifier(b.Target.Table)
	name := QuoteIdentifier(column.Name)
	out.SQL = append(out.SQL,
		mariaDBDDLPrefix+"UPDATE "+q+" SET "+name+" = "+expression+" WHERE "+name+" IS NULL;",
		mariaDBDDLPrefix+"ALTER TABLE "+q+" MODIFY COLUMN "+definition+", ALGORITHM=INPLACE, LOCK=EXCLUSIVE;",
	)
	required := false
	out.Conditions = append(out.Conditions,
		tableedit.Condition{Operation: tableedit.Operation{Kind: "backfill", Name: &column.Name}},
		tableedit.Condition{Operation: tableedit.Operation{Kind: "changeColumn", Change: &tableedit.ColumnChange{Name: column.Name, Nullable: &required}}},
	)
	out.Risks = append(out.Risks, "Each reviewed phase acquires LOCK TABLES "+q+" WRITE WAIT 5, checks the exact native definition and verifies the absence of triggers through a fresh authenticated metadata connection, and releases it with UNLOCK TABLES. Direct TRIGGER visibility, LOCK TABLES privilege and a compatible InnoDB server are required.", "ADD, UPDATE and NOT NULL enforcement run as independent autocommit statements. Changed original rows between phases stop further execution. Final INPLACE enforcement rebuilds and fails if a NULL remains. Acknowledged steps survive later failure or Stop.")
	out.Consequences, out.ValidationChecks = tableedit.ReconstructionReview(b, d)
	out.Consequences[1].Message = "Apply checks under the reviewed write lock that all values in the newly added column are NULL, then computes the exact displayed integer expression for each row. Earlier acknowledgements survive later failure."
	out.Reconstruction = &tableedit.Reconstruction{Method: "mariadb-native-backfill"}
	return out, nil
}

func (s *Session) acquireMariaDBStructureLock(b tableedit.Baseline, readOnly bool) error {
	cluster, err := s.work.client.Execute("SHOW GLOBAL VARIABLES WHERE Variable_name='wsrep_on'")
	if err != nil {
		return err
	}
	rows := cluster.RowNumber()
	if rows != 0 {
		value, readErr := cluster.GetString(0, 1)
		cluster.Close()
		if rows != 1 || readErr != nil || value != "OFF" {
			return &adapter.ConnectionError{Category: "validation", Message: "This MariaDB operation requires LOCK TABLES metadata exclusion, which is unavailable on active Galera servers."}
		}
	} else {
		cluster.Close()
	}
	q := QuoteIdentifier(b.Target.Schema) + "." + QuoteIdentifier(b.Target.Table)
	mode := " WRITE"
	if readOnly {
		mode = " READ"
	}
	res, err := s.work.client.Execute("LOCK TABLES " + q + mode + " WAIT 5")
	if res != nil {
		res.Close()
	}
	var rejected *wire.MyError
	if err != nil && !errors.As(err, &rejected) {
		// Retirement releases a native lock whose successful reply was lost.
		s.Close()
	}
	return err
}

func (s *Session) releaseMariaDBStructureLock() bool {
	if s.closed.Load() {
		return false
	}
	res, err := s.work.client.Execute("UNLOCK TABLES")
	if res != nil {
		res.Close()
	}
	if err != nil {
		s.Close()
	}
	return err == nil
}

func (s *Session) verifyLockedMariaDBBackfillTarget(ctx context.Context, b tableedit.Baseline) error {
	stale := &adapter.ConnectionError{Category: "conflict", Message: tableedit.ErrStale.Error()}
	q := QuoteIdentifier(b.Target.Schema) + "." + QuoteIdentifier(b.Target.Table)
	definition, err := s.work.client.Execute("SHOW CREATE TABLE " + q)
	if err != nil {
		return err
	}
	defer definition.Close()
	if definition.RowNumber() != 1 || definition.ColumnNumber() < 2 {
		return stale
	}
	observed, err := definition.GetString(0, 1)
	if err != nil || observed != b.NativeDefinition {
		return stale
	}
	// Global privileges are effective at authentication. An older lock owner
	// can miss a trigger that a fresh inspector for the same actor can see.
	unproven := &adapter.ConnectionError{Category: "conflict", Message: "Fresh MariaDB trigger visibility could not be verified under the table lock. Reconcile before continuing."}
	r := &mariaSchemaCapture{s: s, ctx: ctx, spec: sc.CaptureSpec{Limits: sc.Limits{Members: 128, Scalar: 4096, Bytes: 65536}}}
	owners, err := r.rows("SELECT CURRENT_USER(),CURRENT_ROLE(),DATABASE()")
	if err != nil || len(owners) != 1 {
		return unproven
	}
	// A grant first added after the inspector's login cannot prove its visibility.
	// Administrative grant replacement can still occur between the two reads.
	principal := mariaText(owners[0], 0)
	grants, err := r.visibility(principal)
	if err != nil || !grants["TRIGGER"] {
		return unproven
	}
	control, cleanup, err := r.openMetadataControl(owners[0])
	if err != nil {
		return unproven
	}
	defer cleanup()
	r.s = &Session{work: control}
	grants, err = r.visibility(principal)
	if err != nil || !grants["TRIGGER"] {
		return unproven
	}
	triggers, err := r.rows("SET STATEMENT lock_wait_timeout=1 FOR SELECT 1 FROM information_schema.TRIGGERS WHERE BINARY EVENT_OBJECT_SCHEMA=BINARY ? AND BINARY EVENT_OBJECT_TABLE=BINARY ?", b.Target.Schema, b.Target.Table)
	if err != nil {
		return unproven
	}
	if len(triggers) != 0 {
		return stale
	}
	return nil
}

func mariaDBBackfillRetainedType(kind string) bool {
	switch kind {
	case "tinyint", "smallint", "mediumint", "int", "bigint", "decimal", "varchar", "tinytext", "text", "mediumtext", "longtext", "binary", "varbinary", "tinyblob", "blob", "mediumblob", "longblob":
		return true
	}
	return false
}

func mariaDBIntegerExpression(b tableedit.Baseline, raw, excluded string) (string, error) {
	slot, err := tableedit.ExpressionSlot("mariadb", raw)
	if err != nil {
		return "", err
	}
	tokens, ok := mariaIndexMetadataTokens(raw, mariaDBStructureMode(b), 0)
	bad := errors.New("Reviewed MariaDB integer expressions support decimal integers, backtick-quoted source INT/BIGINT names, parentheses, and +, - and *.")
	if !ok || len(tokens) == 0 || len(tokens) > 128 {
		return "", bad
	}
	wantValue, depth := true, 0
	for _, tok := range tokens {
		if tok.kind == "punct" {
			switch {
			case wantValue && tok.value == "(":
				depth++
			case wantValue && (tok.value == "+" || tok.value == "-"):
			case !wantValue && tok.value == ")" && depth > 0:
				depth--
			case !wantValue && (tok.value == "+" || tok.value == "-" || tok.value == "*"):
				wantValue = true
			default:
				return "", bad
			}
			continue
		}
		if !wantValue {
			return "", bad
		}
		switch {
		case tok.kind == "word" && strings.IndexFunc(tok.value, func(r rune) bool { return r < '0' || r > '9' }) < 0:
			if _, err := strconv.ParseUint(tok.value, 10, 64); err != nil {
				return "", bad
			}
		case tok.kind == "identifier" && raw[tok.start] == '`':
			column, ok := tableedit.FindColumn(b, tok.value)
			if !ok || tok.value == excluded || column.Type.Value == nil || column.Type.Value.Ref.Name != "int" && column.Type.Value.Ref.Name != "bigint" {
				return "", bad
			}
		default:
			return "", bad
		}
		wantValue = false
	}
	if wantValue || depth != 0 {
		return "", bad
	}
	return slot, nil
}
