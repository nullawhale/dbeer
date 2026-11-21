package mariadb

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"

	"dbeer/helper/internal/adapter"
	"dbeer/helper/internal/protocol"
	sc "dbeer/helper/internal/schemacompare"
	"dbeer/helper/internal/tableedit"
	wire "github.com/go-mysql-org/go-mysql/mysql"
)

const mariaDBNumericReorderMethod = "mariadb-native-numeric-reorder"
const mariaDBNumericRebuildMethod = "mariadb-native-numeric-rebuild"
const mariaDBNumericReorderSuffix = ", FORCE, ALGORITHM=INPLACE, LOCK=NONE;"

var mariaDBReorderDictionaryName = regexp.MustCompile(`^[a-zA-Z0-9_]{1,64}$`)

func mariaDBReorderDictionaryTarget(target tableedit.Target) bool {
	return mariaDBReorderDictionaryName.MatchString(target.Schema) && mariaDBReorderDictionaryName.MatchString(target.Table)
}

func mariaDBNumericReconstructionSQL(b tableedit.Baseline, order []string, rebuildOnly bool) (string, error) {
	return mariaDBReconstructionSQL(b, order, rebuildOnly, false)
}

func mariaDBReconstructionSQL(b tableedit.Baseline, order []string, rebuildOnly, mixed bool) (string, error) {
	outOfScope := errors.New("MariaDB native reconstruction requires eligible numeric columns and complete ordinary InnoDB metadata, with no expressions, foreign keys, generation, identity or dependent objects.")
	if mixed {
		outOfScope = errMariaDBMixedRebuildScope
		if b.NativeTargetID == "" || mariaDBCheckDropTable(b) != nil ||
			mariaDBStructureModeHas(b, "EMPTY_STRING_IS_NULL") || mariaDBStructureModeHas(b, "ORACLE") ||
			!slices.Contains(b.Facts.EngineContext, sc.Option{Name: "innodbStrictMode", Value: "1"}) {
			return "", outOfScope
		}
	}
	if b.Target.Create || !mariaDBReorderDictionaryTarget(b.Target) || b.Advanced != nil || b.Facts == nil || !b.Facts.Proof ||
		(!mariaDBStructureModeHas(b, "STRICT_ALL_TABLES") && !mariaDBStructureModeHas(b, "STRICT_TRANS_TABLES")) ||
		!mariaDBStructureModeHas(b, "NO_ENGINE_SUBSTITUTION") || mariaDBStructureModeHas(b, "NO_DIR_IN_CREATE") ||
		len(b.Facts.Incoming) != 0 || len(b.Facts.Dependents[""]) != 0 || len(order) < 2 || len(order) != len(b.Columns) {
		return "", outOfScope
	}
	facts := b.Facts.Table
	if facts.Storage.Value == nil || *facts.Storage.Value != "InnoDB" || !facts.Columns.Complete || len(facts.Columns.Items) != len(order) ||
		!facts.Constraints.Complete || !facts.Indexes.Complete || !facts.Options.Complete {
		return "", outOfScope
	}
	dynamic := false
	for _, option := range facts.Options.Items {
		switch {
		case option.Name == "createOptions" && strings.EqualFold(option.Value, "row_format=DYNAMIC"):
			dynamic = true
		case option.Name == "comment":
		default:
			return "", outOfScope
		}
	}
	if mixed && !dynamic {
		return "", outOfScope
	}
	primary := ""
	for _, constraint := range facts.Constraints.Items {
		if constraint.Kind.Value == nil || (*constraint.Kind.Value != "p" && *constraint.Kind.Value != "u") {
			return "", outOfScope
		}
		if *constraint.Kind.Value == "p" {
			if primary != "" || !constraint.Columns.Complete || len(constraint.Columns.Items) != 1 {
				return "", outOfScope
			}
			primary = constraint.Columns.Items[0].Name
		}
	}
	if primary == "" {
		return "", outOfScope
	}
	for _, index := range facts.Indexes.Items {
		if !tableedit.IndexSupported(index) {
			return "", outOfScope
		}
	}
	visible := map[string]bool{}
	payload := map[string]sc.Column{}
	before := make([]string, len(b.Columns))
	for i, column := range facts.Columns.Items {
		if column.Ref.Name != b.Columns[i].Name || column.Type.Value == nil || column.Visible.Value == nil || column.Generated.Value == nil || column.Generated.Value.Kind != "none" ||
			column.Identity.Value == nil || column.Identity.Value.Kind != "none" || column.Default.Value == nil || column.Default.Value.Expression != nil ||
			column.OnUpdate.State != "known" || column.OnUpdate.Value != nil {
			return "", outOfScope
		}
		switch column.Type.Value.Ref.Name {
		case "tinyint", "smallint", "mediumint", "int", "bigint", "decimal":
		default:
			if !mixed || column.Ref.Name == primary || !mariaDBMixedRebuildColumn(column) {
				return "", outOfScope
			}
			payload[column.Ref.Name] = column
		}
		switch column.Default.Value.Kind {
		case "none", "sqlNull", "literal":
		default:
			return "", outOfScope
		}
		before[i], visible[column.Ref.Name] = column.Ref.Name, *column.Visible.Value
	}
	target := QuoteIdentifier(b.Target.Schema) + "." + QuoteIdentifier(b.Target.Table)
	if mixed {
		source, ok := mariaDBNativeStructure(b.NativeDefinition, mariaDBStructureMode(b), b.Target.Table)
		if !ok || !mariaDBMixedRebuildNativeScope(b, source, payload) {
			return "", outOfScope
		}
	}
	if rebuildOnly {
		if b.NativeTargetID == "" || !slices.Equal(before, order) {
			return "", outOfScope
		}
		if _, ok := mariaDBNativeStructure(b.NativeDefinition, mariaDBStructureMode(b), b.Target.Table); !mixed && !ok {
			return "", outOfScope
		}
		return mariaDBDDLPrefix + "ALTER TABLE " + target + " FORCE, ALGORITHM=INPLACE, LOCK=NONE;", nil
	}
	for i, name := range order {
		if !visible[name] || name == primary || name == before[i] {
			continue
		}
		if mixed {
			column, independent := payload[name]
			if !independent || column.Type.Value.Ref.Name != "varbinary" {
				continue
			}
		}
		old := slices.Index(before, name)
		if old < 0 {
			continue
		}
		moved := slices.Delete(slices.Clone(before), old, old+1)
		if !slices.Equal(slices.Insert(moved, i, name), order) {
			continue
		}
		definition, ok := mariaDBReorderOriginalClause(b, name)
		if !ok {
			return "", outOfScope
		}
		position := " FIRST"
		if i != 0 {
			position = " AFTER " + QuoteIdentifier(order[i-1])
		}
		return mariaDBDDLPrefix + "ALTER TABLE " + target + " MODIFY COLUMN " + definition + position + mariaDBNumericReorderSuffix, nil
	}
	if mixed {
		return "", errors.New("Choose an order that moves exactly one independently verified VARBINARY column.")
	}
	return "", errors.New("Choose a different order that moves exactly one existing visible numeric non-primary column.")
}

func mariaDBReorderOriginalClause(b tableedit.Baseline, name string) (string, bool) {
	mode := mariaDBStructureMode(b)
	parsed, ok := mariaDBNativeStructure(b.NativeDefinition, mode, b.Target.Table)
	if !ok {
		return "", false
	}
	clause, ok := parsed.columns[name]
	if !ok {
		return "", false
	}
	tokens, ok := mariaIndexMetadataTokens(b.NativeDefinition, mode, 0)
	if !ok || len(tokens) < 6 {
		return "", false
	}
	depth := 1
	for i := 4; i+len(clause.tokens) < len(tokens) && depth > 0; i++ {
		if tokens[i].kind == "punct" {
			switch tokens[i].value {
			case "(":
				depth++
			case ")":
				depth--
			}
		}
		if depth != 1 || tokens[i].kind != "identifier" || tokens[i].value != name || tokens[i-1].kind != "punct" || (tokens[i-1].value != "(" && tokens[i-1].value != ",") {
			continue
		}
		end := i + len(clause.tokens)
		if tokens[end].kind == "punct" && (tokens[end].value == "," || tokens[end].value == ")") && slices.Equal(mariaDBNativeTokens(tokens[i:end]), clause.tokens) {
			// Canonicalize the identifier and retain the original declaration bytes after it.
			return QuoteIdentifier(name) + b.NativeDefinition[tokens[i].end:tokens[end-1].end], true
		}
	}
	return "", false
}

func (s *Session) mariaDBReorderIdentity(b tableedit.Baseline) (string, error) {
	if !mariaDBReorderDictionaryTarget(b.Target) {
		return "", tableedit.ErrUnsupported
	}
	r, err := s.work.client.Execute(`SELECT TABLE_ID FROM information_schema.INNODB_SYS_TABLES WHERE BINARY NAME=BINARY ? LIMIT 2`, b.Target.Schema+"/"+b.Target.Table)
	if err != nil {
		return "", err
	}
	defer r.Close()
	if r.RowNumber() != 1 || r.ColumnNumber() != 1 {
		return "", tableedit.ErrUnsupported
	}
	id, err := r.GetUint(0, 0)
	if err != nil || id == 0 {
		return "", tableedit.ErrUnsupported
	}
	return tableedit.Fingerprint(id), nil
}

func mariaDBStructureIdentityGrants(b tableedit.Baseline) bool {
	for _, option := range b.Facts.EngineContext {
		if option.Name == "dependencyVisibility" {
			var grants map[string]bool
			return json.Unmarshal([]byte(option.Value), &grants) == nil && grants["ALTER"] && grants["LOCK TABLES"] && grants["PROCESS"]
		}
	}
	return false
}

func (s *Session) prepareMariaDBNumericReconstruction(ctx context.Context, b tableedit.Baseline, d tableedit.Draft) (tableedit.Prepared, error) {
	var out tableedit.Prepared
	if !d.AllowDestructive || len(d.Columns)+len(d.Backfills) != 0 || d.Reconstruct && d.ColumnOrder != nil || !d.Reconstruct && len(d.ColumnOrder) < 2 {
		return out, tableedit.ErrInvalid
	}
	order, err := tableedit.ReconstructionOrder(b, d)
	if err != nil {
		return out, err
	}
	sql, err := mariaDBReconstructionSQL(b, order, d.Reconstruct, d.MariaDBMixedRebuild)
	if err != nil {
		return out, err
	}
	if !mariaDBStructureIdentityGrants(b) {
		return out, errors.New("MariaDB reorder requires verified direct ALTER, LOCK TABLES and PROCESS privileges for the lock and native physical identity proof.")
	}
	var identity string
	unavailable := &adapter.ConnectionError{Category: "validation", Message: "The exact native InnoDB table identity could not be verified. Reload the table before preparing this operation."}
	response := s.executeWith(ctx, protocol.Command{}, func(_ *collector, _ *wire.Result) error {
		if d.MariaDBMixedRebuild && s.TransactionStatus() != "idle" {
			return unavailable
		}
		if e := s.mariaDBInnoDBWriteLockControls(); e != nil {
			return unavailable
		}
		before, e := s.mariaDBReorderIdentity(b)
		if e != nil {
			return unavailable
		}
		if d.Reconstruct || d.MariaDBMixedRebuild {
			loadedIdentity, err := s.readMariaDBTableIdentity(b.Target)
			if err != nil || loadedIdentity != b.NativeTargetID {
				return unavailable
			}
		}
		fresh, e := s.readMariaDBStructure(b.Target, s.readStructureFacts)
		if e != nil || fresh.Fingerprint != b.Fingerprint {
			return unavailable
		}
		identity, e = s.mariaDBReorderIdentity(b)
		if e != nil || identity != before {
			return unavailable
		}
		return nil
	})
	if response.Type != "query.result" {
		return out, unavailable
	}
	out.SQL = []string{sql}
	operation, method := "reorder", mariaDBNumericReorderMethod
	if d.Reconstruct {
		operation, method = "nativeRebuild", mariaDBNumericRebuildMethod
	}
	if d.MariaDBMixedRebuild {
		method = mariaDBMixedReorderMethod
		if d.Reconstruct {
			method = mariaDBMixedRebuildMethod
		}
	}
	out.Conditions = []tableedit.Condition{{Operation: tableedit.Operation{Kind: operation}, ColumnOrder: order,
		AdvancedDataProof: identity, MariaDBMixedRebuild: d.MariaDBMixedRebuild}}
	out.Consequences, out.ValidationChecks = tableedit.ReconstructionReview(b, d)
	out.Reconstruction = &tableedit.Reconstruction{Method: method}
	out.Risks = []string{mariaDBDDLRisk, "MariaDB FORCES an INPLACE rebuild of this InnoDB table and its indexes. The dedicated owner holds an exclusive table write lock while checking exact rows (up to 100,000 rows and 32 MiB) and metadata. Reads and writes can be blocked, extra disk is required, and native acknowledgement cannot be rolled back or repeated automatically."}
	return out, nil
}

func (s *Session) mariaDBInnoDBWriteLockControls() error {
	r, err := s.work.client.Execute("SELECT @@SESSION.autocommit,@@SESSION.innodb_table_locks,@@GLOBAL.innodb_force_recovery,@@GLOBAL.wsrep_provider")
	if err != nil {
		return err
	}
	defer r.Close()
	if r.RowNumber() == 1 && r.ColumnNumber() == 4 {
		autocommit, e1 := r.GetUint(0, 0)
		locks, e2 := r.GetUint(0, 1)
		recovery, e3 := r.GetUint(0, 2)
		provider, e4 := r.GetString(0, 3)
		if e1 == nil && e2 == nil && e3 == nil && e4 == nil && autocommit == 1 && locks == 1 && recovery == 0 && provider == "none" {
			return nil
		}
	}
	return &adapter.ConnectionError{Category: "validation", Message: "This MariaDB operation requires autocommit and active InnoDB table locking on standalone MariaDB in normal server mode."}
}
