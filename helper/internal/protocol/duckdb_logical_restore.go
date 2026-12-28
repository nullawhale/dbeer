package protocol

import (
	"encoding/json"
	"path/filepath"
	"strings"
)

const (
	DuckDBLogicalMaxTables          = 8
	DuckDBLogicalMaxRows            = 10_000
	DuckDBLogicalRestoreCapability  = "duckdbLogicalRestoreV1"
	DuckDBLogicalRestoreReviewType  = "duckdb.logicalRestore.review"
	DuckDBLogicalRestoreApplyType   = "duckdb.logicalRestore.apply"
	DuckDBLogicalRestoreReviewReply = "duckdb.logicalRestore.review.result"
	DuckDBLogicalRestoreApplyReply  = "duckdb.logicalRestore.apply.result"
)

// DuckDBLogicalRestoreRequest belongs only to a standalone restore worker.
type DuckDBLogicalRestoreRequest struct {
	PackagePath     string `json:"packagePath,omitempty"`
	ReviewID        string `json:"reviewId,omitempty"`
	DestinationPath string `json:"destinationPath,omitempty"`
}

type DuckDBLogicalRestoreTable struct {
	Name     string `json:"name"`
	RowCount int    `json:"rowCount"`
}

type DuckDBLogicalRestoreReview struct {
	ID            string                      `json:"id"`
	PackageSHA256 string                      `json:"packageSHA256"`
	Tables        []DuckDBLogicalRestoreTable `json:"tables"`
	Objects       *DuckDBLogicalObjects       `json:"objects,omitempty"`
}

// V4 carries counts only. No user expressions, default values or file
// contents are sent to the client to prepare a restore review.
type DuckDBLogicalObjects struct {
	Sequences int `json:"sequences"`
	EnumTypes int `json:"enumTypes"`
	Views     int `json:"views"`
	Defaults  int `json:"defaults"`
	Generated int `json:"generated"`
}

func (o DuckDBLogicalObjects) Valid(tableCount int) bool {
	return o.Sequences >= 0 && o.Sequences <= 16 && o.EnumTypes >= 0 && o.EnumTypes <= 16 &&
		o.Views >= 0 && o.Views <= 16 && o.Defaults >= 0 && o.Defaults <= 16*tableCount &&
		o.Generated >= 0 && o.Generated <= 16*tableCount-o.Defaults && o != (DuckDBLogicalObjects{})
}

type DuckDBLogicalRestoreReceipt struct {
	ReviewID        string `json:"reviewId"`
	PackageSHA256   string `json:"packageSHA256"`
	DestinationPath string `json:"destinationPath"`
}

func (request DuckDBLogicalRestoreRequest) Valid(command string) bool {
	switch command {
	case DuckDBLogicalRestoreReviewType:
		return request.ReviewID == "" && request.DestinationPath == "" && (DuckDBBackupRequest{Path: request.PackagePath}).ValidLogical()
	case DuckDBLogicalRestoreApplyType:
		return request.PackagePath == "" && dataDigest(request.ReviewID) && duckDBLogicalRestoreFile(request.DestinationPath)
	default:
		return false
	}
}

func duckDBLogicalRestoreFile(path string) bool {
	return (DuckDBBackupRequest{Path: path}).Valid() && filepath.Ext(path) == ".duckdb" &&
		filepath.Base(path) != ".duckdb" && !strings.ContainsAny(path, "?#")
}

func (r DuckDBLogicalRestoreReview) Valid() bool {
	if !dataDigest(r.ID) || !dataDigest(r.PackageSHA256) || len(r.Tables) == 0 || len(r.Tables) > DuckDBLogicalMaxTables {
		return false
	}
	last, total := "", 0
	for _, table := range r.Tables {
		if !DuckDBLogicalIdentifier(table.Name) || table.Name <= last || table.RowCount < 0 || table.RowCount > DuckDBLogicalMaxRows-total {
			return false
		}
		last, total = table.Name, total+table.RowCount
	}
	return r.Objects == nil || r.Objects.Valid(len(r.Tables))
}

func (r DuckDBLogicalRestoreReceipt) Valid() bool {
	return dataDigest(r.ReviewID) && dataDigest(r.PackageSHA256) && duckDBLogicalRestoreFile(r.DestinationPath)
}

// The logical backup scope and its restore worker use the same closed names.
func DuckDBLogicalIdentifier(name string) bool {
	if name == "" || len(name) > 63 || name[0] < 'a' || name[0] > 'z' {
		return false
	}
	for _, c := range name[1:] {
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '_' {
			return false
		}
	}
	return true
}

func parseDuckDBLogicalRestore(raw json.RawMessage, command string) (*DuckDBLogicalRestoreRequest, bool) {
	var request DuckDBLogicalRestoreRequest
	switch command {
	case DuckDBLogicalRestoreReviewType:
		fields, ok := changesObject(raw, "packagePath", "packagePath")
		if !ok || !stringField(fields, "packagePath", &request.PackagePath) {
			return nil, false
		}
	case DuckDBLogicalRestoreApplyType:
		fields, ok := changesObject(raw, "reviewId|destinationPath", "reviewId", "destinationPath")
		if !ok || !stringField(fields, "reviewId", &request.ReviewID) || !stringField(fields, "destinationPath", &request.DestinationPath) {
			return nil, false
		}
	default:
		return nil, false
	}
	return &request, request.Valid(command)
}
