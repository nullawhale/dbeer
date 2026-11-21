package protocol

import (
	"path/filepath"
	"strings"
	"unicode/utf8"
)

const (
	DuckDBReadOnlyCapability = "duckdbReadOnlyV1"
	DuckDBCatalogCapability  = "duckdbCatalogV1"
	DuckDBBrowseCapability   = "duckdbBrowseV1"
	DuckDBCreateCapability   = "duckdbCreateV1"
)

type DuckDBSettings struct {
	Path string `json:"path"`
}

func (s DuckDBSettings) Valid() bool {
	return filepath.IsAbs(s.Path) && utf8.ValidString(s.Path) && len(s.Path) <= 32768 && !strings.ContainsRune(s.Path, 0)
}
