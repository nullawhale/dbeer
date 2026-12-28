package protocol

import "reflect"

const DuckDBCheckpointCapability = "duckdbCheckpointV1"
const DuckDBCheckpointPreview = "duckdb.checkpoint.preview"
const DuckDBCheckpointApply = "duckdb.checkpoint.apply"

func IsDuckDBCheckpoint(kind string) bool {
	return kind == DuckDBCheckpointPreview || kind == DuckDBCheckpointApply
}

// No caller SQL, file path, table, or connection options are allowed. The
// operation is bound to the selected owner and its retained native observation.
func (c Command) ValidDuckDBCheckpoint() bool {
	if !ValidID(c.SessionID) || !ValidID(c.QueryID) || !ValidID(c.RequestID) || !IsDuckDBCheckpoint(c.Type) {
		return false
	}
	expected := Command{Type: c.Type, SessionID: c.SessionID, QueryID: c.QueryID, RequestID: c.RequestID}
	if c.Type == DuckDBCheckpointApply {
		if !transferDigest(c.DuckDBCheckpointReview) || !transferDigest(c.Authorization) {
			return false
		}
		expected.DuckDBCheckpointReview, expected.Authorization = c.DuckDBCheckpointReview, c.Authorization
	}
	return reflect.DeepEqual(c, expected)
}

type DuckDBCheckpoint struct {
	ReviewID       string `json:"reviewId"`
	Catalog        string `json:"catalog"`
	FileBytes      int64  `json:"fileBytes"`
	WALBytes       int64  `json:"walBytes"`
	AfterFileBytes *int64 `json:"afterFileBytes,omitempty"`
	AfterWALBytes  *int64 `json:"afterWALBytes,omitempty"`
}

func (r DuckDBCheckpoint) Valid(kind string) bool {
	if !transferDigest(r.ReviewID) || !changeNameValid(r.Catalog) || r.FileBytes <= 0 || r.WALBytes <= 0 {
		return false
	}
	switch kind {
	case DuckDBCheckpointPreview + ".result":
		return r.AfterFileBytes == nil && r.AfterWALBytes == nil
	case DuckDBCheckpointApply + ".result":
		return r.AfterFileBytes != nil && *r.AfterFileBytes > 0 && r.AfterWALBytes != nil && *r.AfterWALBytes == 0
	}
	return false
}
