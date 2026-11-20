package protocol

import (
	"encoding/json"
	"errors"
)

// ResultSource is ephemeral provenance from a completed, explicitly supported
// SELECT. It is never restored, inferred from labels, or trusted as permission
// to write: changes.preview/apply independently reload and validate the table.
type ResultSource struct {
	Schema               string               `json:"schema"`
	Table                string               `json:"table"`
	Columns              []ResultSourceColumn `json:"columns"`
	ReadOnlyReason       string               `json:"readOnlyReason,omitempty"`
	OperationSupport     *OperationSupport    `json:"operationSupport,omitempty"`
	SourceServerIdentity string               `json:"sourceServerIdentity,omitempty"`
}

// Each entry aligns with one result column. TableIndex is the canonical table
// ordinal used to reconstruct the complete original row for existing Apply.
type ResultSourceColumn struct {
	Name       string `json:"name"`
	NativeType string `json:"nativeType"`
	TableIndex int    `json:"tableIndex"`
	PrimaryKey int    `json:"primaryKey"`
	Editable   bool   `json:"editable"`
	Generated  bool   `json:"generated"`
}

// An unsupported source carries an empty array, preserving a stable wire shape.
func (source ResultSource) MarshalJSON() ([]byte, error) {
	if source.OperationSupport != nil && (!source.OperationSupport.Valid() || source.OperationSupport.Scope != "result") {
		return nil, errors.New("invalid source operation support")
	}
	if source.SourceServerIdentity != "" && !validSourceServerIdentity(source.SourceServerIdentity) {
		return nil, errors.New("invalid result source server identity")
	}
	type plain ResultSource
	if source.Columns == nil {
		source.Columns = []ResultSourceColumn{}
	}
	return json.Marshal(plain(source))
}

func validSourceServerIdentity(value string) bool {
	if len(value) != 64 {
		return false
	}
	for _, c := range value {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}
