//go:build cgo && darwin && arm64

package duckdb

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"

	"dbeer/helper/internal/protocol"
)

// A single use cursor belongs to the most recent complete page of this
// physical owner. Only a random handle crosses the protocol. Key values are
// discarded with the page lease and never interpolated into SQL.
type browseCursor struct {
	token     string
	request   [32]byte
	order     []string
	predicate string
	args      []any
}

func browseCursorRequest(r protocol.CatalogRequest) [32]byte {
	r.Page, r.Cursor = 0, ""
	data, _ := json.Marshal(r)
	return sha256.Sum256(data)
}

func (lease *loadedBrowseLease) resume(c protocol.Command, relation catalogRelation, order []string) *browseCursor {
	if lease == nil || lease.sessionID != c.SessionID || lease.queryID == c.QueryID ||
		!sameLoadedBrowseRelation(lease.relation, relation) || lease.next == nil ||
		lease.next.token != c.Catalog.Cursor || lease.next.request != browseCursorRequest(*c.Catalog) ||
		!slices.Equal(order, lease.next.order) {
		return nil
	}
	return lease.next
}

// An incomplete, unsupported or oversized boundary retains offset paging.
// A full final page can yield a handle whose continuation is empty.
func makeBrowseCursor(r protocol.CatalogRequest, result protocol.Response, order []string) *browseCursor {
	if len(order) == 0 || len(order) > maxDuckDBSortColumns+32 || result.Truncated ||
		len(result.NativeValues) != catalogPageSize || result.RowCount != catalogPageSize || len(result.Rows) != catalogPageSize {
		return nil
	}
	row := result.NativeValues[catalogPageSize-1]
	if len(row) != len(result.Columns) {
		return nil
	}
	fields := make(map[string]int, len(result.Columns))
	for index, column := range result.Columns {
		field := quoteCatalogIdentifier(column.Name)
		if column.NativeType == "VARCHAR" {
			field += ` COLLATE "binary"`
		}
		if _, exists := fields[field]; exists {
			return nil
		}
		fields[field] = index
	}
	// The order ends in all remaining primary-key columns, so no two
	// rows can be tied. Nest the equality cases to bind at most 2N values.
	remaining := 64 << 10
	var predicate string
	var args []any
	for i := len(order) - 1; i >= 0; i-- {
		field, descending := strings.CutSuffix(order[i], " DESC NULLS LAST")
		if !descending {
			field = strings.TrimSuffix(field, " ASC NULLS LAST")
		}
		index, ok := fields[field]
		if !ok {
			return nil
		}
		cell, column := row[index], result.Columns[index]
		if !profileSampleScalar(column.NativeType, true) || !cell.Valid() || column.Engine != "duckdb" ||
			cell.NativeType != "" && cell.NativeType != column.NativeType || cell.Engine != "" && cell.Engine != "duckdb" {
			return nil
		}
		if cell.Kind == "null" {
			if predicate == "" {
				predicate = "FALSE"
			} else {
				predicate = "(" + field + " IS NULL AND " + predicate + ")"
			}
			continue
		}
		if cell.Value == nil || len(*cell.Value) > remaining {
			return nil
		}
		remaining -= len(*cell.Value)
		filter := protocol.CatalogFilter{Column: column.Name, Operator: "eq", Value: cell.Value}
		if _, _, err := exactBrowseCondition(filter, column.NativeType); err != nil || !filter.Valid() {
			return nil
		}
		operand := "CAST(? AS " + column.NativeType + ")"
		if column.NativeType == "BLOB" {
			operand = "system.main.from_base64(?)"
		}
		comparison := " > "
		if descending {
			comparison = " < "
		}
		step := field + comparison + operand + " OR " + field + " IS NULL"
		if predicate == "" {
			args = []any{*cell.Value}
		} else {
			step += " OR (" + field + " = " + operand + " AND " + predicate + ")"
			args = append([]any{*cell.Value, *cell.Value}, args...)
		}
		predicate = "(" + step + ")"
	}
	var token [32]byte
	if _, err := rand.Read(token[:]); err != nil {
		return nil
	}
	return &browseCursor{token: hex.EncodeToString(token[:]), request: browseCursorRequest(r), order: order,
		predicate: predicate, args: args}
}
