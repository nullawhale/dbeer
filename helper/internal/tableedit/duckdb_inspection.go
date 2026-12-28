package tableedit

import "strconv"

// Observation is a new, read-only catalog request. The historical identifiers
// correlate the response; they do not authorize any operation.
type DuckDBInspection struct {
	PlanID          string          `json:"planId"`
	ExecutionID     string          `json:"executionId"`
	Device          string          `json:"device"`
	Inode           string          `json:"inode"`
	Tables          []string        `json:"tables"`
	IncludeMetadata bool            `json:"includeMetadata,omitempty"`
	IncludeViews    bool            `json:"includeViews,omitempty"`
	DuckDBEnum      *DuckDBEnum     `json:"duckDBEnum,omitempty"`
	Sequence        *DuckDBSequence `json:"sequence,omitempty"`
}

func (r DuckDBInspection) Valid() bool {
	if r.IncludeViews && (!r.IncludeMetadata || len(r.Tables) != 1) {
		return false
	}
	if r.DuckDBEnum != nil && (!r.DuckDBEnum.Valid() || len(r.Tables) != 1 || r.IncludeMetadata || r.Sequence != nil) {
		return false
	}
	if r.Sequence != nil && (r.Sequence.Expression() == "" || len(r.Tables) != 1 || r.IncludeMetadata) {
		return false
	}
	if !ID(r.PlanID) || !ID(r.ExecutionID) || len(r.Tables) == 0 || len(r.Tables) > DuckDBAtomicCreateMaxTables {
		return false
	}
	device, err := strconv.ParseUint(r.Device, 10, 32)
	if err != nil || strconv.FormatUint(device, 10) != r.Device {
		return false
	}
	inode, err := strconv.ParseUint(r.Inode, 10, 64)
	if err != nil || inode == 0 || strconv.FormatUint(inode, 10) != r.Inode {
		return false
	}
	seen := map[string]bool{}
	for _, table := range r.Tables {
		name := foldDuckDBIdentifier(table)
		if !Identifier(table) || seen[name] {
			return false
		}
		seen[name] = true
	}
	return true
}

type DuckDBInspectionResult struct {
	Request DuckDBInspection        `json:"request"`
	Objects []DuckDBInspectedObject `json:"objects"`
}

type DuckDBInspectedObject struct {
	Name       string                     `json:"name"`
	State      string                     `json:"state"`
	Definition *DuckDBInspectedDefinition `json:"definition,omitempty"`
}

type DuckDBInspectedDefinition struct {
	Columns        []ObservedColumn `json:"columns"`
	Keys           []Key            `json:"keys"`
	Indexes        []Index          `json:"indexes"`
	DuckDBEnum     *DuckDBEnum      `json:"duckDBEnum,omitempty"`
	DuckDBComments *DuckDBComments  `json:"duckDBComments,omitempty"`
	// A present empty inventory means all projections disappeared. An omitted
	// inventory is an older or narrower observation with no evidence of views.
	DuckDBViews *[]DuckDBReconstructionView `json:"duckDBViews,omitempty"`
}

func (d DuckDBInspectedDefinition) ValidViews(table string) bool {
	if d.DuckDBViews == nil || *d.DuckDBViews == nil {
		return false
	}
	return len(*d.DuckDBViews) == 0 || validDuckDBViews(Baseline{
		Target: Target{Schema: "main", Table: table}, Columns: d.Columns, DuckDBViews: *d.DuckDBViews,
	})
}

func (d DuckDBInspectedDefinition) ValidComments() bool {
	return validDuckDBComments(d.DuckDBComments, len(d.Columns))
}
