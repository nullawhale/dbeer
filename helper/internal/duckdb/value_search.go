//go:build cgo && darwin && arm64

package duckdb

func (s *Session) SupportsDuckDBValueSearch() bool {
	return s.valueSearch && s.SupportsDuckDBBrowseFilters() && !s.managedWrites
}
