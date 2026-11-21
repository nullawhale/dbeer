package protocol

import (
	"encoding/json"
	"path/filepath"
)

const DuckDBPhysicalBackupCapability = "duckdbPhysicalBackupV1"
const DuckDBLogicalBackupCapability = "duckdbLogicalBackupV1"

type DuckDBBackupRequest struct {
	Path string `json:"path"`
}

func (request DuckDBBackupRequest) Valid() bool {
	return (DuckDBSettings{Path: request.Path}).Valid() && filepath.Clean(request.Path) == request.Path
}

func (request DuckDBBackupRequest) ValidLogical() bool {
	return request.Valid() && request.Path != string(filepath.Separator)
}

func parseDuckDBBackup(raw json.RawMessage) (DuckDBBackupRequest, bool) {
	var request DuckDBBackupRequest
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || len(fields) != 1 ||
		!stringField(fields, "path", &request.Path) || !request.Valid() {
		return request, false
	}
	return request, true
}
