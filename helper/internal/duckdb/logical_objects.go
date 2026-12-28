//go:build cgo && darwin && arm64

package duckdb

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"dbeer/helper/internal/protocol"
)

// Extra objects are structured data, never stored SQL. The v4 row proof
// includes this catalog as well as each table's local facts.
type logicalObjects struct {
	Sequences []logicalSequence `json:"sequences,omitempty"`
	Types     []logicalEnum     `json:"types,omitempty"`
	Views     []logicalView     `json:"views,omitempty"`
}

type logicalSequence struct {
	Name      string  `json:"name"`
	Next      int64   `json:"next"`
	Last      *int64  `json:"last,omitempty"`
	Increment int64   `json:"increment"`
	Minimum   int64   `json:"minimum"`
	Maximum   int64   `json:"maximum"`
	Cycle     bool    `json:"cycle"`
	Comment   *string `json:"comment,omitempty"`
}

type logicalEnum struct {
	Name    string   `json:"name"`
	Labels  []string `json:"labels"`
	Comment *string  `json:"comment,omitempty"`
}

type logicalView struct {
	Name    string              `json:"name"`
	Table   string              `json:"table"`
	All     bool                `json:"all,omitempty"`
	Columns []logicalProjection `json:"columns,omitempty"`
	Comment *string             `json:"comment,omitempty"`
}

type logicalProjection struct {
	Column string `json:"column"`
	Alias  string `json:"alias,omitempty"`
}

func (objects logicalObjects) present() bool {
	return len(objects.Sequences)+len(objects.Types)+len(objects.Views) != 0
}

func (objects *logicalObjects) read(ctx context.Context, s *Session) error {
	_, rows, err := s.catalogQuery(ctx, `SELECT sequence_name, start_value, last_value, increment_by, min_value, max_value, cycle, comment,
        schema_name='main' AND NOT temporary AND system.main.cardinality(tags)=0
        FROM system.main.duckdb_sequences() WHERE database_name=system.main.current_database()
        ORDER BY sequence_name COLLATE "binary" LIMIT 17`)
	if err != nil {
		return err
	}
	for _, row := range rows {
		name, named := row[0].(string)
		next, hasNext := row[1].(int64)
		increment, hasStep := row[3].(int64)
		minimum, hasMin := row[4].(int64)
		maximum, hasMax := row[5].(int64)
		cycle, hasCycle := row[6].(bool)
		comment, valid := logicalComment(row[7])
		if !named || !hasNext || !hasStep || !hasMin || !hasMax || !hasCycle || !valid || row[8] != true {
			return errLogicalScope
		}
		sequence := logicalSequence{Name: name, Next: next, Increment: increment, Minimum: minimum, Maximum: maximum, Cycle: cycle, Comment: comment}
		if row[2] != nil {
			last, ok := row[2].(int64)
			if !ok {
				return errLogicalScope
			}
			sequence.Last = &last
		}
		objects.Sequences = append(objects.Sequences, sequence)
	}
	_, rows, err = s.catalogQuery(ctx, `SELECT t.type_name,t.comment,system.main.len(t.labels)::BIGINT,item.ord::BIGINT,item.label,
        t.schema_name='main' AND t.logical_type='ENUM' AND system.main.cardinality(t.tags)=0
        FROM system.main.duckdb_types() t
        LEFT JOIN LATERAL system.main.unnest(t.labels) WITH ORDINALITY AS item(label,ord) ON true
        WHERE t.database_name=system.main.current_database() AND NOT t.internal
        ORDER BY t.type_name COLLATE "binary",item.ord LIMIT 513`)
	if err != nil {
		return err
	}
	for len(rows) > 0 {
		name, named := rows[0][0].(string)
		comment, valid := logicalComment(rows[0][1])
		count, known := rows[0][2].(int64)
		if !named || !valid || !known || count < 1 || count > int64(len(rows)) || count > logicalMaxLabels {
			return errLogicalScope
		}
		enum := logicalEnum{Name: name, Comment: comment}
		for i, row := range rows[:count] {
			label, ok := row[4].(string)
			if !ok || row[0] != name || row[2] != count || row[3] != int64(i+1) || row[5] != true {
				return errLogicalScope
			}
			enum.Labels = append(enum.Labels, label)
		}
		objects.Types = append(objects.Types, enum)
		rows = rows[count:]
	}
	_, rows, err = s.catalogQuery(ctx, `SELECT v.view_name,v.sql,v.comment,
        v.schema_name='main' AND NOT v.temporary AND system.main.cardinality(v.tags)=0 AND NOT EXISTS (
            SELECT 1 FROM system.main.duckdb_columns() c WHERE c.database_name=v.database_name
            AND c.table_oid=v.view_oid AND c.comment IS NOT NULL)
        FROM system.main.duckdb_views() v WHERE v.database_name=system.main.current_database() AND NOT v.internal
        ORDER BY v.view_name COLLATE "binary" LIMIT 17`)
	if err != nil {
		return err
	}
	for _, row := range rows {
		sql, known := row[1].(string)
		comment, valid := logicalComment(row[2])
		view, ok := logicalViewDefinition(sql)
		if !known || !valid || !ok || row[0] != view.Name || row[3] != true {
			return errLogicalScope
		}
		view.Comment = comment
		objects.Views = append(objects.Views, view)
	}
	return nil
}

func logicalName(s string) string {
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		s = s[1 : len(s)-1]
	}
	if !protocol.DuckDBLogicalIdentifier(s) {
		return ""
	}
	return s
}

// Parse only DuckDB's canonical single-table SELECT projections. A qualified
// base table must be in main. Every projected name is resolved below.
func logicalViewDefinition(sql string) (logicalView, bool) {
	var view logicalView
	if len(sql) > 16<<10 || !strings.HasPrefix(sql, "CREATE VIEW ") || !strings.HasSuffix(sql, ";") {
		return view, false
	}
	name, body, ok := strings.Cut(sql[len("CREATE VIEW "):len(sql)-1], " AS SELECT ")
	if !ok {
		return view, false
	}
	list, table, ok := strings.Cut(body, " FROM ")
	view.Name = logicalName(name)
	view.Table = logicalName(strings.TrimPrefix(table, "main."))
	if !ok || view.Name == "" || view.Table == "" {
		return view, false
	}
	if list == "*" {
		view.All = true
	} else {
		for _, item := range strings.Split(list, ", ") {
			column, alias, aliased := strings.Cut(item, " AS ")
			p := logicalProjection{Column: logicalName(column), Alias: logicalName(alias)}
			if p.Column == "" || aliased && p.Alias == "" {
				return view, false
			}
			view.Columns = append(view.Columns, p)
		}
	}
	return view, true
}

const logicalMaxLabels = 32

func validLogicalLabels(labels []string) bool {
	if len(labels) < 1 || len(labels) > logicalMaxLabels {
		return false
	}
	for i, label := range labels {
		if len(label) > 512 || !utf8.ValidString(label) || strings.ContainsRune(label, 0) || slices.Contains(labels[:i], label) {
			return false
		}
	}
	return true
}

func (o logicalObjects) valid(tables []logicalTable) bool {
	if len(o.Sequences) > logicalMaxColumns || len(o.Types) > logicalMaxColumns || len(o.Views) > logicalMaxColumns {
		return false
	}
	valid := func(name, last string, comment *string) bool {
		return name > last && protocol.DuckDBLogicalIdentifier(name) && (comment == nil || schemaCommentValid(*comment))
	}
	last := ""
	for _, s := range o.Sequences {
		if !valid(s.Name, last, s.Comment) || s.Minimum >= s.Maximum || s.Increment == 0 || s.Next < s.Minimum || s.Next > s.Maximum {
			return false
		}
		if s.Last != nil {
			// A persisted, already used sequence exposes both the next and
			// the last issued value. Refuse exhausted or wrapped states.
			prev := *s.Last
			if prev < s.Minimum || prev > s.Maximum || prev+s.Increment != s.Next || (s.Increment > 0) != (s.Next > prev) {
				return false
			}
		}
		last = s.Name
	}
	last = ""
	for _, t := range o.Types {
		if !valid(t.Name, last, t.Comment) || !validLogicalLabels(t.Labels) {
			return false
		}
		last = t.Name
	}
	byName := make(map[string]logicalTable)
	for _, table := range tables {
		if !table.validExpressions(o) {
			return false
		}
		byName[table.Name] = table
	}
	last = ""
	for _, v := range o.Views {
		table, found := byName[v.Table]
		if !valid(v.Name, last, v.Comment) || !found || byName[v.Name].Name != "" || v.All != (len(v.Columns) == 0) || len(v.Columns) > logicalMaxColumns {
			return false
		}
		names := make(map[string]bool)
		for _, p := range v.Columns {
			name := p.Alias
			if name == "" {
				name = p.Column
			}
			if !protocol.DuckDBLogicalIdentifier(name) || names[name] || table.column(p.Column) == nil {
				return false
			}
			names[name] = true
		}
		last = v.Name
	}
	return true
}

func logicalEnumSQL(labels []string) string {
	parts := make([]string, len(labels))
	for i, label := range labels {
		parts[i] = logicalLiteral(label)
	}
	return "ENUM(" + strings.Join(parts, ", ") + ")"
}

func (o logicalObjects) beforeTables() []string {
	var statements []string
	for _, t := range o.Types {
		name := "main." + quoteCatalogIdentifier(t.Name)
		statements = append(statements, "CREATE TYPE "+name+" AS "+logicalEnumSQL(t.Labels))
		if t.Comment != nil {
			statements = append(statements, "COMMENT ON TYPE "+name+" IS "+logicalLiteral(*t.Comment))
		}
	}
	for _, s := range o.Sequences {
		name := "main." + quoteCatalogIdentifier(s.Name)
		start, cycle := s.Next, "NO CYCLE"
		if s.Cycle {
			cycle = "CYCLE"
		}
		if s.Last != nil {
			start = *s.Last
		}
		statements = append(statements, fmt.Sprintf("CREATE SEQUENCE %s INCREMENT BY %d MINVALUE %d MAXVALUE %d START %d %s", name, s.Increment, s.Minimum, s.Maximum, start, cycle))
		if s.Comment != nil {
			statements = append(statements, "COMMENT ON SEQUENCE "+name+" IS "+logicalLiteral(*s.Comment))
		}
		if s.Last != nil {
			// IMPORT DATABASE cannot return an intermediate SELECT result.
			// Advance exactly once in the private destination, in a temporary
			// name outside the accepted user identifier namespace.
			statements = append(statements,
				"CREATE TEMP TABLE _dbeer_sequence AS SELECT nextval("+logicalLiteral("main."+s.Name)+")",
				"DROP TABLE temp.main._dbeer_sequence")
		}
	}
	return statements
}

func (o logicalObjects) afterTables() []string {
	var statements []string
	for _, v := range o.Views {
		name := "main." + quoteCatalogIdentifier(v.Name)
		list := "*"
		if !v.All {
			parts := make([]string, len(v.Columns))
			for i, p := range v.Columns {
				parts[i] = quoteCatalogIdentifier(p.Column)
				if p.Alias != "" {
					parts[i] += " AS " + quoteCatalogIdentifier(p.Alias)
				}
			}
			list = strings.Join(parts, ", ")
		}
		statements = append(statements, "CREATE VIEW "+name+" AS SELECT "+list+" FROM main."+quoteCatalogIdentifier(v.Table))
		if v.Comment != nil {
			statements = append(statements, "COMMENT ON VIEW "+name+" IS "+logicalLiteral(*v.Comment))
		}
	}
	return statements
}
