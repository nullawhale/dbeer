//go:build cgo && darwin && arm64

package duckdb

import (
	"fmt"
	"strings"
	"unicode/utf8"

	db "github.com/duckdb/duckdb-go-bindings"
)

const rawGeometryMaxFields = 4
const rawGeometryTypeSQL = "SELECT system.main.typeof(?)"

var errRawGeometry = fmt.Errorf("%w The bundled driver cannot verify the GEOMETRY coordinate reference system exactly.", errRawShape)
var errRawGeometryLimit = fmt.Errorf("%w Select at most %d GEOMETRY fields.", errRawLimit, rawGeometryMaxFields)

// The CRS accessor returns a C string. Verify the complete annotated type
// against a length-bearing VARCHAR from a typed list with no row data.
func (c *rawSQLTypeReader) describeGeometry(typ db.LogicalType) (*rawShape, error) {
	c.geometryFields++
	if c.geometryFields > rawGeometryMaxFields {
		return nil, errRawGeometryLimit
	}
	crs := db.GeometryTypeGetCRS(typ)
	if len(crs) > rawMaxTypeBytes || !utf8.ValidString(crs) {
		return nil, errRawGeometry
	}
	name := "GEOMETRY"
	if crs != "" {
		name += "('" + strings.ReplaceAll(crs, "'", "''") + "')"
	}
	if len(name) > rawMaxTypeBytes {
		return nil, errRawLimit
	}
	null := db.CreateNullValue()
	defer db.DestroyValue(&null)
	if null.Ptr == nil {
		return nil, errRawGeometry
	}
	list := db.CreateListValue(typ, []db.Value{null})
	defer db.DestroyValue(&list)
	if list.Ptr == nil {
		return nil, errRawGeometry
	}
	names, err := c.readTypeText(rawGeometryTypeSQL, list, 1, rawMaxTypeBytes+2, errRawGeometry)
	if err != nil {
		return nil, err
	}
	if names[0] != name+"[]" {
		return nil, errRawGeometry
	}
	return &rawShape{kind: db.TypeGeometry, name: name, fixedNodes: 1}, nil
}
