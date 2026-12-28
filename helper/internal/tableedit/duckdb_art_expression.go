package tableedit

import "reflect"

const DuckDBARTExpressionRisk = "DuckDB computes the selected functions for existing rows and future writes. Review the resulting index values."
const DuckDBARTExpressionDrop = "Removing this index also removes its computed keys."

// Each computed key names a built-in from a closed vocabulary and exactly one
// input column. Neither a catalog statement nor an authored SQL slot is used.
type DuckDBARTTerm struct {
	Column, Function string
}

func (t DuckDBARTTerm) ValidFor(nativeType string) bool {
	switch t.Function {
	case "":
		return true
	case "lower", "upper", "trim", "length":
		return nativeType == "VARCHAR"
	case "year":
		switch nativeType {
		case "DATE", "TIMESTAMP", "TIMESTAMP_S", "TIMESTAMP_MS", "TIMESTAMP_NS":
			return true
		}
	}
	return false
}

// Preserve the original column-only wire representation for plain indexes.
func DuckDBARTDefinition(terms []DuckDBARTTerm) *IndexDefinition {
	def := &IndexDefinition{Method: "ART"}
	computed := false
	for _, t := range terms {
		term := IndexTerm{Column: &t.Column}
		if t.Function != "" {
			computed = true
			term.Options = []IndexOption{{Name: "duckDBFunction", Value: t.Function}}
		}
		def.Terms = append(def.Terms, term)
	}
	if !computed {
		return nil
	}
	return def
}

func DuckDBARTTerms(def *IndexDefinition, columns []ObservedColumn) ([]DuckDBARTTerm, bool) {
	if def == nil || len(def.Terms) < 1 || len(def.Terms) > len(columns) || len(def.Terms) > DuckDBCreateMaxColumns {
		return nil, false
	}
	available := map[string]string{}
	for _, column := range columns {
		available[column.Name] = column.NativeType
	}
	terms := make([]DuckDBARTTerm, len(def.Terms))
	for i, t := range def.Terms {
		if t.Column == nil {
			return nil, false
		}
		term := DuckDBARTTerm{Column: *t.Column}
		if len(t.Options) == 1 {
			term.Function = t.Options[0].Value
		}
		nativeType, ok := available[term.Column]
		if !ok || !term.ValidFor(nativeType) {
			return nil, false
		}
		delete(available, term.Column)
		terms[i] = term
	}
	if !reflect.DeepEqual(def, DuckDBARTDefinition(terms)) {
		return nil, false
	}
	return terms, true
}

func duckDBARTInputs(def *IndexDefinition, columns []ObservedColumn) []string {
	terms, ok := DuckDBARTTerms(def, columns)
	if !ok {
		return nil
	}
	inputs := make([]string, len(terms))
	for i, term := range terms {
		inputs[i] = term.Column
	}
	return inputs
}
