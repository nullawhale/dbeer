package protocol

import (
	"encoding/json"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	DuckDBReadOnlyCapability           = "duckdbReadOnlyV1"
	DuckDBCatalogCapability            = "duckdbCatalogV1"
	DuckDBBrowseCapability             = "duckdbBrowseV1"
	DuckDBCreateCapability             = "duckdbCreateV1"
	DuckDBReviewedWriteCapability      = "duckdbReviewedWriteV1"
	DuckDBReviewedRowsCapability       = "duckdbReviewedRowsV1"
	DuckDBReviewedTypedRowsCapability  = "duckdbReviewedTypedRowsV1"
	DuckDBReviewedTableRowsCapability  = "duckdbReviewedTableRowsV1"
	DuckDBReviewedScalarRowsCapability = "duckdbReviewedScalarRowsV1"
	DuckDBReviewedForeignKeyCapability = "duckdbReviewedForeignKeyV1"
)

const DuckDBAgentFileIdentityCapability = "duckdbAgentFileIdentityV1"
const DuckDBExplainCapability = "duckdbExplainV1"
const DuckDBRawExplainFormatsCapability = "duckdbExplainRawFormatsV1"
const DuckDBAdditionalRawExplainFormatsCapability = "duckdbExplainAdditionalRawFormatsV1"
const DuckDBWorkingCopyExplainCapability = "duckdbWorkingCopyExplainV1"
const DuckDBWorkingCopyExplainCTECapability = "duckdbWorkingCopyExplainCTEV1"
const DuckDBWorkingCopyDMLCapability = "duckdbWorkingCopyDMLV2"
const DuckDBStructureCreateCapability = "duckdbStructureCreateV1"
const DuckDBColumnDefinitionsCapability = "duckdbColumnDefinitionsV1"
const DuckDBTypedStructureCreateCapability = "duckdbTypedStructureCreateV1"
const DuckDBAtomicCreateMigrationCapability = "duckdbAtomicCreateMigrationV1"
const DuckDBAtomicCreateGroupCapability = "duckdbAtomicCreateGroupV1"
const DuckDBAtomicCreateAppendCapability = "duckdbAtomicCreateAppendV1"
const DuckDBAtomicCreateAppendGroupCapability = "duckdbAtomicCreateAppendGroupV1"
const DuckDBAtomicMigrationAfterCapability = "duckdbAtomicMigrationAfterV1"
const DuckDBAtomicMigrationColumnsCapability = "duckdbAtomicMigrationColumnsV1"
const DuckDBAtomicCreateMigrationPurpose = "duckdbAtomicCreateMigration"
const DuckDBARTExpressionCapability = "duckdbARTExpressionV1"
const DuckDBARTIndexCreateCapability = "duckdbARTIndexCreateV1"
const DuckDBARTIndexPurpose = "duckdbARTIndex"
const DuckDBARTIndexDropCapability = "duckdbARTIndexDropV1"
const DuckDBARTIndexDropPurpose = "duckdbARTIndexDrop"
const DuckDBPayloadWidenCapability = "duckdbPayloadWidenV1"
const DuckDBPayloadWidenPurpose = "duckdbPayloadWiden"
const DuckDBColumnAppendCapability = "duckdbColumnAppendV1"
const DuckDBColumnAppendPurpose = "duckdbColumnAppend"
const DuckDBColumnRenameCapability = "duckdbColumnRenameV1"
const DuckDBColumnRenamePurpose = "duckdbColumnRename"
const DuckDBReconstructionCapability = "duckdbReconstructionV1"
const DuckDBReconstructionMetadataCapability = "duckdbReconstructionMetadataV1"
const DuckDBTableActionsCapability = "duckdbTableActionsV1"
const DuckDBTableActionsPurpose = "duckdbTableActions"
const DuckDBEnumCreateCapability = "duckdbEnumCreateV1"
const DuckDBEnumCreatePurpose = "duckdbEnumCreate"
const DuckDBSequenceCreateCapability = "duckdbSequenceCreateV1"
const DuckDBSequenceCreatePurpose = "duckdbSequenceCreate"
const DuckDBReconstructionPurpose = "duckdbReconstruction"
const DuckDBRunToFileCapability = "duckdbRunToFileV1"
const DuckDBParquetRunToFileCapability = "duckdbParquetRunToFileV1"
const DuckDBBrowseFiltersCapability = "duckdbBrowseFiltersV1"
const DuckDBBrowseSortCapability = "duckdbBrowseSortV1"
const DuckDBExactBrowseCapability = "duckdbExactBrowseV1"
const DuckDBBrowseCursorCapability = "duckdbBrowseCursorV1"
const DuckDBProfileRepresentationsCapability = "duckdbProfileRepresentationsV1"
const DuckDBFreshSampleCapability = "duckdbFreshSampleV1"
const DuckDBFreshSampleCatalogKind = "duckdbProfileSample"
const DuckDBFreshSampleMaxRows = 1000

type DuckDBProfileSampleRequest struct {
	SourceQueryID string `json:"sourceQueryId"`
	Column        string `json:"column"`
	RowLimit      int    `json:"rowLimit"`
}

func (sample DuckDBProfileSampleRequest) Valid() bool {
	return ValidID(sample.SourceQueryID) && !strings.ContainsRune(sample.SourceQueryID, 0) &&
		sample.Column != "" && len(sample.Column) <= 1024 && utf8.ValidString(sample.Column) && !strings.ContainsRune(sample.Column, 0) &&
		sample.RowLimit >= 1 && sample.RowLimit <= DuckDBFreshSampleMaxRows
}

func (c Command) ValidDuckDBProfileSample() bool {
	return c.Type == "catalog" && c.Catalog != nil && c.Catalog.Kind == DuckDBFreshSampleCatalogKind && c.Catalog.Valid() &&
		ValidID(c.SessionID) && ValidID(c.QueryID) && c.QueryID != c.Catalog.DuckDBProfileSample.SourceQueryID &&
		c.ResultValues == NativeResultValuesFormat && !c.Stream && c.SQL == "" && c.Parameters == nil && c.Export == nil
}

const DuckDBIncomingRelationsCapability = "duckdbIncomingRelationsV1"
const DuckDBJoinCompletionCapability = "duckdbJoinCompletionV1"
const DuckDBIncomingRelationsCatalogKind = "duckdbIncomingRelations"
const DuckDBExactIncomingCatalogKind = "duckdbExactIncomingRelations"
const DuckDBExactIncomingCapability = "duckdbExactIncomingRelationsV1"

func IsDuckDBIncomingCatalog(kind string) bool {
	return kind == DuckDBIncomingRelationsCatalogKind || kind == DuckDBExactIncomingCatalogKind
}

func (c Command) ValidDuckDBIncomingRelations() bool {
	return c.Type == "catalog" && c.Catalog != nil && IsDuckDBIncomingCatalog(c.Catalog.Kind) && c.Catalog.Valid() &&
		ValidID(c.SessionID) && ValidID(c.QueryID) && c.QueryID != c.Catalog.DuckDBIncomingSourceQueryID &&
		c.ResultValues == "" && !c.Stream && c.SQL == "" && c.Parameters == nil && c.Export == nil
}

func (c Command) ValidDuckDBCompletion() bool {
	return c.Type == "catalog" && c.Catalog != nil && c.Catalog.Kind == "completion" && c.Catalog.Valid() &&
		c.Catalog.Schema == "" && c.Catalog.Page == 0 && c.Catalog.Cursor == "" &&
		ValidID(c.SessionID) && ValidID(c.QueryID) && c.ResultValues == "" && c.SQL == "" && c.Parameters == nil && c.Export == nil
}

const DuckDBManagedStorageInfoCapability = "duckdbManagedStorageInfoV1"
const DuckDBStorageInfoCapability = "duckdbStorageInfoV1"
const DuckDBStorageInfoCatalogKind = "duckdbStorageInfo"
const DuckDBStorageInfoLimit = 200
const DuckDBStorageInfoPartialNotice = "Additional native storage segments were omitted."

func (c Command) ValidDuckDBStorageInfo() bool {
	return c.Type == "catalog" && c.Catalog != nil && c.Catalog.Kind == DuckDBStorageInfoCatalogKind && c.Catalog.Valid() &&
		ValidID(c.SessionID) && ValidID(c.QueryID) && c.ResultValues == "" && !c.Stream && c.SQL == "" && c.Parameters == nil && c.Export == nil
}

const DuckDBIndexCatalogCapability = "duckdbIndexCatalogV1"
const DuckDBBrowseFilterValueBytes = 1 << 20
const DuckDBSchemaComparisonCapability = "duckdbSchemaComparisonV1"
const DuckDBSchemaBundleCapability = "duckdbSchemaBundleV1"

func (request ExportRequest) ValidForDuckDBRunToFile() bool {
	return request.Format != "parquet" && request.Valid() &&
		(request.Format != "json" || request.NullMarker == nil) && request.validDuckDBNewExport()
}

func (request ExportRequest) ValidForDuckDBParquet() bool {
	return request.Format == "parquet" && request.NullMarker == nil && request.validDuckDBNewExport()
}

func (request ExportRequest) validDuckDBNewExport() bool {
	destination := request.Destination
	if !filepath.IsAbs(request.Path) || len(request.Path) > 4096 || strings.ContainsRune(request.Path, 0) ||
		!utf8.ValidString(request.Path) || filepath.Clean(request.Path) != request.Path ||
		filepath.Ext(request.Path) != "."+request.Format || filepath.Base(request.Path) == "."+request.Format ||
		destination == nil || !destination.Valid() || destination.Exists || destination.ParentIdentity == nil {
		return false
	}
	device, inode, ok := strings.Cut(*destination.ParentIdentity, ":")
	return ok && canonicalExportIdentityNumber(device, false) && canonicalExportIdentityNumber(inode, true)
}

func canonicalExportIdentityNumber(text string, nonzero bool) bool {
	value, err := strconv.ParseUint(text, 10, 64)
	return err == nil && (!nonzero || value != 0) && strconv.FormatUint(value, 10) == text
}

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
