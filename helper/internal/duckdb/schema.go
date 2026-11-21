//go:build cgo && darwin && arm64

package duckdb

import (
	"context"
	"errors"
	"time"

	sc "dbeer/helper/internal/schemacompare"
	db "github.com/duckdb/duckdb-go-bindings"
)

// ReadSchema belongs to a dedicated, ordinary read-only comparison owner.
func (s *Session) ReadSchema(ctx context.Context, spec sc.CaptureSpec, sink sc.Sink) (err error) {
	if s.conn.Ptr == nil || s.managedWrites || s.AgentFileIdentityVerified() || s.valueSearch || s.schemaWatch != nil || !s.sameFile() ||
		len(spec.Schemas) == 0 || len(spec.Schemas) > 32 || spec.MariaDBDatabaseOptions {
		return sc.ErrInvalid
	}
	if !runReadTransactionCommand(ctx, s.conn, "BEGIN TRANSACTION READ ONLY") {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return sc.ErrInvalid
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		if !runReadTransactionCommand(cleanup, s.conn, "ROLLBACK") {
			s.Close()
			if err == nil {
				err = sc.ErrInvalid
			}
		}
	}()
	started := time.Now().UTC().Format(time.RFC3339Nano)
	if err := s.captureSchema(ctx, spec, sink); err != nil {
		if errors.Is(err, errDuckDBCatalogLimit) {
			return sc.ErrLimit
		}
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if !s.sameFile() {
		return sc.ErrInvalid
	}
	return sink.Context(sc.CaptureContext{Engine: "duckdb", Version: db.LibraryVersion(), StartedAt: started,
		FinishedAt: time.Now().UTC().Format(time.RFC3339Nano), Consistency: "repeatableRead", Visibility: "complete",
		EngineContext: sc.Known([]sc.Option{})})
}

func (s *Session) captureSchema(ctx context.Context, spec sc.CaptureSpec, sink sc.Sink) error {
	// The engine can flatten a named type from any schema to its builtin type.
	_, externalDefinitions, err := s.catalogQuery(ctx, `SELECT
		EXISTS(SELECT 1 FROM system.main.duckdb_types() WHERE database_name = system.main.current_database() AND NOT internal),
		EXISTS(SELECT 1 FROM system.main.duckdb_sequences() WHERE database_name = system.main.current_database() AND NOT temporary),
		system.main.current_setting('default_collation')`)
	if err != nil {
		return err
	}
	if len(externalDefinitions) != 1 {
		return sc.ErrInvalid
	}
	plainScalars := externalDefinitions[0][0] == false && externalDefinitions[0][2] == ""
	for i, code := range []string{"duckdbNamedTypeScope", "duckdbSequenceScope"} {
		if externalDefinitions[0][i] == true {
			if err := sink.Issue(sc.Issue{Property: "catalogDefinitions", Code: code,
				Message:        "This file contains native type or sequence definitions outside the normalized table capture scope.",
				BlocksEquality: true, Planning: "manual"}); err != nil {
				return err
			}
		}
	}
	seen := map[string]bool{}
	for _, schema := range spec.Schemas {
		if !sc.ValidName(schema) || seen[schema] {
			return sc.ErrInvalid
		}
		seen[schema] = true
		if err := s.captureSchemaInventory(ctx, schema, plainScalars, sink); err != nil {
			return err
		}
	}
	return nil
}

func (s *Session) captureSchemaInventory(ctx context.Context, schema string, plainScalars bool, sink sc.Sink) error {
	_, schemas, err := s.catalogQuery(ctx, visibleCatalogSchemas+` SELECT v.oid,
		EXISTS(SELECT 1 FROM system.main.duckdb_types() t WHERE t.database_oid = v.database_oid AND t.schema_oid = v.oid AND NOT t.internal)
		FROM visible_schemas v WHERE v.schema_name = ?`, schema)
	if err != nil {
		return err
	}
	inv := sc.Inventory{Schema: schema, Existence: "missing", Tables: sc.Complete[sc.Ref](nil), Types: sc.Complete[sc.Ref](nil)}
	if len(schemas) == 0 {
		return sink.Inventory(inv)
	}
	if len(schemas) != 1 {
		return sc.ErrInvalid
	}
	inv.Existence = "present"
	if schemas[0][1] == true {
		inv.Types.Complete, inv.Types.State, inv.Types.Code = false, "unsupported", "duckdbNamedTypeScope"
	}
	_, tables, err := s.catalogQuery(ctx, `SELECT database_name, schema_oid, table_oid, table_name, comment, sql,
		COALESCE(system.main.cardinality(tags), 0)::BIGINT
		FROM system.main.duckdb_tables() WHERE database_name = system.main.current_database() AND schema_oid = ?
		AND NOT internal AND NOT temporary ORDER BY table_name LIMIT 1001`, schemas[0][0])
	if err != nil {
		return err
	}
	for _, row := range tables {
		name, ok := row[3].(string)
		if !ok || !sc.ValidName(name) {
			return sc.ErrInvalid
		}
		inv.Tables.Items = append(inv.Tables.Items, sc.Ref{Kind: "table", Schema: schema, Name: name})
	}
	if err := sink.Inventory(inv); err != nil {
		return err
	}
	for i, row := range tables {
		if err := s.captureSchemaTable(ctx, inv.Tables.Items[i], row, plainScalars, sink); err != nil {
			return err
		}
	}
	return nil
}

func (s *Session) captureSchemaTable(ctx context.Context, ref sc.Ref, row []any, plainScalars bool, sink sc.Sink) error {
	t := sc.Table{Ref: ref, Kind: sc.Known("table"), Storage: sc.Known("permanent"), Charset: sc.Absent[string](),
		Collation: sc.Absent[sc.Ref](), Options: sc.Complete[sc.Option](nil), Columns: sc.Complete[sc.Column](nil),
		Constraints: sc.Complete[sc.Constraint](nil), Indexes: sc.Complete[sc.Index](nil), Dependencies: sc.Complete[sc.Dependency](nil)}
	unsupported := row[6] != int64(0)
	if unsupported {
		t.Options.Complete, t.Options.State, t.Options.Code = false, "unsupported", "duckdbTableOptionsScope"
	}
	if comment, ok := row[4].(string); ok {
		t.Options.Items = append(t.Options.Items, sc.Option{Name: "comment", Value: comment})
	}
	args := row[:3]
	_, columns, err := s.catalogQuery(ctx, `SELECT column_name, column_index::BIGINT, data_type, is_nullable, comment, column_default, is_generated
		FROM system.main.duckdb_columns() WHERE database_name = ? AND schema_oid = ? AND table_oid = ? AND NOT internal
		ORDER BY column_index LIMIT 1001`, args...)
	if err != nil {
		return err
	}
	if len(columns) == 0 {
		return sc.ErrInvalid
	}
	definition, _ := row[5].(string)
	plainScalars = plainScalars && duckDBPlainScalarDefinition(definition)
	for i, column := range columns {
		name, ok := column[0].(string)
		typ, typed := column[2].(string)
		nullable, witnessed := column[3].(bool)
		if !ok || !sc.ValidName(name) || !typed || !sc.ValidName(typ) || !witnessed || column[1] != int64(i+1) {
			return sc.ErrInvalid
		}
		c := sc.Column{Ref: sc.Ref{Kind: "column", Schema: ref.Schema, Table: ref.Name, Name: name}, Ordinal: sc.Known(i),
			Type: sc.Known(sc.TypeUse{Ref: sc.Ref{Kind: "type", Schema: "duckdb", Name: typ}, Kind: "builtin",
				Modifiers: sc.Known(sc.TypeModifiers{}), Labels: sc.Complete[string](nil)}), Nullable: sc.Known(nullable),
			Default: sc.Known(sc.Default{Kind: "none"}), Generated: sc.Known(sc.Generated{Kind: "none"}),
			Identity: sc.Known(sc.Identity{Kind: "none"}), Charset: sc.Absent[string](), Collation: sc.Absent[sc.Ref](),
			Visible: sc.Known(true), Comment: sc.Absent[string](), OnUpdate: sc.Absent[sc.Expression]()}
		if comment, ok := column[4].(string); ok {
			c.Comment = sc.Known(comment)
		}
		if !normalizedSchemaType(typ) || plainSchemaScalar(typ) && !plainScalars {
			c.Type, c.Collation = sc.Unknown[sc.TypeUse]("duckdbTypeScope"), sc.Unknown[sc.Ref]("duckdbCollationScope")
			unsupported = true
		}
		if column[5] != nil && column[6] != true {
			c.Default, unsupported = sc.Unknown[sc.Default]("duckdbDefaultScope"), true
		}
		if column[6] != false {
			c.Generated, unsupported = sc.Unknown[sc.Generated]("duckdbGeneratedScope"), true
		}
		t.Columns.Items = append(t.Columns.Items, c)
	}
	if err := s.captureSchemaKeys(ctx, args, &t); err != nil {
		return err
	}
	_, indexes, err := s.catalogQuery(ctx, `SELECT EXISTS(SELECT 1 FROM system.main.duckdb_indexes()
		WHERE database_name = ? AND schema_oid = ? AND table_oid = ?)`, args...)
	if err != nil {
		return err
	}
	if indexes[0][0] == true {
		t.Indexes = sc.Collection[sc.Index]{Items: []sc.Index{}, State: "unsupported", Code: "duckdbIndexScope"}
	}
	if unsupported || !t.Constraints.Complete || !t.Indexes.Complete {
		t.Dependencies.Complete, t.Dependencies.State, t.Dependencies.Code = false, "unsupported", "duckdbDependencyScope"
		if definition, ok := row[5].(string); ok {
			t.Options.Items = append(t.Options.Items, sc.Option{Name: "nativeDefinition", Value: definition})
		}
		if err := sink.Issue(sc.Issue{Ref: &ref, Property: "definition", Code: "duckdbTableScope",
			Message:        "This table has properties that cannot be compared as normalized DuckDB facts in this scope.",
			BlocksEquality: true, Planning: "manual"}); err != nil {
			return err
		}
	}
	return sink.Table(t)
}

func (s *Session) captureSchemaKeys(ctx context.Context, args []any, table *sc.Table) error {
	_, keys, err := s.catalogQuery(ctx, `SELECT k.constraint_name, k.constraint_type, part.position::BIGINT, part.column_index::BIGINT
		FROM system.main.duckdb_constraints() k
		LEFT JOIN LATERAL system.main.unnest(k.constraint_column_indexes) WITH ORDINALITY AS part(column_index, position) ON true
		WHERE k.database_name = ? AND k.schema_oid = ? AND k.table_oid = ? AND k.constraint_type <> 'NOT NULL'
		ORDER BY k.constraint_index, part.position LIMIT 1001`, args...)
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, row := range keys {
		kind, name := row[1], row[0]
		if kind != "PRIMARY KEY" && kind != "UNIQUE" {
			table.Constraints.Complete, table.Constraints.State, table.Constraints.Code = false, "unsupported", "duckdbConstraintScope"
			continue
		}
		keyName, ok := name.(string)
		position, ordered := row[2].(int64)
		ordinal, addressed := row[3].(int64)
		if !ok || !sc.ValidName(keyName) || !ordered || !addressed || ordinal < 0 || ordinal >= int64(len(table.Columns.Items)) {
			return sc.ErrInvalid
		}
		if position == 1 {
			if seen[keyName] {
				return sc.ErrInvalid
			}
			seen[keyName] = true
			typ := "p"
			if kind == "UNIQUE" {
				typ = "u"
			}
			table.Constraints.Items = append(table.Constraints.Items, sc.NewConstraint(sc.Ref{Kind: "constraint", Schema: table.Ref.Schema, Table: table.Ref.Name, Name: keyName}, typ))
		}
		if len(table.Constraints.Items) == 0 {
			return sc.ErrInvalid
		}
		key := &table.Constraints.Items[len(table.Constraints.Items)-1]
		if key.Ref.Name != keyName || position != int64(len(key.Columns.Items)+1) {
			return sc.ErrInvalid
		}
		key.Columns.Items = append(key.Columns.Items, table.Columns.Items[ordinal].Ref)
	}
	return nil
}
