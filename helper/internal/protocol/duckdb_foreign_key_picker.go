package protocol

import (
	"encoding/json"
	"strconv"
	"strings"
)

const DuckDBForeignKeyLabelsCapability = "duckdbForeignKeyLabelsV1"
const DuckDBForeignKeyPickerCatalogKind = "duckdbForeignKeyPicker"

func (r CatalogRequest) validDuckDBForeignKeyPicker() bool {
	if r.Schema != "main" || !(CatalogRelationTarget{Schema: r.Schema, Name: r.Object}).Valid() ||
		r.ObjectKind != "table" || !ValidID(r.DuckDBForeignKeyPickerSourceQueryID) ||
		strings.ContainsRune(r.DuckDBForeignKeyPickerSourceQueryID, 0) ||
		r.Page < 0 || r.Page > 49 || r.Identity != "" || r.Search != "" || r.Cursor != "" ||
		r.Sort != nil || r.Filters != nil || r.RelationshipScope != nil || r.TypeChange != nil ||
		r.DuckDBProfileSample != nil || r.DuckDBIncomingSourceQueryID != "" {
		return false
	}
	if r.FilterExpression == nil {
		return r.DuckDBForeignKeyPickerType == "" && !r.DuckDBForeignKeyPickerLabel
	}
	filter := r.FilterExpression
	if r.Page != 0 && r.DuckDBForeignKeyPickerType == "" || !filter.Valid() || filter.Kind != "condition" || filter.Condition == nil {
		return false
	}
	c := filter.Condition
	if c.Value == nil || c.SQLiteValue != nil || c.NativeValue != nil {
		return false
	}
	if r.DuckDBForeignKeyPickerLabel {
		return r.DuckDBForeignKeyPickerType == "VARCHAR" && (c.Operator == "eq" || c.Operator == "contains") &&
			*c.Value != "" && len(*c.Value) <= 4096 && !strings.ContainsRune(*c.Value, 0)
	}
	if c.Operator != "eq" {
		return false
	}
	if native := r.DuckDBForeignKeyPickerType; native != "" {
		kind := "text"
		if native == "BLOB" {
			kind = "binary"
		}
		return len(*c.Value) <= 4096 && DuckDBReviewedNativeType(native) && (CellValue{Kind: kind, Value: c.Value}).validDuckDBChangeValue(native)
	}
	key, err := strconv.ParseInt(*c.Value, 10, 64)
	return err == nil && strconv.FormatInt(key, 10) == *c.Value
}

func parseDuckDBForeignKeyPicker(raw json.RawMessage) (CatalogRequest, bool) {
	fields, ok := changesObject(raw, "kind|schema|object|objectKind|duckdbForeignKeyPickerSourceQueryId|duckdbForeignKeyPickerType|duckdbForeignKeyPickerLabel|page|filterExpression",
		"kind", "schema", "object", "objectKind", "duckdbForeignKeyPickerSourceQueryId")
	r := CatalogRequest{Kind: DuckDBForeignKeyPickerCatalogKind}
	if !ok || !stringField(fields, "schema", &r.Schema) || !stringField(fields, "object", &r.Object) ||
		!stringField(fields, "objectKind", &r.ObjectKind) ||
		!stringField(fields, "duckdbForeignKeyPickerSourceQueryId", &r.DuckDBForeignKeyPickerSourceQueryID) {
		return r, false
	}
	if _, exists := fields["duckdbForeignKeyPickerType"]; exists && (!stringField(fields, "duckdbForeignKeyPickerType", &r.DuckDBForeignKeyPickerType) || r.DuckDBForeignKeyPickerType == "") {
		return r, false
	}
	if label, exists := fields["duckdbForeignKeyPickerLabel"]; exists {
		if json.Unmarshal(label, &r.DuckDBForeignKeyPickerLabel) != nil || !r.DuckDBForeignKeyPickerLabel {
			return r, false
		}
	}
	if page, exists := fields["page"]; exists && (!required(fields, "page") || json.Unmarshal(page, &r.Page) != nil) {
		return r, false
	}
	if rawFilter, exists := fields["filterExpression"]; exists {
		var filter CatalogFilterExpression
		if !required(fields, "filterExpression") || json.Unmarshal(rawFilter, &filter) != nil {
			return r, false
		}
		r.FilterExpression = &filter
	}
	return r, r.validDuckDBForeignKeyPicker()
}

func (c Command) ValidDuckDBForeignKeyPicker() bool {
	return c.Type == "catalog" && c.Catalog != nil && c.Catalog.Kind == DuckDBForeignKeyPickerCatalogKind &&
		c.Catalog.validDuckDBForeignKeyPicker() && ValidID(c.SessionID) && ValidID(c.QueryID) &&
		c.QueryID != c.Catalog.DuckDBForeignKeyPickerSourceQueryID && c.ResultValues == NativeResultValuesFormat &&
		!c.Stream && c.SQL == "" && c.Parameters == nil && c.Export == nil
}
