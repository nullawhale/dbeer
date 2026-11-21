package mariadb

import (
	"context"
	"dbeer/helper/internal/adapter"
	"dbeer/helper/internal/protocol"
	sc "dbeer/helper/internal/schemacompare"
	"dbeer/helper/internal/tableedit"
	"errors"
	wire "github.com/go-mysql-org/go-mysql/mysql"
	"math/big"
	"strings"
)

const mariaDBDDLPrefix = "SET STATEMENT lock_wait_timeout=5 FOR\n"
const mariaDBDDLRisk = "MariaDB DDL implicitly commits. Each displayed statement is an independent reviewed step with statement-scoped lock_wait_timeout=5; it may lock, scan or rebuild the native table. Earlier acknowledged changes survive a later failure or Stop. No automatic retry, reconnect or rollback of acknowledged DDL is performed. Concurrent DDL can race metadata observations."

func mariaDBQuotedColumns(names []string) string {
	out := make([]string, len(names))
	for i, n := range names {
		out[i] = QuoteIdentifier(n)
	}
	return strings.Join(out, ", ")
}
func (s *Session) StructureRender(b tableedit.Baseline, d tableedit.Draft) ([]string, []string, error) {
	if b.Engine != "mariadb" || !b.Target.Valid() || d.ValidateForEngine("mariadb") != nil {
		return nil, nil, tableedit.ErrInvalid
	}
	if d.MariaDBTimestampHistoryAppend {
		sql, err := mariaDBTimestampHistoryAppendSQL(b, d)
		if err != nil {
			return nil, nil, err
		}
		return []string{sql}, []string{mariaDBDDLRisk, mariaDBTimestampHistoryAppendRisk}, nil
	}
	identityKey, err := mariaDBCreateIdentityKey(b.Target.Create, d)
	if err != nil {
		return nil, nil, err
	}
	parts := []string{}
	seen := map[string]bool{}
	for _, c := range d.Columns {
		key := strings.ToLower(c.Name)
		if seen[key] {
			return nil, nil, tableedit.ErrInvalid
		}
		seen[key] = true
		for _, old := range b.Columns {
			if strings.EqualFold(old.Name, c.Name) {
				return nil, nil, tableedit.ErrInvalid
			}
		}
		if err := mariaDBCheckNewGeneration(c, b.Target.Create); err != nil {
			return nil, nil, err
		}
		x, e := mariaDBStructureColumn(c)
		if e != nil {
			return nil, nil, e
		}
		parts = append(parts, x)
	}
	if identityKey != nil {
		parts = append(parts, "PRIMARY KEY ("+mariaDBQuotedColumns(identityKey.Columns)+")")
	}
	q := QuoteIdentifier(b.Target.Schema) + "." + QuoteIdentifier(b.Target.Table)
	storage := "ENGINE=InnoDB"
	if d.MariaDBCreateEngine != "" {
		if !b.Target.Create || !d.MariaDBExplicitCreate() || !mariaDBStructureModeHas(b, "NO_ENGINE_SUBSTITUTION") {
			return nil, nil, tableedit.ErrUnsupported
		}
		storage = mariaDBExplicitCreateSuffix(d.MariaDBCreateEngine)
	}
	if d.MariaDBTimestampHistory {
		if !mariaDBTimestampHistoryCreateReady(b) || !d.MariaDBTimestampHistoryCreate() {
			return nil, nil, tableedit.ErrUnsupported
		}
		parts = append(parts, "PRIMARY KEY ("+mariaDBQuotedColumns(d.Keys[0].Columns)+")")
		storage = "ENGINE=InnoDB WITH SYSTEM VERSIONING"
	}
	sql := "CREATE TABLE " + q + " (" + strings.Join(parts, ", ") + ") " + storage + ";"
	if !b.Target.Create {
		if len(parts) != 1 || !d.Columns[0].Nullable {
			return nil, nil, tableedit.ErrInvalid
		}
		sql = mariaDBAppendColumnSQL(q, parts[0], d.Columns[0])
	}
	return []string{mariaDBDDLPrefix + sql}, []string{mariaDBDDLRisk}, nil
}
func (s *Session) StructurePrepare(ctx context.Context, b tableedit.Baseline, d tableedit.Draft) (tableedit.Prepared, error) {
	return s.prepareMariaDBStructure(ctx, b, d, func(t tableedit.Target) (tableedit.Baseline, error) { return s.StructureLoad(ctx, t) }, false)
}
func (s *Session) prepareMariaDBStructure(ctx context.Context, b tableedit.Baseline, d tableedit.Draft, load func(tableedit.Target) (tableedit.Baseline, error), migration bool) (tableedit.Prepared, error) {
	out := tableedit.Prepared{Risks: []string{mariaDBDDLRisk, "Preview reads catalog metadata and validates expression boundaries; authored defaults and generated expressions execute only during Apply or subsequent native writes."}, ResultTarget: tableedit.ResultTarget(b.Target, d), DroppedTarget: d.DropTable}
	if b.Engine != "mariadb" || !tableedit.ValidBaseline(b) || d.ValidateForEngine("mariadb") != nil {
		return out, tableedit.ErrInvalid
	}
	if d.MariaDBTimestampHistoryAppend {
		if migration {
			return out, tableedit.ErrUnsupported
		}
		return s.prepareMariaDBTimestampHistoryAppend(ctx, b, d, out)
	}
	if d.MariaDBVarcharWiden {
		if migration {
			return out, tableedit.ErrUnsupported
		}
		return s.prepareMariaDBVarcharWiden(ctx, b, d.Changes[0], out)
	}
	if d.MariaDBStoredAppend {
		if migration {
			return out, tableedit.ErrUnsupported
		}
		return prepareMariaDBStoredAppend(b, d, out)
	}
	if mariaDBNativeStorageAppendEngine(b) != "" && !migration && d.AuthoringVersion == 4 {
		return prepareMariaDBNativeStorageAppend(b, d, out)
	}
	narrowing := len(d.Changes) == 1 && mariaDBIntegerNarrowing(d.Changes[0])
	varcharNarrowing := d.MariaDBVarcharNarrowing
	decimalNarrowing := d.MariaDBDecimalNarrowing
	charset := len(d.Changes) == 1 && mariaDBCharsetChange(d.Changes[0])
	if d.NeedsAuthoringV4() {
		if migration || !d.AllowDestructive || d.AuthoringVersion != 4 || d.RenameTable != nil ||
			d.Reconstruct || len(d.Columns)+len(d.Keys)+len(d.Indexes)+len(d.Backfills)+len(d.ColumnOrder) != 0 ||
			!d.DropTable && (len(d.Changes) != 1 || !d.Changes[0].Drop && !narrowing && !varcharNarrowing && !decimalNarrowing && !charset && !mariaDBSignednessChange(d.Changes[0]) && !mariaDBIdentityChange(d.Changes[0]) && !mariaDBCollationChange(d.Changes[0])) {
			return out, errors.New("MariaDB can review one independent column or table removal, BIGINT-to-INT narrowing, INT/BIGINT signedness change, AUTO_INCREMENT change, one independent utf8mb4 VARCHAR collation change, or one independent utf8mb4/latin1 VARCHAR encoding change. Other conversions and mixed destructive drafts are deferred.")
		}
	}
	for _, mode := range strings.Split(mariaDBStructureMode(b), ",") {
		if mode == "EMPTY_STRING_IS_NULL" || mode == "ORACLE" {
			return out, errors.New("This dedicated structure workflow cannot preserve its literal and parameter contract in EMPTY_STRING_IS_NULL or ORACLE mode. Use an explicitly reviewed compatible native SQL context; no mode is changed implicitly.")
		}
	}
	if d.DropTable {
		return s.prepareMariaDBDropTable(ctx, b, out)
	}
	if d.NeedsAuthoringV4() && mariaDBIdentityChange(d.Changes[0]) {
		return s.prepareMariaDBIdentityChange(ctx, b, d.Changes[0])
	}
	if d.NeedsAuthoringV4() && (narrowing || varcharNarrowing || decimalNarrowing || charset || mariaDBSignednessChange(d.Changes[0])) {
		var sql string
		var check tableedit.ValidationCheck
		var err error
		if charset {
			sql, check, _, err = mariaDBCharsetReview(b, d.Changes[0])
		} else if varcharNarrowing {
			sql, check, err = mariaDBVarcharNarrowingReview(b, d.Changes[0])
		} else if decimalNarrowing {
			sql, check, _, err = mariaDBDecimalNarrowingReview(b, d.Changes[0])
		} else {
			sql, check, err = mariaDBIntegerConversionReview(b, d.Changes[0])
		}
		if err != nil {
			return out, err
		}
		out.SQL = []string{sql}
		out.ValidationChecks = []tableedit.ValidationCheck{check}
		out.Conditions = []tableedit.Condition{{Operation: tableedit.Operation{Kind: "changeColumn", Change: &d.Changes[0]}}}
		if narrowing || varcharNarrowing || decimalNarrowing || charset {
			reviewed := s.executeWith(ctx, protocol.Command{}, func(_ *collector, _ *wire.Result) error {
				if s.TransactionStatus() != "idle" {
					return tableedit.ErrUnsupported
				}
				if err := s.mariaDBInnoDBWriteLockControls(); err != nil {
					return err
				}
				identity, err := s.readMariaDBTableIdentity(b.Target)
				if err != nil || identity != b.NativeTargetID {
					return tableedit.ErrStale
				}
				return nil
			})
			if reviewed.Type != "query.result" {
				return tableedit.Prepared{}, errors.New("Review this conversion on an idle, standalone MariaDB owner with the original InnoDB table identity.")
			}
			out.Conditions[0].MariaDBIntegerNarrowing = narrowing
			out.Conditions[0].MariaDBVarcharNarrowing = varcharNarrowing
			out.Conditions[0].MariaDBDecimalNarrowing = decimalNarrowing
			out.Conditions[0].NativeTargetID = b.NativeTargetID
		}
		out.Consequences = []tableedit.Consequence{{Kind: "typeConversion", Object: b.Target.Table + "." + d.Changes[0].Name, Message: "The integer range changes for future writes. Every existing value must be exactly representable in the target type."}}
		if charset {
			out.Consequences[0].Message = "This column changes character set and binary collation. Apply requires exact round-trip representability and verifies the resulting encoded bytes. Future writes use the target character set and may have different comparison and sort order."
		} else if varcharNarrowing {
			out.Consequences[0].Message = "Future writes have a shorter character limit. Apply rejects all existing values above that limit, including trailing spaces, and verifies every retained byte."
		} else if decimalNarrowing {
			out.Consequences[0].Message = "Future writes use the narrower DECIMAL range or scale. MariaDB can round even in strict mode. Apply refuses existing values requiring truncation or rounding and verifies exact retained values."
		}
		out.Risks = append(out.Risks, "Apply acquires a bounded table write lock and verifies the retained native definition and every row. ALGORITHM=COPY with LOCK=EXCLUSIVE rebuilds the table and can block concurrent reads and writes until verification finishes.")
		return out, nil
	}
	if d.NeedsAuthoringV4() && mariaDBCollationChange(d.Changes[0]) {
		sql, err := mariaDBCollationReview(b, d.Changes[0])
		if err != nil {
			return out, err
		}
		out.SQL = []string{sql}
		out.Conditions = []tableedit.Condition{{Operation: tableedit.Operation{Kind: "changeColumn", Change: &d.Changes[0]}, NativeTargetID: b.NativeTargetID}}
		out.Consequences = []tableedit.Consequence{{Kind: "typeConversion", Object: b.Target.Table + "." + d.Changes[0].Name, Message: "String comparisons and sort order use the new collation. The column retains its character set and stored bytes."}}
		out.Risks = append(out.Risks, "Apply holds a bounded table write lock, verifies the original InnoDB dictionary identity and native definition, and compares up to 100,000 rows and 32 MiB of exact values. ALGORITHM=INSTANT forbids a rebuild.")
		return out, nil
	}
	if d.MariaDBTimestampHistory {
		if migration {
			return out, tableedit.ErrUnsupported
		}
		return s.prepareMariaDBTimestampHistory(ctx, b, d)
	}
	if d.MariaDBCreateEngine != "" {
		if migration {
			return out, tableedit.ErrUnsupported
		}
		return s.prepareMariaDBExplicitCreate(ctx, b, d)
	}
	if d.NeedsAuthoringV5() {
		if (len(d.ColumnOrder) != 0 || d.Reconstruct) && !migration {
			return s.prepareMariaDBNumericReconstruction(ctx, b, d)
		}
		return s.prepareMariaDBRequiredBackfill(ctx, b, d)
	}
	if len(d.Changes) == 1 && d.Changes[0].Generated != nil {
		if migration || d.AuthoringVersion != 2 || len(d.Columns)+len(d.Indexes)+len(d.Keys) != 0 || d.RenameTable != nil {
			return out, errors.New("Review one VIRTUAL expression change separately from other MariaDB edits.")
		}
		sql, _, err := mariaDBVirtualExpressionReview(ctx, b, d.Changes[0])
		if err != nil {
			return out, err
		}
		out.SQL = []string{sql}
		out.Conditions = []tableedit.Condition{{Operation: tableedit.Operation{Kind: "changeColumn", Change: &d.Changes[0]}, NativeTargetID: b.NativeTargetID}}
		out.Consequences = []tableedit.Consequence{{Kind: "valueGeneration", Object: b.Target.Table + "." + d.Changes[0].Name, Message: "The selected VIRTUAL column uses the reviewed expression when read. Its native type and VIRTUAL storage remain unchanged."}}
		out.Risks = append(out.Risks, "Apply holds an exclusive write lock, rechecks the original InnoDB dictionary identity, checks that the new integer expression fits every existing row, and compares up to 100,000 rows and 32 MiB of retained values. ALGORITHM=INSTANT forbids a rebuild.")
		return out, nil
	}
	identityKey, err := mariaDBCreateIdentityKey(b.Target.Create, d)
	if err != nil {
		return out, err
	}
	for _, column := range d.Columns {
		if err := mariaDBCheckNewGeneration(column, b.Target.Create); err != nil {
			return out, err
		}
	}
	for _, change := range d.Changes {
		if change.Generated != nil || change.Identity != nil {
			return out, errors.New("Generated-column and AUTO_INCREMENT authoring are deferred in this partial MariaDB workflow; use separately reviewed native SQL.")
		}
	}
	if err := mariaDBCheckGeneratedPrimaryKey(b, d); err != nil {
		return out, err
	}
	if b.Advanced != nil {
		sql, err := mariaDBPartitionAppendSQL(b, d)
		if err != nil {
			return out, err
		}
		out.SQL = []string{sql}
		out.Conditions = []tableedit.Condition{{Operation: tableedit.Operation{Kind: "addColumn", Column: &d.Columns[0]}}}
		out.Risks = append(out.Risks, "Apply compares retained rows per partition before and after this metadata-only operation. ALGORITHM=INSTANT and LOCK=NONE prevent fallback. MariaDB may use a noncanonical tablespace format that older servers cannot import.")
		return out, nil
	}
	if !b.Target.Create {
		if _, ok := mariaDBNativeStructure(b.NativeDefinition, mariaDBStructureMode(b), b.Target.Table); !ok {
			return out, errors.New("The complete native table definition has unmodeled clauses; use an explicitly reviewed native migration.")
		}
	}
	for _, column := range d.Columns {
		if column.Generated != nil && column.Generated.Storage != "none" {
			out.Risks = append(out.Risks, "MariaDB computes generated values from the reviewed expressions. Preview does not evaluate them. Stored generated values occupy table storage.")
			if !b.Target.Create {
				out.Risks = append(out.Risks, "When appending a virtual column, ALGORITHM=NOCOPY forbids a table rebuild and MariaDB can reject the operation.")
			}
			break
		}
	}
	if identityKey != nil {
		out.Risks = append(out.Risks, "MariaDB creates AUTO_INCREMENT and its reviewed PRIMARY KEY in the same CREATE TABLE statement. Future inserts use native allocation settings and may leave gaps.")
	}
	for _, change := range d.Changes {
		if change.Generated != nil {
			out.Consequences = append(out.Consequences, tableedit.Consequence{Kind: "valueGeneration", Object: b.Target.Table + "." + change.Name, Message: "The exact native generated expression is evaluated only during Apply or later writes. Its selected values may change; every other retained value and native counter must remain equal."})
		}
		if change.Identity != nil {
			out.Consequences = append(out.Consequences, tableedit.Consequence{Kind: "valueGeneration", Object: b.Target.Table + "." + change.Name, Message: "AUTO_INCREMENT creation/removal changes native future allocation and may reset its next counter. Existing IDs and current-session LAST_INSERT_ID remain exact; gaps are permitted, and no sequence value is advanced during Preview."})
		}
	}
	var identityEnable []tableedit.Operation
	if identityKey == nil {
		d, identityEnable, err = mariaDBIdentityDraft(b, d)
		if err != nil {
			return out, err
		}
	}
	planner := tableedit.PlanOperations
	if migration {
		planner = tableedit.PlanMigrationOperations
	}
	ops, refs, e := planner(b, d, "mariadb", load)
	if e != nil {
		return out, e
	}
	if d.NeedsAuthoringV4() {
		if err := mariaDBCheckDropColumn(b, d.Changes[0].Name); err != nil {
			return out, err
		}
	}
	ops = mariaDBIdentityOperations(ops, identityEnable)
	for _, edit := range d.Keys {
		if edit.Kind != "foreign" || edit.Action == "add" || b.Facts == nil {
			continue
		}
		for _, key := range b.Facts.Table.Constraints.Items {
			if key.Ref.Name != edit.Name || key.Target.Value == nil {
				continue
			}
			ref := tableedit.Target{Schema: key.Target.Value.Schema, Table: key.Target.Value.Name}
			if ref.Schema == b.Target.Schema && ref.Table == b.Target.Table {
				continue
			}
			found := false
			for _, prior := range refs {
				found = found || prior.Target.Schema == ref.Schema && prior.Target.Table == ref.Table
			}
			if !found {
				if len(refs) >= 16 {
					return out, tableedit.ErrUnsupported
				}
				observed, err := load(ref)
				if err != nil {
					return out, err
				}
				refs = append(refs, observed)
			}
		}
	}
	out.References = refs
	q := QuoteIdentifier(b.Target.Schema) + "." + QuoteIdentifier(b.Target.Table)
	for _, op := range ops {
		if e := ctx.Err(); e != nil {
			return out, e
		}
		if identityKey != nil && op.Kind == "addKey" && op.Key.Kind == "primary" {
			continue
		}
		sql := ""
		switch op.Kind {
		case "create":
			create := tableedit.Draft{AuthoringVersion: d.AuthoringVersion, Columns: d.Columns}
			if identityKey != nil {
				create.Keys = []tableedit.KeyEdit{*identityKey}
				op.Key = identityKey
			}
			v, _, e := s.StructureRender(b, create)
			if e != nil {
				return out, e
			}
			sql = strings.TrimPrefix(v[0], mariaDBDDLPrefix)
		case "addColumn":
			v, e := mariaDBStructureColumn(*op.Column)
			if e != nil {
				return out, e
			}
			sql = mariaDBAppendColumnSQL(q, v, *op.Column)
		case "dropColumn":
			sql = strings.TrimPrefix(mariaDBDropColumnSQL(b, op.Change.Name), mariaDBDDLPrefix)
			out.Risks = append(out.Risks, "Apply takes a bounded exclusive table lock, rechecks native dependencies and compares retained values (up to 100,000 rows and 32 MiB). The lock requires a compatible standalone InnoDB server and LOCK TABLES privilege. ALGORITHM=INSTANT prohibits a rebuild and has no fallback. Old bytes can remain in the tablespace.")
			out.Consequences = append(out.Consequences, tableedit.Consequence{Kind: "dataLoss", Object: b.Target.Table + "." + op.Change.Name, Message: "The selected column and its existing values become unavailable to SQL after native acknowledgement."})
		case "renameColumn":
			sql = "ALTER TABLE " + q + " RENAME COLUMN " + QuoteIdentifier(op.Change.Name) + " TO " + QuoteIdentifier(*op.Change.RenameTo) + ";"
		case "renameTable":
			sql = "RENAME TABLE " + q + " TO " + QuoteIdentifier(b.Target.Schema) + "." + QuoteIdentifier(*op.Name) + ";"
		case "changeColumn":
			change := op.Change
			if change.Type != nil || change.Nullable != nil || change.Generated != nil || change.Identity != nil || change.Unsigned != nil || change.Charset != nil || change.Collation != nil {
				var err error
				if _, exists := tableedit.FindColumn(b, change.Name); !exists && change.Identity != nil {
					for _, column := range d.Columns {
						if column.Name == change.Name {
							column.Identity = change.Identity
							var definition string
							definition, err = mariaDBStructureColumn(column)
							sql = "ALTER TABLE " + q + " MODIFY COLUMN " + definition + ";"
						}
					}
					if sql == "" {
						return out, tableedit.ErrUnsupported
					}
				} else {
					sql, err = mariaDBModifyColumn(ctx, b, *change)
				}
				if err != nil {
					return out, err
				}
				break
			}
			if change.Default == nil {
				return out, tableedit.ErrUnsupported
			}
			sql = "ALTER TABLE " + q + " ALTER COLUMN " + QuoteIdentifier(change.Name)
			if change.Default.Kind == "none" {
				sql += " DROP DEFAULT;"
			} else {
				old, ok := tableedit.FindColumn(b, change.Name)
				if !ok {
					return out, tableedit.ErrUnsupported
				}
				typ, ok := tableedit.ColumnType(old, "mariadb")
				if !ok || old.Nullable.Value == nil {
					return out, tableedit.ErrUnsupported
				}
				col := tableedit.Column{Name: change.Name, Type: typ, Nullable: *old.Nullable.Value, Default: *change.Default}
				rendered, e := mariaDBStructureColumn(col)
				if e != nil {
					return out, e
				}
				col.Default = tableedit.Default{Kind: "none"}
				prefix, e := mariaDBStructureColumn(col)
				if e != nil || !strings.HasPrefix(rendered, prefix+" DEFAULT ") {
					return out, tableedit.ErrUnsupported
				}
				sql += " SET DEFAULT " + strings.TrimPrefix(rendered, prefix+" DEFAULT ") + ";"
			}
		case "dropIndex":
			sql = "ALTER TABLE " + q + " DROP INDEX " + QuoteIdentifier(op.Index.Name) + ";"
		case "addIndex":
			if op.Index.Definition != nil {
				var err error
				sql, err = mariaDBRichIndex(tableedit.PlanningSource(b, d, "mariadb"), *op.Index)
				if err != nil {
					return out, err
				}
				break
			}
			sql = "CREATE INDEX " + QuoteIdentifier(op.Index.Name) + " USING BTREE ON " + q + " (" + mariaDBQuotedColumns(op.Index.Columns) + ");"
		case "dropKey":
			drop := "DROP INDEX " + QuoteIdentifier(op.Key.Name)
			if op.Key.Kind == "primary" {
				drop = "DROP PRIMARY KEY"
			}
			if op.Key.Kind == "foreign" {
				drop = "DROP FOREIGN KEY " + QuoteIdentifier(op.Key.Name)
			}
			sql = "ALTER TABLE " + q + " " + drop + ";"
		case "addKey":
			k := op.Key
			definition := "CONSTRAINT " + QuoteIdentifier(k.Name) + " "
			switch k.Kind {
			case "primary":
				definition = "PRIMARY KEY (" + mariaDBQuotedColumns(k.Columns) + ")"
			case "unique":
				definition += "UNIQUE (" + mariaDBQuotedColumns(k.Columns) + ")"
			case "foreign":
				enabled := false
				for _, o := range b.Facts.EngineContext {
					enabled = enabled || o.Name == "foreignKeyChecks" && o.Value == "1"
				}
				if !enabled {
					return out, errors.New("Foreign-key authoring requires foreign_key_checks=1 already active; no check is enabled or disabled implicitly.")
				}
				definition += "FOREIGN KEY (" + mariaDBQuotedColumns(k.Columns) + ") REFERENCES " + QuoteIdentifier(k.Reference.Schema) + "." + QuoteIdentifier(k.Reference.Table) + " (" + mariaDBQuotedColumns(k.ReferenceColumns) + ") ON UPDATE " + k.OnUpdate + " ON DELETE " + k.OnDelete
			default:
				return out, tableedit.ErrUnsupported
			}
			sql = "ALTER TABLE " + q + " ADD " + definition + ";"
		default:
			return out, tableedit.ErrUnsupported
		}
		if len(sql) == 0 {
			return out, tableedit.ErrInvalid
		}
		out.SQL = append(out.SQL, mariaDBDDLPrefix+sql)
		condition := tableedit.Condition{Operation: op}
		if op.Kind == "create" {
			condition.Columns = d.Columns
		}
		out.Conditions = append(out.Conditions, condition)
	}
	return out, nil
}
func mariaDBDefaultMatches(c sc.Column, want tableedit.Default, facts *tableedit.Facts) bool {
	if c.Default.Value == nil {
		return false
	}
	d := c.Default.Value
	switch want.Kind {
	case "none":
		return d.Kind == "none" || c.Nullable.Value != nil && *c.Nullable.Value && d.Kind == "sqlNull"
	case "null":
		return d.Kind == "sqlNull"
	case "text":
		return d.Kind == "literal" && d.Encoding == "text" && d.Value != nil && want.Value != nil && *d.Value == *want.Value
	case "numeric":
		if d.Kind != "literal" || d.Value == nil || want.Value == nil {
			return false
		}
		a, ok := new(big.Rat).SetString(*d.Value)
		b, other := new(big.Rat).SetString(*want.Value)
		return ok && other && a.Cmp(b) == 0
	case "boolean":
		return d.Kind == "literal" && d.Value != nil && want.Value != nil && (*want.Value == "true" && *d.Value == "1" || *want.Value == "false" && *d.Value == "0")
	case "expression":
		return d.Kind == "expression" && d.Expression != nil && want.Value != nil && tableedit.SameCatalogExpression("mariadb", d.Expression.Text, *want.Value, facts)
	}
	return false
}
func (s *Session) StructureApply(ctx context.Context, b tableedit.Baseline, sql []string) tableedit.Execution {
	return s.applyMariaDBStructureStep(ctx, b, sql, nil)
}
func (s *Session) applyMariaDBStructureStep(ctx context.Context, b tableedit.Baseline, sql []string, refs []tableedit.Baseline, conditions ...tableedit.Condition) tableedit.Execution {
	return s.applyMariaDBStructureUnit(ctx, b, sql, refs, nil, nil, conditions...)
}
func (s *Session) applyMariaDBStructureUnit(ctx context.Context, b tableedit.Baseline, sql []string, refs []tableedit.Baseline, backfill *mariaDBBackfillProof, progress func(string), conditions ...tableedit.Condition) tableedit.Execution {
	if len(conditions) == 1 && conditions[0].MariaDBTimestampHistoryAppend {
		if len(refs) != 0 || backfill != nil {
			return tableedit.Execution{State: "notStarted", Message: tableedit.ErrUnsupported.Error()}
		}
		return s.applyMariaDBTimestampHistoryAppend(ctx, b, sql, conditions[0], progress)
	}
	if len(conditions) == 1 && conditions[0].MariaDBStoredAppend {
		if len(refs) != 0 || backfill != nil {
			return tableedit.Execution{State: "notStarted", Message: tableedit.ErrUnsupported.Error()}
		}
		return s.applyMariaDBStoredAppend(ctx, b, sql, conditions[0], progress)
	}
	if len(conditions) == 1 && conditions[0].MariaDBNativeStorageAppend != "" {
		if conditions[0].Operation.Kind != "addColumn" || conditions[0].MariaDBNativeStorageAppend != mariaDBNativeStorageAppendEngine(b) || len(refs) != 0 || backfill != nil {
			return tableedit.Execution{State: "notStarted", Message: tableedit.ErrUnsupported.Error()}
		}
		return s.applyMariaDBNativeStorageAppend(ctx, b, sql, conditions[0], progress)
	}
	if len(conditions) == 1 && conditions[0].Operation.Kind == "dropTable" {
		return s.applyMariaDBDropTable(ctx, b, sql, conditions[0].NativeTargetID, progress)
	}
	ctx, cancel := context.WithTimeout(ctx, ExecuteTimeout)
	defer cancel()
	nativeRebuild := len(conditions) == 1 && conditions[0].Operation.Kind == "nativeRebuild"
	reconstruction := nativeRebuild || len(conditions) == 1 && conditions[0].Operation.Kind == "reorder"
	mixedReconstruction := reconstruction && conditions[0].MariaDBMixedRebuild
	identityChange := len(conditions) == 1 && conditions[0].Operation.Change != nil && mariaDBIdentityChange(*conditions[0].Operation.Change)
	identityEnable := identityChange && conditions[0].Operation.Change.Identity.Kind == "autoIncrement"
	lockedIdentity := reconstruction || identityChange
	var drop *tableedit.ColumnChange
	if len(conditions) == 1 && conditions[0].Operation.Kind == "dropColumn" {
		drop = conditions[0].Operation.Change
		if drop == nil || !drop.Drop || len(sql) != 1 || sql[0] != mariaDBDropColumnSQL(b, drop.Name) {
			return tableedit.Execution{State: "notStarted", Message: "The retained MariaDB column removal is invalid."}
		}
	}
	dispatched, applied, changedAfterNativeError := false, false, false
	var lockedObservation *tableedit.Baseline
	proofMessage := ""
	response := s.executeWith(ctx, protocol.Command{Type: "structure.apply"}, func(_ *collector, _ *wire.Result) error {
		if len(sql) != 1 || !strings.HasPrefix(sql[0], mariaDBDDLPrefix) {
			return &adapter.ConnectionError{Category: "validation", Message: "The retained native DDL unit is invalid."}
		}
		if reconstruction {
			condition := conditions[0]
			expected, err := mariaDBReconstructionSQL(b, condition.ColumnOrder, nativeRebuild, condition.MariaDBMixedRebuild)
			if err != nil || sql[0] != expected || !tableedit.IsDigest(condition.AdvancedDataProof) || len(refs) != 0 ||
				!mariaDBStructureIdentityGrants(b) || mixedReconstruction && (backfill != nil || s.TransactionStatus() != "idle") {
				return &adapter.ConnectionError{Category: "validation", Message: "The retained native reconstruction proof is invalid."}
			}
		}

		if identityChange {
			condition := conditions[0]
			expected, err := mariaDBIdentityChangeSQL(b, *condition.Operation.Change)
			if err != nil || sql[0] != expected || condition.Operation.Kind != "changeColumn" || b.NativeTargetID == "" || condition.NativeTargetID != b.NativeTargetID ||
				len(refs) != 0 || backfill != nil || !mariaDBStructureIdentityGrants(b) || s.TransactionStatus() != "idle" {
				return &adapter.ConnectionError{Category: "validation", Message: "The retained AUTO_INCREMENT proof or idle owner is unavailable."}
			}
		}
		var rangeCheck *tableedit.ValidationCheck
		narrowing := len(conditions) == 1 && conditions[0].MariaDBIntegerNarrowing
		varcharNarrowing := len(conditions) == 1 && conditions[0].MariaDBVarcharNarrowing
		decimalNarrowing := len(conditions) == 1 && conditions[0].MariaDBDecimalNarrowing
		charset := len(conditions) == 1 && conditions[0].Operation.Change != nil && conditions[0].Operation.Change.Charset != nil
		var sourceProjection *mariaDBStructureProjection
		conversionRebuild := narrowing || varcharNarrowing || decimalNarrowing || charset
		virtualCheck := ""
		collation := !charset && len(conditions) == 1 && conditions[0].Operation.Change != nil && conditions[0].Operation.Change.Collation != nil
		if collation {
			expected, err := mariaDBCollationReview(b, *conditions[0].Operation.Change)
			if err != nil || expected != sql[0] || conditions[0].Operation.Kind != "changeColumn" ||
				len(refs) != 0 || backfill != nil || conditions[0].NativeTargetID != b.NativeTargetID {
				return tableedit.ErrUnsupported
			}
		}
		if len(conditions) == 1 && conditions[0].Operation.Change != nil && conditions[0].Operation.Change.Generated != nil {
			expected, check, err := mariaDBVirtualExpressionReview(ctx, b, *conditions[0].Operation.Change)
			if err != nil || expected != sql[0] || conditions[0].Operation.Kind != "changeColumn" || len(refs) != 0 || backfill != nil || conditions[0].NativeTargetID != b.NativeTargetID {
				return tableedit.ErrUnsupported
			}
			virtualCheck = check
		}
		if conversionRebuild || len(conditions) == 1 && conditions[0].Operation.Change != nil && conditions[0].Operation.Change.Unsigned != nil {
			condition := conditions[0]
			if condition.Operation.Kind != "changeColumn" || condition.Operation.Change == nil || len(refs) != 0 || backfill != nil ||
				narrowing != mariaDBIntegerNarrowing(*condition.Operation.Change) || conversionRebuild && condition.NativeTargetID != b.NativeTargetID ||
				(varcharNarrowing || decimalNarrowing) && s.TransactionStatus() != "idle" {
				return tableedit.ErrUnsupported
			}
			var expected string
			var check tableedit.ValidationCheck
			var err error
			if charset {
				var operation mariaDBCharsetConversion
				expected, check, operation, err = mariaDBCharsetReview(b, *condition.Operation.Change)
				sourceProjection = &mariaDBStructureProjection{column: operation.column, kind: "varchar", expression: operation.projection(), warning: errMariaDBCharsetValues}
			} else if varcharNarrowing {
				expected, check, err = mariaDBVarcharNarrowingReview(b, *condition.Operation.Change)
			} else if decimalNarrowing {
				var projection mariaDBStructureProjection
				expected, check, projection, err = mariaDBDecimalNarrowingReview(b, *condition.Operation.Change)
				sourceProjection = &projection
			} else {
				expected, check, err = mariaDBIntegerConversionReview(b, *condition.Operation.Change)
			}
			if err != nil || expected != sql[0] {
				return tableedit.ErrUnsupported
			}
			rangeCheck = &check
		}
		varcharWiden := len(conditions) == 1 && conditions[0].MariaDBVarcharWiden
		if varcharWiden {
			condition := conditions[0]
			if condition.Operation.Kind != "changeColumn" || condition.Operation.Change == nil ||
				condition.NativeTargetID != b.NativeTargetID || len(refs) != 0 || backfill != nil ||
				s.TransactionStatus() != "idle" {
				return tableedit.ErrUnsupported
			}
			expected, err := mariaDBVarcharWidenSQL(b, *condition.Operation.Change)
			if err != nil || expected != sql[0] {
				return tableedit.ErrUnsupported
			}
		}
		identityBound := virtualCheck != "" || collation || varcharWiden
		for _, ref := range append(append([]tableedit.Baseline(nil), refs...), b) {
			fresh, e := s.readMariaDBStructure(ref.Target, s.readStructureFacts)
			if e != nil {
				return e
			}
			if fresh.Fingerprint != ref.Fingerprint {
				return &adapter.ConnectionError{Category: "conflict", Message: tableedit.ErrStale.Error()}
			}
		}
		if len(conditions) == 1 && conditions[0].MariaDBCreateEngine != "" {
			if err := s.readMariaDBExplicitCreateEngine(conditions[0].MariaDBCreateEngine); err != nil {
				return err
			}
		}
		if len(conditions) == 1 && conditions[0].MariaDBTimestampHistory {
			condition := conditions[0]
			if len(sql) != 1 || len(refs) != 0 || condition.Operation.Kind != "create" || condition.Operation.Key == nil {
				return tableedit.ErrInvalid
			}
			draft := tableedit.Draft{AuthoringVersion: 3, MariaDBTimestampHistory: true, Columns: condition.Columns, Keys: []tableedit.KeyEdit{*condition.Operation.Key}}
			exact, _, err := s.StructureRender(b, draft)
			if err != nil || len(exact) != 1 || exact[0] != sql[0] {
				return tableedit.ErrInvalid
			}
			if err := s.readMariaDBExplicitCreateEngine("InnoDB"); err != nil {
				return err
			}
		}
		var retained *mariaDBStructureRows
		expectedAllocation := ""
		var retainedPartitions map[string]*mariaDBStructureRows
		if b.Advanced != nil {
			if len(conditions) != 1 || conditions[0].Operation.Kind != "addColumn" || conditions[0].Operation.Column == nil {
				return tableedit.ErrUnsupported
			}
			expected, err := mariaDBPartitionAppendSQL(b, tableedit.Draft{Columns: []tableedit.Column{*conditions[0].Operation.Column}})
			if err != nil || sql[0] != expected {
				return tableedit.ErrUnsupported
			}
			retainedPartitions, err = s.captureMariaDBPartitionRows(b)
			if err != nil {
				return err
			}
			fresh, err := s.readMariaDBStructure(b.Target, s.readStructureFacts)
			if err != nil {
				return err
			}
			if fresh.Fingerprint != b.Fingerprint {
				return &adapter.ConnectionError{Category: "conflict", Message: tableedit.ErrStale.Error()}
			}
		}
		locked := false
		defer func() {
			if locked && !s.releaseMariaDBStructureLock() && applied {
				proofMessage = "The native phase was acknowledged, but release of its table lock could not be verified. The owner was closed. Reconcile before further work."
			}
		}()
		excluded := []string{}
		if len(conditions) == 1 && conditions[0].Operation.Kind == "backfill" {
			if conditions[0].Operation.Name == nil {
				return tableedit.ErrUnsupported
			}
			excluded = append(excluded, *conditions[0].Operation.Name)
		}
		generation := len(conditions) == 1 && conditions[0].Operation.Change != nil && (conditions[0].Operation.Change.Generated != nil || conditions[0].Operation.Change.Identity != nil)
		if generation && conditions[0].Operation.Change.Generated != nil && conditions[0].Operation.Change.Generated.Storage != "none" {
			excluded = append(excluded, conditions[0].Operation.Change.Name)
		}
		if backfill == nil && generation && !identityChange && virtualCheck == "" {
			var e error
			retained, e = s.captureMariaDBStructureRows(b, excluded...)
			if e != nil {
				return e
			}
		}
		if ctx.Err() != nil {
			return &adapter.ConnectionError{Category: "cancelled", Message: "Cancelled before native DDL dispatch."}
		}
		matchReviewedIdentity := func() bool {
			if identityChange {
				identity, err := s.readMariaDBTableIdentity(b.Target)
				return err == nil && identity == conditions[0].NativeTargetID
			}
			identity, err := s.mariaDBReorderIdentity(b)
			return err == nil && identity == conditions[0].AdvancedDataProof
		}
		execute := func() error {
			if drop != nil {
				if err := s.acquireMariaDBStandaloneWriteLock(b); err != nil {
					return err
				}
				locked = true
				fresh, err := s.readLockedMariaDBStructure(ctx, b.Target)
				if err != nil || fresh.Fingerprint != b.Fingerprint || mariaDBCheckDropColumn(fresh, drop.Name) != nil {
					return &adapter.ConnectionError{Category: "conflict", Message: tableedit.ErrStale.Error()}
				}
				excluded = append(excluded, drop.Name)
				retained, err = s.captureMariaDBStructureRows(fresh, excluded...)
				if err != nil {
					return err
				}
			}
			if lockedIdentity || identityBound || conversionRebuild {
				if err := s.mariaDBInnoDBWriteLockControls(); err != nil {
					return err
				}
			}
			if backfill != nil || rangeCheck != nil || lockedIdentity || identityBound {
				if err := s.acquireMariaDBStructureLock(b, false); err != nil {
					return err
				}
				locked = true
			}
			if backfill != nil {
				if err := s.verifyLockedMariaDBBackfillTarget(ctx, b); err != nil {
					return err
				}
				var err error
				retained, err = s.captureMariaDBBackfillBefore(b, backfill, excluded)
				if err != nil {
					return err
				}
				if ctx.Err() != nil {
					return &adapter.ConnectionError{Category: "cancelled", Message: "Cancelled before the locked backfill phase was sent."}
				}
			}
			if identityBound {
				fresh, err := s.readLockedMariaDBStructure(ctx, b.Target)
				identity, identityErr := s.readMariaDBTableIdentity(b.Target)
				if err != nil || fresh.Fingerprint != b.Fingerprint || identityErr != nil || identity != b.NativeTargetID {
					return &adapter.ConnectionError{Category: "conflict", Message: tableedit.ErrStale.Error()}
				}
				retained, err = s.captureMariaDBStructureRows(fresh, excluded...)
				if err != nil {
					return err
				}
				if varcharWiden && (retained.lastID == nil || retained.counter != nil) {
					return tableedit.ErrUnsupported
				}
				if virtualCheck != "" {
					if err := s.checkMariaDBVirtualExpressionValues(virtualCheck); err != nil {
						proofMessage = "The new VIRTUAL expression could not be evaluated and proven to fit its unchanged integer type. No native DDL was sent."
						return err
					}
				}
			}
			if rangeCheck != nil {
				fresh, err := s.readLockedMariaDBStructure(ctx, b.Target)
				if err != nil {
					return err
				}
				if fresh.Fingerprint != b.Fingerprint {
					return &adapter.ConnectionError{Category: "conflict", Message: tableedit.ErrStale.Error()}
				}
				if conversionRebuild {
					identity, err := s.readMariaDBTableIdentity(b.Target)
					if err != nil || identity != conditions[0].NativeTargetID {
						return &adapter.ConnectionError{Category: "conflict", Message: tableedit.ErrStale.Error()}
					}
				}
				count, err := s.mariaDBConversionCount(*rangeCheck)
				if err != nil {
					return err
				}
				if count != "0" {
					proofMessage = mariaDBConversionFailure(rangeCheck.ID) + " No native DDL was sent."
					return &adapter.ConnectionError{Category: "validation", Message: proofMessage}
				}
				retained, err = s.captureMariaDBStructureRowsScoped(fresh, "", mariaDBStructureRowLimit, mariaDBStructureRowBytes, sourceProjection)
				if err != nil {
					if errors.Is(err, errMariaDBCharsetValues) {
						proofMessage = err.Error() + " No native DDL was sent."
					}
					return err
				}
				if (charset || varcharNarrowing || decimalNarrowing) && retained.lastID == nil || (varcharNarrowing || decimalNarrowing) && retained.counter != nil {
					return tableedit.ErrUnsupported
				}
				if ctx.Err() != nil {
					return &adapter.ConnectionError{Category: "cancelled", Message: "Cancelled before the locked conversion was sent."}
				}
			}
			if lockedIdentity {
				fresh, err := s.readLockedMariaDBStructure(ctx, b.Target)
				if err != nil || fresh.Fingerprint != b.Fingerprint || !matchReviewedIdentity() {
					return &adapter.ConnectionError{Category: "conflict", Message: "The reviewed MariaDB table identity or definition changed."}
				}
				retained, err = s.captureMariaDBStructureRows(fresh)
				if err != nil {
					return err
				}
				if mixedReconstruction && (retained.counter != nil || retained.lastID == nil) {
					return tableedit.ErrUnsupported
				}
				if identityEnable {
					if retained.counter != nil || retained.lastID == nil {
						return &adapter.ConnectionError{Category: "validation", Message: "The owner LAST_INSERT_ID and absence of an AUTO_INCREMENT counter must be verified before COPY."}
					}
					expectedAllocation, err = s.mariaDBIdentityEnableNext(fresh, conditions[0].Operation.Change.Name)
					if err != nil {
						var validation *adapter.ConnectionError
						if errors.As(err, &validation) {
							proofMessage = validation.Message
						}
						return err
					}
				} else if identityChange && (retained.lastID == nil || !mariaDBIdentityRemovalCounterKnown(retained.counter)) {
					return &adapter.ConnectionError{Category: "validation", Message: "The owner LAST_INSERT_ID and next AUTO_INCREMENT counter must be known before this removal."}
				}
			}
			if progress != nil {
				progress("running")
			}
			if ctx.Err() != nil {
				return &adapter.ConnectionError{Category: "cancelled", Message: "Cancelled before native DDL dispatch."}
			}
			dispatched = true
			r, e := s.work.client.Execute(sql[0])
			if r != nil {
				if (nativeRebuild || mixedReconstruction) && r.Warnings != 0 {
					proofMessage = "MariaDB acknowledged the native reconstruction with warnings. Reconcile before further work."
				} else if (rangeCheck != nil || identityChange || identityBound) && r.Warnings != 0 {
					proofMessage = "MariaDB acknowledged the column change with warnings. Reconcile before further work."
				}
				r.Close()
			}
			return e
		}
		var err error
		if s.structureExecuteOverride != nil {
			err = s.structureExecuteOverride(execute)
		} else {
			err = execute()
		}
		if err != nil {
			var rejection *wire.MyError
			if (lockedIdentity || identityBound || conversionRebuild) && dispatched && errors.As(err, &rejection) && !s.closed.Load() {
				fresh, loadError := s.readLockedMariaDBStructure(ctx, b.Target)
				changedAfterNativeError = loadError != nil || fresh.Fingerprint != b.Fingerprint
				if lockedIdentity {
					changedAfterNativeError = changedAfterNativeError || !matchReviewedIdentity()
				}
				if identityBound || conversionRebuild {
					identity, identityErr := s.readMariaDBTableIdentity(b.Target)
					changedAfterNativeError = changedAfterNativeError || identityErr != nil || identity != b.NativeTargetID
				}
				if (charset || decimalNarrowing) && !changedAfterNativeError {
					count, proofErr := s.mariaDBConversionCount(*rangeCheck)
					changedAfterNativeError = proofErr != nil || count != "0"
				}
				if (identityChange || conversionRebuild || varcharWiden || mixedReconstruction) && !changedAfterNativeError {
					observed, captureErr := s.captureMariaDBStructureRowsScoped(fresh, "", mariaDBStructureRowLimit, mariaDBStructureRowBytes, sourceProjection)
					changedAfterNativeError = captureErr != nil || !retained.preserved(observed)
				}
			}
			return err
		}
		applied = true
		if progress != nil {
			progress("acknowledged")
		}
		if drop != nil {
			observed, err := s.readLockedMariaDBStructure(ctx, b.Target)
			if err != nil || !tableedit.ValidBaseline(observed) || !mariaDBTypedStructurePreserved(b, observed, conditions[0]) || !mariaDBNativeStructurePreserved(b, observed, conditions[0]) {
				proofMessage = "MariaDB acknowledged the column removal, but complete native metadata preservation could not be verified under the table lock. Reconcile before further work."
				return err
			}
		}
		if retained != nil {
			after, e := s.captureMariaDBStructureRows(b, excluded...)
			if e != nil || !mariaDBStructureDataPreserved(b, retained, after, conditions) ||
				identityEnable && (after.counter == nil || *after.counter != expectedAllocation) {
				proofMessage = "Native DDL was acknowledged, but exact retained rows, AUTO_INCREMENT or current-session LAST_INSERT_ID preservation could not be verified. Reconcile without rollback or retry assumptions."
				if e != nil {
					return e
				}
			}
		}
		if rangeCheck != nil || identityBound {
			fresh, err := s.readLockedMariaDBStructure(ctx, b.Target)
			if err != nil || !mariaDBTypedStructurePreserved(b, fresh, conditions[0]) || !mariaDBNativeStructurePreserved(b, fresh, conditions[0]) {
				proofMessage = "MariaDB acknowledged the column change, but its complete native definition could not be verified under the write lock. Reconcile before further work."
				return err
			}
			if conversionRebuild {
				identity, err := s.readMariaDBTableIdentity(b.Target)
				if err != nil || identity == b.NativeTargetID {
					proofMessage = "MariaDB acknowledged the conversion, but the rebuilt InnoDB dictionary identity could not be verified. Reconcile before further work."
					return err
				}
				fresh.NativeTargetID = identity
				lockedObservation = &fresh
			}
			if identityBound {
				identity, err := s.readMariaDBTableIdentity(b.Target)
				if err != nil || identity != b.NativeTargetID {
					proofMessage = "MariaDB acknowledged the column change, but preservation of the original InnoDB dictionary identity could not be verified. Reconcile before further work."
					return err
				}
				if varcharWiden {
					fresh.NativeTargetID = identity
					lockedObservation = &fresh
				}
			}
		}
		if reconstruction {
			condition := conditions[0]
			fresh, err := s.readLockedMariaDBStructure(ctx, b.Target)
			identity, identityError := s.mariaDBReorderIdentity(b)
			if err != nil || identityError != nil || identity == condition.AdvancedDataProof ||
				mixedReconstruction && nativeRebuild && fresh.NativeDefinition != b.NativeDefinition ||
				!tableedit.VerifyColumnOrder(b, fresh, condition.ColumnOrder, false) || !mariaDBNativeStructurePreserved(b, fresh, condition) {
				proofMessage = "MariaDB acknowledged the ALTER, but the exact rebuilt table identity or preserved native schema could not be verified. Reconcile before further work."
				return nil
			}
			if (nativeRebuild || mixedReconstruction) && proofMessage == "" {
				fresh.NativeTargetID, err = s.readMariaDBTableIdentity(b.Target)
				if err != nil || fresh.NativeTargetID == b.NativeTargetID || !tableedit.ValidBaseline(fresh) {
					proofMessage = "MariaDB acknowledged the native rebuild, but its new table identity or complete observation could not be verified under the lock. Reconcile before further work."
					return err
				}
				lockedObservation = &fresh
			}
		}

		if identityChange {
			condition := conditions[0]
			fresh, err := s.readLockedMariaDBStructure(ctx, b.Target)
			physicalID, identityErr := s.readMariaDBTableIdentity(b.Target)
			if err != nil || identityErr != nil || (physicalID != condition.NativeTargetID) != identityEnable ||
				!tableedit.ValidBaseline(fresh) || !mariaDBTypedStructurePreserved(b, fresh, condition) ||
				!mariaDBNativeStructurePreserved(b, fresh, condition) {
				proofMessage = "MariaDB acknowledged the AUTO_INCREMENT change, but its physical identity or complete native definition could not be verified under the write lock. Reconcile before further work."
				return err
			}
			if identityEnable {
				if !mariaDBIdentityEnableCounterMatches(fresh, expectedAllocation) || s.mariaDBIdentityUnitAllocation() != nil {
					proofMessage = "MariaDB acknowledged COPY, but its exact initial allocation or unchanged allocation controls could not be verified. Reconcile before further work."
				}
				if proofMessage == "" {
					fresh.NativeTargetID = physicalID
					lockedObservation = &fresh
				}
			}
		}
		if retainedPartitions != nil {
			after, err := s.captureMariaDBPartitionRows(b)
			for name, before := range retainedPartitions {
				if err != nil || !before.preserved(after[name]) {
					proofMessage = "Native DDL was acknowledged, but exact retained rows could not be verified for every partition. Reconcile before further work."
					return err
				}
			}
		}
		if len(excluded) == 1 && conditions[0].Operation.Kind == "backfill" {
			q := QuoteIdentifier(b.Target.Schema) + "." + QuoteIdentifier(b.Target.Table)
			result, err := s.work.client.Execute("SELECT 1 FROM " + q + " WHERE " + QuoteIdentifier(excluded[0]) + " IS NULL LIMIT 1")
			if err != nil {
				proofMessage = "The backfill write was acknowledged, but remaining NULL values could not be checked. Reconcile before enforcing NOT NULL."
				return err
			}
			defer result.Close()
			if result.RowNumber() != 0 {
				proofMessage = "The backfill write was acknowledged and NULL values remain. Reconcile before enforcing NOT NULL."
				return nil
			}
			if backfill != nil && proofMessage == "" {
				backfill.updated, err = s.captureMariaDBStructureRows(b)
				if err != nil {
					proofMessage = "The backfill write was acknowledged, but the exact backfilled rows could not be verified. Reconcile before enforcing NOT NULL."
					return err
				}
			}
		}
		return nil
	})
	if applied {
		if proofMessage != "" {
			lockedObservation = nil
		}
		return tableedit.Execution{State: "applied", Message: proofMessage, Observation: lockedObservation}
	}
	if !dispatched {
		if proofMessage != "" {
			return tableedit.Execution{State: "notStarted", Message: proofMessage}
		}
		return tableedit.Execution{State: "notStarted", Message: "No native DDL was sent (" + response.Category + "). Reconcile and prepare a new preview."}
	}
	if changedAfterNativeError || response.OutcomeUnknown || !response.Connected {
		return tableedit.Execution{State: "unknown", Message: "Native DDL acknowledgement was lost; the change may have been applied. Reconcile without retrying."}
	}
	return tableedit.Execution{State: "failed", Message: "MariaDB rejected this DDL unit (SQLSTATE " + response.SQLState + "). Earlier acknowledged units are not rolled back; no retry was attempted."}
}
func (s *Session) StructureApplySteps(ctx context.Context, b tableedit.Baseline, p tableedit.Plan) []tableedit.Execution {
	return s.applyMariaDBStructureSteps(ctx, b, p, nil)
}

func (s *Session) applyMariaDBStructureSteps(ctx context.Context, b tableedit.Baseline, p tableedit.Plan, progress func(int, string)) []tableedit.Execution {
	if len(p.Conditions) != len(p.SQL) {
		return []tableedit.Execution{{State: "notStarted", Message: "The retained native preservation conditions are invalid."}}
	}
	if len(p.Conditions) == 1 && p.Conditions[0].MariaDBMigrationCreate {
		x := s.applyMariaDBMigrationCreate(ctx, b, p)
		if x.State == "applied" && x.Message == "" && s.afterStructureStep != nil {
			s.afterStructureStep(0)
		}
		return []tableedit.Execution{x}
	}
	if len(p.Conditions) == 1 && p.Conditions[0].MariaDBOrdinaryMigration {
		var stepProgress func(string)
		if progress != nil {
			stepProgress = func(phase string) { progress(0, phase) }
		}
		x := s.applyMariaDBOrdinaryMigration(ctx, b, p.SQL[0], p.Conditions[0], stepProgress)
		if x.Observation != nil && s.afterStructureStep != nil {
			s.afterStructureStep(0)
		}
		return []tableedit.Execution{x}
	}
	current := b
	refs := append([]tableedit.Baseline(nil), p.References...)
	out := []tableedit.Execution{}
	var backfill *mariaDBBackfillProof
	method := ""
	if len(p.Conditions) == 1 {
		switch p.Conditions[0].Operation.Kind {
		case "reorder":
			method = mariaDBNumericReorderMethod
			if p.Conditions[0].MariaDBMixedRebuild {
				method = mariaDBMixedReorderMethod
			}
		case "nativeRebuild":
			method = mariaDBNumericRebuildMethod
			if p.Conditions[0].MariaDBMixedRebuild {
				method = mariaDBMixedRebuildMethod
			}
		}
	}
	if method != "" && (p.Reconstruction == nil || p.Reconstruction.Method != method) ||
		method == "" && p.Reconstruction != nil && (p.Reconstruction.Method == mariaDBNumericReorderMethod || p.Reconstruction.Method == mariaDBNumericRebuildMethod ||
			p.Reconstruction.Method == mariaDBMixedRebuildMethod || p.Reconstruction.Method == mariaDBMixedReorderMethod) {
		return []tableedit.Execution{{State: "notStarted", Message: "The retained native reconstruction plan is invalid."}}
	}
	for _, condition := range p.Conditions {
		if (condition.MariaDBVarcharNarrowing || condition.MariaDBDecimalNarrowing) && (len(p.Conditions) != 1 || !p.Destructive || p.Reconstruction != nil) {
			return []tableedit.Execution{{State: "notStarted", Message: "The retained MariaDB narrowing plan is invalid."}}
		}
		if condition.MariaDBMixedRebuild && ((method != mariaDBMixedRebuildMethod && method != mariaDBMixedReorderMethod) || !p.Destructive) {
			return []tableedit.Execution{{State: "notStarted", Message: "The retained MariaDB mixed reconstruction plan is invalid."}}
		}
		if condition.MariaDBTimestampHistoryAppend && (len(p.Conditions) != 1 || !p.Destructive || p.Reconstruction != nil) {
			return []tableedit.Execution{{State: "notStarted", Message: "The retained MariaDB timestamp history append plan is invalid."}}
		}
		if condition.MariaDBVarcharWiden && (len(p.Conditions) != 1 || p.Destructive || p.Reconstruction != nil) {
			return []tableedit.Execution{{State: "notStarted", Message: "The retained MariaDB VARCHAR widening plan is invalid."}}
		}
		if condition.MariaDBTimestampHistory && (len(p.Conditions) != 1 || !p.Destructive || p.Reconstruction != nil) {
			return []tableedit.Execution{{State: "notStarted", Message: "The retained MariaDB system-versioned CREATE plan is invalid."}}
		}
		if condition.Operation.Change != nil && mariaDBIdentityChange(*condition.Operation.Change) &&
			(len(p.Conditions) != 1 || p.Reconstruction != nil || !p.Destructive) {
			return []tableedit.Execution{{State: "notStarted", Message: "The retained MariaDB AUTO_INCREMENT plan is invalid."}}
		}
	}

	if p.Reconstruction != nil && p.Reconstruction.Method == "mariadb-native-backfill" {
		if len(p.Conditions) != 3 || p.Conditions[1].Operation.Kind != "backfill" || p.Conditions[1].Operation.Name == nil {
			return []tableedit.Execution{{State: "notStarted", Message: "The retained MariaDB backfill conditions are invalid."}}
		}
		backfill = &mariaDBBackfillProof{}
	}
	for i, sql := range p.SQL {
		if ctx.Err() != nil {
			return append(out, tableedit.Execution{State: "notStarted", Message: "Cancelled before the next native DDL unit."})
		}
		var stepProgress func(string)
		if progress != nil {
			progress(i, "metadataRecheck")
			stepProgress = func(phase string) { progress(i, phase) }
		}
		x := s.applyMariaDBStructureUnit(ctx, current, []string{sql}, refs, backfill, stepProgress, p.Conditions[i])
		out = append(out, x)
		if x.State != "applied" || x.Message != "" {
			break
		}
		condition := p.Conditions[i]
		if condition.MariaDBVarcharWiden {
			if s.afterStructureStep != nil {
				s.afterStructureStep(i)
			}
			break // Only the original observation from the owner lock is returned.
		}
		if condition.MariaDBTimestampHistoryAppend {
			break // The original observation includes lock-bound history and period proof.
		}
		if condition.MariaDBNativeStorageAppend != "" || condition.MariaDBIntegerNarrowing || condition.MariaDBVarcharNarrowing || condition.MariaDBDecimalNarrowing || condition.MariaDBStoredAppend {
			break // COPY verified the complete metadata and rows under the owner lock.
		}
		if condition.Operation.Change != nil && (mariaDBSignednessChange(*condition.Operation.Change) || mariaDBIdentityChange(*condition.Operation.Change) || mariaDBCollationChange(*condition.Operation.Change) || condition.Operation.Change.Generated != nil) {
			break // The isolated change verified its metadata under its write lock.
		}
		if condition.Operation.Kind == "dropTable" || condition.Operation.Kind == "nativeRebuild" {
			break
		}
		fresh, e := s.StructureLoad(ctx, tableedit.StepTarget(current.Target, condition))
		verified := e == nil && tableedit.ValidBaseline(fresh) && mariaDBTypedStructurePreserved(current, fresh, condition)
		if !current.Target.Create {
			verified = verified && mariaDBNativeStructurePreserved(current, fresh, condition)
		}
		if !verified {
			reason := "complete native definition preservation"
			if e != nil {
				reason = "native metadata observation"
			} else if !tableedit.ValidBaseline(fresh) {
				reason = "native metadata bounds"
			} else if !mariaDBTypedStructurePreserved(current, fresh, condition) {
				reason = "typed native transition"
			}
			out[i].Message = "DDL was acknowledged but " + reason + " did not match. Reconcile before further work; no rollback or retry is claimed."
			break
		}
		if condition.MariaDBTimestampHistory {
			out[i].Observation = &fresh
			break
		}
		for j, ref := range refs {
			if ref.Target.Create && condition.Operation.Kind == "renameTable" && condition.Operation.Name != nil && ref.Target.Schema == current.Target.Schema && ref.Target.Table == *condition.Operation.Name {
				refs[j] = fresh
				continue
			}
			observed, err := s.StructureLoad(ctx, ref.Target)
			if err != nil || !mariaDBReferencePreserved(ref, observed, current, condition) {
				out[i].Message = "DDL was acknowledged but referenced native metadata changed unexpectedly."
				return out
			}
			refs[j] = observed
		}
		current = fresh
		if s.afterStructureStep != nil {
			s.afterStructureStep(i)
		}
	}
	return out
}

var _ tableedit.Adapter = (*Session)(nil)
var _ tableedit.AdvancedAdapter = (*Session)(nil)
