package protocol

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

const DuckDBParquetPreviewCapability = "duckdbParquetPreviewV1"
const DuckDBParquetPreviewCommand = "duckdb.parquetPreview"
const DuckDBParquetPreviewTerminal = "duckdb.parquetPreview.result"
const DuckDBParquetPreviewRequestBytes = 64 << 10
const DuckDBParquetPreviewResponseBytes = 2 << 20
const DuckDBParquetPreviewColumns = 32
const DuckDBParquetPreviewRows = 100

type DuckDBParquetPreviewRequest struct {
	Path         string                  `json:"path"`
	FileIdentity DuckDBAgentFileIdentity `json:"fileIdentity"`
}

func (r DuckDBParquetPreviewRequest) Valid() bool {
	_, _, identityOK := r.FileIdentity.Numbers()
	return identityOK && (DuckDBSettings{Path: r.Path}).Valid() && filepath.Clean(r.Path) == r.Path &&
		strings.EqualFold(filepath.Ext(r.Path), ".parquet")
}

type DuckDBParquetPreviewWorkerRequest struct {
	Type            string                      `json:"type"`
	RequestID       string                      `json:"requestId"`
	ProtocolVersion int                         `json:"protocolVersion"`
	Preview         DuckDBParquetPreviewRequest `json:"duckdbParquetPreview"`
}

// ParseDuckDBParquetPreviewWorkerRequest is intentionally independent of
// ParseCommand. Ordinary connections and session opcodes have no worker route.
func ParseDuckDBParquetPreviewWorkerRequest(frame []byte) (DuckDBParquetPreviewWorkerRequest, error) {
	var command DuckDBParquetPreviewWorkerRequest
	failure := &ProtocolError{Message: "Invalid DuckDB Parquet preview worker request."}
	if len(frame) >= DuckDBParquetPreviewRequestBytes || !utf8.Valid(frame) || !JSONUnicodeValid(frame) || !uniqueObjectKeys(frame) {
		return command, failure
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(frame, &fields) != nil || fields == nil {
		return command, failure
	}
	if stringField(fields, "requestId", &command.RequestID) && ValidID(command.RequestID) {
		failure.RequestID = command.RequestID
	}
	if len(fields) != 4 || failure.RequestID == "" || !stringField(fields, "type", &command.Type) || command.Type != DuckDBParquetPreviewCommand ||
		json.Unmarshal(fields["protocolVersion"], &command.ProtocolVersion) != nil || command.ProtocolVersion != Version {
		return command, failure
	}
	selection, valid := ParseDuckDBParquetSelection(fields["duckdbParquetPreview"])
	if !valid {
		return command, failure
	}
	command.Preview = selection
	return command, nil
}

func ParseDuckDBParquetSelection(raw json.RawMessage) (DuckDBParquetPreviewRequest, bool) {
	var selection DuckDBParquetPreviewRequest
	if len(raw) >= DuckDBParquetPreviewRequestBytes || !utf8.Valid(raw) || !JSONUnicodeValid(raw) || !uniqueObjectKeys(raw) {
		return selection, false
	}
	path, valid := changesObject(raw, "path|fileIdentity", "path", "fileIdentity")
	if !valid || len(path) != 2 || !stringField(path, "path", &selection.Path) {
		return selection, false
	}
	if fields, valid := changesObject(path["fileIdentity"], "device|inode", "device", "inode"); !valid || len(fields) != 2 {
		return selection, false
	}
	identity, valid := parseDuckDBAgentFileIdentity(path["fileIdentity"])
	if !valid {
		return selection, false
	}
	selection.FileIdentity = *identity
	return selection, selection.Valid()
}

type DuckDBParquetPreviewResult struct {
	Columns      []Column        `json:"columns"`
	Rows         [][]*string     `json:"rows"`
	NativeValues [][]NativeValue `json:"nativeValues"`
	HasMore      bool            `json:"hasMore"`
}

func (r DuckDBParquetPreviewResult) Valid() bool {
	if len(r.Columns) == 0 || len(r.Columns) > DuckDBParquetPreviewColumns || r.Rows == nil || r.NativeValues == nil ||
		len(r.Rows) > DuckDBParquetPreviewRows || r.HasMore && len(r.Rows) != DuckDBParquetPreviewRows ||
		!NativeMatrixValid(r.NativeValues, len(r.Rows), len(r.Columns)) {
		return false
	}
	for i, column := range r.Columns {
		if column.Index != i || column.Engine != "duckdb" || column.Name == "" || len(column.Name) > 256 || strings.ContainsRune(column.Name, 0) ||
			!utf8.ValidString(column.Name) || column.NativeType == "" || len(column.NativeType) > 2048 ||
			strings.ContainsRune(column.NativeType, 0) || !utf8.ValidString(column.NativeType) {
			return false
		}
	}
	for row, displayed := range r.Rows {
		if len(displayed) != len(r.Columns) {
			return false
		}
		for col, value := range displayed {
			native := r.NativeValues[row][col]
			if native.Engine != "duckdb" || native.NativeType != r.Columns[col].NativeType || (value == nil) != (native.Kind == "null") ||
				value != nil && !utf8.ValidString(*value) {
				return false
			}
		}
	}
	return true
}

func (r DuckDBParquetPreviewResult) marshalWorkerResponse(requestID string) ([]byte, error) {
	if !ValidID(requestID) || !r.Valid() {
		return nil, errors.New("Invalid DuckDB Parquet preview result.")
	}
	result, err := json.Marshal(struct {
		Type string `json:"type"`
		ID   string `json:"requestId"`
		DuckDBParquetPreviewResult
	}{DuckDBParquetPreviewTerminal, requestID, r})
	if err != nil || len(result)+1 > DuckDBParquetPreviewResponseBytes {
		return nil, errors.New("DuckDB Parquet preview result exceeds the wire limit.")
	}
	return result, nil
}
