//go:build cgo && darwin && arm64

package duckdb

import (
	"context"
	"errors"
	"strconv"

	"dbeer/helper/internal/protocol"
	sc "dbeer/helper/internal/schemacompare"
	"dbeer/helper/internal/tableedit"
)

// A fresh observation has no access to the migration store or reviewed SQL.
// Inspect names and catalog facts in one snapshot, even after helper restart.
func (s *Session) InspectDuckDBStructure(ctx context.Context, request tableedit.DuckDBInspection) (*tableedit.DuckDBInspectionResult, error) {
	if !request.Valid() || !s.SupportsRetainedStructureStatus() || !s.SupportsReviewedChanges() || !s.sameFile() ||
		request.IncludeViews && !s.SupportsReviewedReconstruction() ||
		(request.Sequence != nil) != s.managedSequenceCreate || (request.DuckDBEnum != nil) != s.managedEnumCreate ||
		!s.managedAtomicCreate && len(request.Tables) != 1 && !(s.managedTableActions && len(request.Tables) == 2) ||
		request.Device != strconv.FormatUint(uint64(uint32(s.identity.device)), 10) || request.Inode != strconv.FormatUint(s.identity.inode, 10) {
		return nil, tableedit.ErrStale
	}
	result := &tableedit.DuckDBInspectionResult{Request: request}
	reply := s.withReadOnlyTransaction(ctx, protocol.Command{}, func() protocol.Response {
		_, rows, err := s.catalogQuery(ctx, `SELECT system.main.current_setting('default_collation')='',
			NOT EXISTS (SELECT 1 FROM system.main.duckdb_types() WHERE database_name=system.main.current_database() AND NOT internal AND logical_type<>'ENUM')`)
		if err != nil || len(rows) != 1 {
			return protocol.Response{Type: "error"}
		}
		plain := rows[0][0] == true && rows[0][1] == true
		for _, name := range request.Tables {
			object, err := s.inspectDuckDBTable(ctx, name, plain, request.IncludeMetadata, request.Sequence, request.DuckDBEnum)
			if err != nil || ctx.Err() != nil {
				return protocol.Response{Type: "error"}
			}
			if request.IncludeViews && object.Definition != nil {
				views, err := (duckDBReconstructionOwner{s}).reconstructionViews(ctx)
				if err != nil && !errors.Is(err, tableedit.ErrUnsupported) {
					return protocol.Response{Type: "error"}
				}
				if views == nil {
					views = []tableedit.DuckDBReconstructionView{}
				}
				object.Definition.DuckDBViews = &views
				if err != nil || !object.Definition.ValidViews(name) {
					object.State, object.Definition = "unsupported", nil
				}
			}
			result.Objects = append(result.Objects, object)
		}
		return protocol.Response{Type: "query.result"}
	})
	if reply.Type != "query.result" || !s.sameFile() || ctx.Err() != nil || len(result.Objects) != len(request.Tables) {
		return nil, tableedit.ErrStale
	}
	return result, nil
}

func (s *Session) inspectDuckDBTable(ctx context.Context, name string, plain, metadata bool, seq *tableedit.DuckDBSequence, enum *tableedit.DuckDBEnum) (tableedit.DuckDBInspectedObject, error) {
	result := tableedit.DuckDBInspectedObject{Name: name, State: "unsupported"}
	_, names, err := s.catalogQuery(ctx, visibleCatalogRelations+` SELECT name,kind FROM visible_relations WHERE schema_name='main'
		AND system.main.translate(name,'ABCDEFGHIJKLMNOPQRSTUVWXYZ','abcdefghijklmnopqrstuvwxyz')=? LIMIT 2`, foldCatalogIdentifier(name))
	if err != nil {
		return result, err
	}
	objects := &schemaObjects{}
	if enum != nil && !(duckDBEnumOwner{s}).enumMatches(ctx, *enum, len(names) != 0) {
		return result, nil
	}
	if seq != nil {
		if !(duckDBSequenceOwner{s}).sequenceMatches(ctx, tableedit.Baseline{}, seq.Name, len(names) != 0) {
			return result, nil
		}
		objects.Sequences = []logicalSequence{{Name: seq.Name, Next: 1, Minimum: 1, Increment: 1, Maximum: 1<<63 - 1}}
	}
	if len(names) == 0 {
		result.State = "absent"
		return result, nil
	}
	if len(names) != 1 || names[0][0] != name || names[0][1] != "table" {
		result.State = "occupied"
		return result, nil
	}
	_, rows, err := s.catalogQuery(ctx, `SELECT database_name,schema_oid,table_oid,table_name,comment,sql,
		COALESCE(system.main.cardinality(tags),0)::BIGINT FROM system.main.duckdb_tables()
		WHERE database_name=system.main.current_database() AND schema_name='main' AND table_name=? AND NOT temporary AND NOT internal`, name)
	if err != nil || len(rows) != 1 {
		return result, tableedit.ErrStale
	}
	sink := sc.NewCollector(ctx, sc.DefaultLimits())
	if err = s.captureSchemaTable(ctx, schemaRef("table", name), rows[0], plain, objects, sink); err != nil {
		return result, err
	}
	if len(sink.Capture.Issues) > 0 || len(sink.Capture.Tables) != 1 {
		return result, nil
	}
	table := sink.Capture.Tables[0]
	if len(table.Columns.Items) > tableedit.DuckDBCreateMaxColumns || len(table.Indexes.Items) > 16 {
		return result, nil
	}
	comments := tableedit.DuckDBComments{Columns: make([]*string, len(table.Columns.Items))}
	for _, option := range table.Options.Items {
		if !metadata || option.Name != "comment" || comments.Table != nil {
			return result, nil
		}
		comments.Table = &option.Value
	}
	hasComments := comments.Table != nil
	draft := tableedit.Draft{AuthoringVersion: 2}
	for i, c := range table.Columns.Items {
		if enum != nil && i == len(table.Columns.Items)-1 {
			if !matchesEnumColumn(c, *enum) {
				return result, nil
			}
			continue
		}
		if seq != nil && c.Ref.Name == seq.Column {
			def := c.Default.Value
			if def == nil || def.Kind != "sequence" || def.Sequence == nil || def.Sequence.Name != seq.Name ||
				def.Value == nil || *def.Value != "main."+seq.Name {
				return result, nil
			}
			c.Default = sc.Known(sc.Default{Kind: "none"})
		}
		if metadata && c.Comment.State == "known" && c.Comment.Value != nil {
			comments.Columns[i], hasComments = c.Comment.Value, true
			c.Comment = sc.Absent[string]()
		}
		column, ok := schemaPlanColumn(c, nil)
		if !ok {
			return result, nil
		}
		draft.Columns = append(draft.Columns, column)
	}
	draft, ok := schemaDraftKeys(table, draft)
	if !ok {
		return result, nil
	}
	definition := tableedit.DuckDBInspectedDefinition{Columns: tableedit.DuckDBCreateColumns(draft), Keys: tableedit.DuckDBCreateKeys(draft), Indexes: []tableedit.Index{}}
	if enum != nil {
		draft.DuckDBEnum = enum
		if len(table.Indexes.Items) != 0 || !tableedit.ValidDuckDBEnumCreate(draft, tableedit.Target{Schema: "main", Table: name, Create: true}) {
			return result, nil
		}
		definition.Columns = tableedit.DuckDBEnumColumns(draft)
		definition.DuckDBEnum = enum
	}
	if seq != nil {
		draft.DuckDBSequence = seq
		if len(table.Indexes.Items) != 0 || !tableedit.ValidDuckDBSequenceCreate(draft, tableedit.Target{Schema: "main", Table: name, Create: true}) {
			return result, nil
		}
		definition.Columns = tableedit.DuckDBSequenceColumns(draft)
	}
	if hasComments {
		definition.DuckDBComments = &comments
		if !definition.ValidComments() {
			return result, nil
		}
	}
	for _, index := range table.Indexes.Items {
		item, ok := schemaARTDefinition(index, definition.Columns)
		if !ok || !metadata && item.Definition != nil {
			return result, nil
		}
		definition.Indexes = append(definition.Indexes, item)
	}
	result.State, result.Definition = "table", &definition
	return result, nil
}
