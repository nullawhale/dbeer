package protocol

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"strconv"
	"strings"
	"unicode/utf8"

	"dbeer/helper/internal/duckscalar"
	"dbeer/helper/internal/tableedit"
)

const MaxDuckDBChangeRows = 32
const MaxDuckDBChangeColumns = 16
const MaxDuckDBChangeValueBytes = 1 << 20

type ChangesRequest struct {
	DuckDBDefaults       bool             `json:"duckDBDefaults,omitempty"`
	Schema               string           `json:"schema"`
	Table                string           `json:"table"`
	Columns              []SnapshotColumn `json:"columns"`
	Changes              []RowChange      `json:"changes"`
	SourceServerIdentity string           `json:"sourceServerIdentity,omitempty"`
}

type SnapshotColumn struct {
	Name       string `json:"name"`
	Engine     string `json:"engine"`
	NativeType string `json:"nativeType"`
}

type RowChange struct {
	StorageToken string             `json:"storageToken,omitempty"`
	Kind         string             `json:"kind"`
	Original     []CellValue        `json:"original,omitempty"`
	Values       []ColumnAssignment `json:"values,omitempty"`
}

type ColumnAssignment struct {
	Column string    `json:"column"`
	Value  CellValue `json:"value"`
}

type CellValue struct {
	Kind  string  `json:"kind"`
	Value *string `json:"value,omitempty"`
}

func changeNameValid(value string) bool {
	return value != "" && len(value) <= 1024 && utf8.ValidString(value) && !strings.ContainsRune(value, 0)
}

func (value CellValue) Valid(allowDefault bool) bool {
	switch value.Kind {
	case "sqliteInteger", "sqliteReal", "sqliteText", "sqliteBlob":
		if value.Value == nil {
			return false
		}
		return (SQLiteValue{Type: strings.ToLower(strings.TrimPrefix(value.Kind, "sqlite")), Value: *value.Value}).Valid()
	case "null":
		return value.Value == nil
	case "default":
		return allowDefault && value.Value == nil
	case "text":
		return value.Value != nil && len(*value.Value) <= 8*1024*1024 && utf8.ValidString(*value.Value)
	case "binary":
		if value.Value == nil || len(*value.Value) > 12*1024*1024 {
			return false
		}
		_, err := base64.StdEncoding.DecodeString(*value.Value)
		return err == nil
	default:
		return false
	}
}

func (request ChangesRequest) Valid() bool {
	if !changeNameValid(request.Schema) || !changeNameValid(request.Table) || len(request.Columns) == 0 || len(request.Columns) > 4096 || len(request.Changes) == 0 || len(request.Changes) > 1000 {
		return false
	}
	if request.Columns[0].Engine == "duckdb" {
		return request.validDuckDB()
	}
	if request.DuckDBDefaults {
		return false
	}
	boundSource := request.SourceServerIdentity != ""
	if boundSource && !validSourceServerIdentity(request.SourceServerIdentity) {
		return false
	}
	columns := map[string]bool{}
	for _, column := range request.Columns {
		if !changeNameValid(column.Name) || columns[column.Name] || (column.Engine != "postgresql" && column.Engine != "mysql" && column.Engine != "mariadb" && column.Engine != "cassandra" && column.Engine != "sqlite") ||
			column.NativeType == "" || len(column.NativeType) > 65536 || !utf8.ValidString(column.NativeType) || strings.ContainsRune(column.NativeType, 0) ||
			boundSource && column.Engine != "mariadb" {
			return false
		}
		columns[column.Name] = true
	}
	for _, change := range request.Changes {
		if len(change.StorageToken) > 4096 || !utf8.ValidString(change.StorageToken) || strings.ContainsAny(change.StorageToken, "\x00\r\n") ||
			change.Kind == "insert" && change.StorageToken != "" || boundSource && change.Kind != "update" {
			return false
		}
		switch change.Kind {
		case "insert":
			if len(change.Original) != 0 {
				return false
			}
		case "update", "delete":
			if len(change.Original) != len(request.Columns) {
				return false
			}
		default:
			return false
		}
		if change.Kind == "update" && len(change.Values) == 0 || change.Kind == "delete" && len(change.Values) != 0 || len(change.Values) > len(columns) {
			return false
		}
		for _, value := range change.Original {
			if !value.Valid(false) {
				return false
			}
		}
		assigned := map[string]bool{}
		for _, assignment := range change.Values {
			if !columns[assignment.Column] || assigned[assignment.Column] || !assignment.Value.Valid(true) {
				return false
			}
			assigned[assignment.Column] = true
		}
	}
	return true
}

// DuckDBBigInt accepts either a canonical signed decimal or an explicit SQL
// NULL. A table-specific primary key may impose a stricter nonnull rule.
func (value CellValue) DuckDBBigInt() (number int64, null, ok bool) {
	if value.Kind == "null" && value.Value == nil {
		return 0, true, true
	}
	if value.Kind != "text" || value.Value == nil || len(*value.Value) > 20 {
		return 0, false, false
	}
	parsed, err := strconv.ParseInt(*value.Value, 10, 64)
	return parsed, false, err == nil && strconv.FormatInt(parsed, 10) == *value.Value
}

func DuckDBReviewedNativeType(nativeType string) bool {
	return DuckDBChangeNativeType(nativeType) || duckscalar.Extended(nativeType)
}

// This original subset is also used by legacy logical backup and transfers.
func DuckDBChangeNativeType(nativeType string) bool {
	switch nativeType {
	case "INTEGER", "BIGINT", "BOOLEAN", "VARCHAR", "BLOB":
		return true
	default:
		precision, _ := duckDBChangeDecimalType(nativeType)
		return precision != 0
	}
}

func duckDBChangeDecimalType(nativeType string) (precision, scale int) {
	inner, prefix := strings.CutPrefix(nativeType, "DECIMAL(")
	inner, suffix := strings.CutSuffix(inner, ")")
	width, fraction, found := strings.Cut(inner, ",")
	precision, widthErr := strconv.Atoi(width)
	scale, scaleErr := strconv.Atoi(fraction)
	if !prefix || !suffix || !found || widthErr != nil || scaleErr != nil || precision < 1 || precision > 38 ||
		scale < 0 || scale > precision || strconv.Itoa(precision) != width || strconv.Itoa(scale) != fraction {
		return 0, 0
	}
	return precision, scale
}

func (value CellValue) validDuckDBChangeValue(nativeType string) bool {
	if value.Kind == "null" {
		return value.Value == nil
	}
	if value.Value == nil {
		return false
	}
	text := *value.Value
	if nativeType == "BLOB" {
		if value.Kind != "binary" {
			return false
		}
		bytes, err := base64.StdEncoding.Strict().DecodeString(text)
		return err == nil && base64.StdEncoding.EncodeToString(bytes) == text
	}
	if value.Kind != "text" {
		return false
	}
	if duckscalar.Extended(nativeType) {
		canonical, ok := duckscalar.Canonical(nativeType, text)
		return ok && canonical == text
	}
	switch nativeType {
	case "INTEGER", "BIGINT":
		bits := 64
		if nativeType == "INTEGER" {
			bits = 32
		}
		number, err := strconv.ParseInt(text, 10, bits)
		return err == nil && strconv.FormatInt(number, 10) == text
	case "BOOLEAN":
		return text == "true" || text == "false"
	case "VARCHAR":
		return utf8.ValidString(text)
	default:
		precision, scale := duckDBChangeDecimalType(nativeType)
		return tableedit.ValidDuckDBDecimalValue(text, precision, scale)
	}
}

func (request ChangesRequest) validDuckDB() bool {
	if len(request.Schema) > 256 || len(request.Table) > 256 ||
		len(request.Columns) > MaxDuckDBChangeColumns ||
		len(request.Changes) > MaxDuckDBChangeRows || !validSourceServerIdentity(request.SourceServerIdentity) {
		return false
	}
	columns := make(map[string]string, len(request.Columns))
	for _, column := range request.Columns {
		if !changeNameValid(column.Name) || len(column.Name) > 256 || column.Engine != "duckdb" ||
			columns[column.Name] != "" || !DuckDBReviewedNativeType(column.NativeType) {
			return false
		}
		columns[column.Name] = column.NativeType
	}
	hasDefault := false
	bytes := 0
	validValue := func(value CellValue, nativeType string) bool {
		if value.Value != nil {
			bytes += len(*value.Value)
		}
		return bytes <= MaxDuckDBChangeValueBytes && value.validDuckDBChangeValue(nativeType)
	}
	for _, change := range request.Changes {
		if change.StorageToken != "" {
			return false
		}
		switch change.Kind {
		case "insert":
			if change.Original != nil || len(change.Values) != len(columns) {
				return false
			}
		case "update":
			if len(change.Original) != len(columns) || len(change.Values) == 0 || len(change.Values) >= len(columns) {
				return false
			}
		case "delete":
			if len(change.Original) != len(columns) || change.Values != nil {
				return false
			}
		default:
			return false
		}
		for i, value := range change.Original {
			if !validValue(value, request.Columns[i].NativeType) {
				return false
			}
		}
		assigned := make(map[string]bool, len(change.Values))
		for _, assignment := range change.Values {
			nativeType := columns[assignment.Column]
			isDefault := assignment.Value.Kind == "default" && assignment.Value.Value == nil && request.DuckDBDefaults
			hasDefault = hasDefault || isDefault
			if nativeType == "" || assigned[assignment.Column] || !isDefault && !validValue(assignment.Value, nativeType) {
				return false
			}
			assigned[assignment.Column] = true
		}
	}
	return request.DuckDBDefaults == hasDefault
}

func parseChanges(raw json.RawMessage) (ChangesRequest, bool) {
	var request ChangesRequest
	if !uniqueObjectKeys(raw) || !exactChangesKeys(raw) {
		return request, false
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&request) != nil {
		return request, false
	}
	var extra any
	if decoder.Decode(&extra) != io.EOF {
		return request, false
	}
	return request, request.Valid()
}

// encoding/json otherwise accepts case-insensitive aliases of struct fields.
// Check exact wire names recursively before decoding the typed representation.
func changesObject(raw json.RawMessage, allowed string, requiredNames ...string) (map[string]json.RawMessage, bool) {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || fields == nil {
		return nil, false
	}
	for name := range fields {
		if !strings.Contains("|"+allowed+"|", "|"+name+"|") {
			return nil, false
		}
	}
	for _, name := range requiredNames {
		if !required(fields, name) {
			return nil, false
		}
	}
	return fields, true
}

func exactChangesKeys(raw json.RawMessage) bool {
	root, ok := changesObject(raw, "schema|table|columns|changes|sourceServerIdentity|duckDBDefaults", "schema", "table", "columns", "changes")
	if !ok {
		return false
	}
	if raw, exists := root["duckDBDefaults"]; exists && string(raw) != "true" {
		return false
	}
	if raw, exists := root["sourceServerIdentity"]; exists {
		var identity string
		if !required(root, "sourceServerIdentity") || json.Unmarshal(raw, &identity) != nil || !validSourceServerIdentity(identity) {
			return false
		}
	}
	var columns, changes []json.RawMessage
	if json.Unmarshal(root["columns"], &columns) != nil || json.Unmarshal(root["changes"], &changes) != nil {
		return false
	}
	for _, column := range columns {
		if _, ok := changesObject(column, "name|engine|nativeType", "name", "engine", "nativeType"); !ok {
			return false
		}
	}
	for _, change := range changes {
		fields, ok := changesObject(change, "kind|original|values|storageToken", "kind")
		if !ok {
			return false
		}
		if raw, exists := fields["storageToken"]; exists {
			var token string
			if !required(fields, "storageToken") || json.Unmarshal(raw, &token) != nil || token == "" {
				return false
			}
		}
		var original, values []json.RawMessage
		if raw, exists := fields["original"]; exists && json.Unmarshal(raw, &original) != nil {
			return false
		}
		if raw, exists := fields["values"]; exists && json.Unmarshal(raw, &values) != nil {
			return false
		}
		for _, value := range original {
			if _, ok := changesObject(value, "kind|value", "kind"); !ok {
				return false
			}
		}
		for _, assignment := range values {
			fields, ok := changesObject(assignment, "column|value", "column", "value")
			if !ok {
				return false
			}
			if _, ok := changesObject(fields["value"], "kind|value", "kind"); !ok {
				return false
			}
		}
	}
	return true
}
