//go:build !cgo || !darwin || !arm64

package duckdb

import sc "dbeer/helper/internal/schemacompare"

func schemaObjectDefinition(sc.Capture, sc.Ref) []string                          { return nil }
func schemaObjectColumns(sc.Capture, sc.Table) ([]string, map[sc.Dependency]bool) { return nil, nil }
