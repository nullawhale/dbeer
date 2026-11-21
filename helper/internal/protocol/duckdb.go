package protocol

import (
	"encoding/json"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	DuckDBReadOnlyCapability      = "duckdbReadOnlyV1"
	DuckDBCatalogCapability       = "duckdbCatalogV1"
	DuckDBBrowseCapability        = "duckdbBrowseV1"
	DuckDBCreateCapability        = "duckdbCreateV1"
	DuckDBReviewedWriteCapability = "duckdbReviewedWriteV1"
)

const DuckDBAgentFileIdentityCapability = "duckdbAgentFileIdentityV1"
const DuckDBExplainCapability = "duckdbExplainV1"

type DuckDBSettings struct {
	Path           string `json:"path"`
	ReviewedWrites bool   `json:"reviewedWrites,omitempty"`
}

func (s DuckDBSettings) Valid() bool {
	return filepath.IsAbs(s.Path) && utf8.ValidString(s.Path) && len(s.Path) <= 32768 && !strings.ContainsRune(s.Path, 0)
}

// DuckDBAgentFileIdentity binds one explicitly shared local profile to a live
// Darwin file. The device is the unsigned bit pattern of Darwin's dev_t.
type DuckDBAgentFileIdentity struct {
	Device string `json:"device"`
	Inode  string `json:"inode"`
}

func (identity DuckDBAgentFileIdentity) Numbers() (uint32, uint64, bool) {
	if len(identity.Device) > 10 || len(identity.Inode) > 20 {
		return 0, 0, false
	}
	device, deviceErr := strconv.ParseUint(identity.Device, 10, 32)
	inode, inodeErr := strconv.ParseUint(identity.Inode, 10, 64)
	if deviceErr != nil || inodeErr != nil || inode == 0 ||
		strconv.FormatUint(device, 10) != identity.Device || strconv.FormatUint(inode, 10) != identity.Inode {
		return 0, 0, false
	}
	return uint32(device), inode, true
}

func parseDuckDBAgentFileIdentity(raw json.RawMessage) (*DuckDBAgentFileIdentity, bool) {
	fields, ok := changesObject(raw, "device|inode", "device", "inode")
	var identity DuckDBAgentFileIdentity
	if !ok || !stringField(fields, "device", &identity.Device) || !stringField(fields, "inode", &identity.Inode) {
		return nil, false
	}
	if _, _, valid := identity.Numbers(); !valid {
		return nil, false
	}
	return &identity, true
}
