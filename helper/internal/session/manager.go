// Package session multiplexes independent physical database sessions. Its
// routing loop never performs database I/O; each session has an exclusive owner.
package session

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"dbeer/helper/internal/adapter"
	"dbeer/helper/internal/catalogmetadata"
	"dbeer/helper/internal/credential"
	"dbeer/helper/internal/protocol"
	"dbeer/helper/internal/queryparams"
	"dbeer/helper/internal/tableedit"
)

const MaxSessions = 64
const ConnectTimeout = 5 * time.Second
const QueryTimeout = 30 * time.Second

type Manager struct {
	commands                chan protocol.Command
	responses               chan protocol.Response
	events                  chan event
	stop                    chan struct{}
	done                    chan struct{}
	once                    sync.Once
	workers                 sync.WaitGroup
	opener                  adapter.OpenFunc
	timeout                 time.Duration
	controlMu               sync.RWMutex
	owners                  map[string]*owner
	shutdownRequests        chan protocol.Command
	shutdownOnce            sync.Once
	pendingQueries          map[string]pendingQuery
	closedStructureSessions map[string]bool
	closedStructureOrder    []string
	quiescing               bool
}

type pendingQuery struct {
	sessionID string
	canceled  bool
}

type event struct {
	sessionID string
	response  protocol.Response
	closed    bool
}

func New(opener adapter.OpenFunc) *Manager { return newWithTimeout(opener, QueryTimeout) }

func newWithTimeout(opener adapter.OpenFunc, timeout time.Duration) *Manager {
	manager := &Manager{commands: make(chan protocol.Command, 256), responses: make(chan protocol.Response, 8), events: make(chan event, 8),
		stop: make(chan struct{}), done: make(chan struct{}), opener: opener, timeout: timeout, owners: make(map[string]*owner), shutdownRequests: make(chan protocol.Command, 1), pendingQueries: make(map[string]pendingQuery), closedStructureSessions: make(map[string]bool)}
	go manager.run()
	return manager
}

func (manager *Manager) Responses() <-chan protocol.Response { return manager.responses }
func (manager *Manager) Commands() chan<- protocol.Command   { return manager.commands }

func (manager *Manager) Submit(command protocol.Command) bool {
	select {
	case <-manager.done:
		return false
	default:
	}
	manager.markPending(command)
	select {
	case manager.commands <- command:
		return true
	case <-manager.done:
		return false
	}
}

func (manager *Manager) markPending(command protocol.Command) {
	if strings.HasPrefix(command.Type, "tuning.") || (command.Type == "monitor.snapshot" || command.Type == "monitor.schema") || command.Type == "execute" || command.Type == "command.execute" || command.Type == "explain.run" || command.Type == "catalog" || isCatalogMetadata(command.Type) || command.Type == "changes.preview" || command.Type == "changes.apply" || isStructure(command.Type) || isImport(command.Type) || isDuckDBFileBackup(command.Type) || protocol.IsDuckDBCheckpoint(command.Type) {
		manager.controlMu.Lock()
		manager.pendingQueries[command.QueryID] = pendingQuery{sessionID: command.SessionID}
		manager.controlMu.Unlock()
	}
}

func (manager *Manager) TrySubmit(command protocol.Command) bool {
	select {
	case <-manager.done:
		return false
	default:
	}
	manager.markPending(command)
	select {
	case <-manager.done:
		return false
	case manager.commands <- command:
		return true
	default:
		return false
	}
}

func (manager *Manager) forgetPending(command protocol.Command) {
	manager.controlMu.Lock()
	delete(manager.pendingQueries, command.QueryID)
	manager.controlMu.Unlock()
}

type duckDBStructureCreator interface {
	SupportsReviewedStructureCreate() bool
	SupportsReviewedARTIndexCreate() bool
	SupportsReviewedARTIndexDrop() bool
	SupportsReviewedPayloadWiden() bool
	SupportsReviewedColumnAppend() bool
	SupportsReviewedColumnRename() bool
	SupportsReviewedReconstruction() bool
	SupportsRetainedStructureStatus() bool
}

type duckDBAtomicCreateMigrationOwner interface {
	DuckDBAtomicCreateMigrationOwner() bool
	SupportsReviewedAtomicCreateMigration() bool
}

func duckDBAllowsAtomicCreateAppend(physical adapter.Session) bool {
	supported, ok := physical.(interface{ SupportsReviewedAtomicCreateAppend() bool })
	return ok && supported.SupportsReviewedAtomicCreateAppend()
}

func duckDBTableActionsOwner(physical adapter.Session) bool {
	owner, ok := physical.(interface{ SupportsReviewedTableActions() bool })
	return ok && owner.SupportsReviewedTableActions()
}

func duckDBEnumCreateOwner(physical adapter.Session) bool {
	owner, ok := physical.(interface{ SupportsReviewedEnumCreate() bool })
	return ok && owner.SupportsReviewedEnumCreate()
}

func duckDBSequenceCreateOwner(physical adapter.Session) bool {
	owner, ok := physical.(interface{ SupportsReviewedSequenceCreate() bool })
	return ok && owner.SupportsReviewedSequenceCreate()
}

func duckDBStructureCapability(physical adapter.Session) string {
	if duckDBEnumCreateOwner(physical) {
		return protocol.DuckDBEnumCreateCapability
	}
	if duckDBSequenceCreateOwner(physical) {
		return protocol.DuckDBSequenceCreateCapability
	}
	if duckDBTableActionsOwner(physical) {
		return protocol.DuckDBTableActionsCapability
	}
	if atomic, ok := physical.(duckDBAtomicCreateMigrationOwner); ok && atomic.SupportsReviewedAtomicCreateMigration() {
		return protocol.DuckDBAtomicCreateMigrationCapability
	}
	if structure, ok := physical.(duckDBStructureCreator); ok {
		if structure.SupportsReviewedStructureCreate() {
			return protocol.DuckDBStructureCreateCapability
		}
		if structure.SupportsReviewedARTIndexCreate() {
			return protocol.DuckDBARTIndexCreateCapability
		}
		if structure.SupportsReviewedARTIndexDrop() {
			return protocol.DuckDBARTIndexDropCapability
		}
		if structure.SupportsReviewedPayloadWiden() {
			return protocol.DuckDBPayloadWidenCapability
		}
		if structure.SupportsReviewedColumnAppend() {
			return protocol.DuckDBColumnAppendCapability
		}
		if structure.SupportsReviewedColumnRename() {
			return protocol.DuckDBColumnRenameCapability
		}
		if structure.SupportsReviewedReconstruction() {
			return protocol.DuckDBReconstructionCapability
		}
	}
	return ""
}

func duckDBAllowsCommand(physical adapter.Session, command protocol.Command) bool {
	if command.Type == "structure.migration.reconcile" && command.Structure != nil &&
		command.Structure.Migration != nil && command.Structure.Migration.DuckDBInspection != nil {
		inspection := command.Structure.Migration.DuckDBInspection
		if (inspection.DuckDBEnum != nil) != duckDBEnumCreateOwner(physical) ||
			(inspection.Sequence != nil) != duckDBSequenceCreateOwner(physical) ||
			inspection.IncludeViews && duckDBStructureCapability(physical) != protocol.DuckDBReconstructionCapability {
			return false
		}
	}
	if atomic, ok := physical.(duckDBAtomicCreateMigrationOwner); ok && atomic.DuckDBAtomicCreateMigrationOwner() {
		switch command.Type {
		case "operation.assess":
			return atomic.SupportsReviewedAtomicCreateMigration() && len(command.Operations) == 1 &&
				command.Operations[0].Type == "structure.migration.apply"
		case "structure.migration.status", "structure.migration.close":
			return command.Structure != nil && command.Structure.ValidDuckDBAtomicCreateMigration(command.Type)
		case "cancel", "disconnect":
			return true
		default:
			return atomic.SupportsReviewedAtomicCreateMigration() && command.Structure != nil &&
				(command.Structure.ValidDuckDBAtomicCreateMigration(command.Type) ||
					duckDBAllowsAtomicCreateAppend(physical) && command.Structure.ValidDuckDBAtomicCreateAppend(command.Type))
		}
	}
	if structure, ok := physical.(duckDBStructureCreator); ok && structure.SupportsRetainedStructureStatus() {
		switch command.Type {
		case "operation.assess":
			return len(command.Operations) == 1 && duckDBStructureCapability(physical) != "" &&
				(command.Operations[0].Type == "structure.apply" || command.Operations[0].Type == "structure.validate" && structure.SupportsReviewedReconstruction())
		case "structure.validate":
			return structure.SupportsReviewedReconstruction() && command.Structure != nil && command.Structure.ValidDuckDBReconstruction(command.Type)
		case "structure.load", "structure.preview", "structure.apply":
			return command.Structure != nil &&
				(structure.SupportsReviewedStructureCreate() && command.Structure.ValidDuckDBCreate(command.Type) ||
					(structure.SupportsReviewedARTIndexCreate() || structure.SupportsReviewedARTIndexDrop()) && command.Structure.ValidDuckDBARTIndex(command.Type) ||
					structure.SupportsReviewedPayloadWiden() && command.Structure.ValidDuckDBPayloadWiden(command.Type) ||
					structure.SupportsReviewedColumnAppend() && command.Structure.ValidDuckDBColumnAppend(command.Type) ||
					structure.SupportsReviewedColumnRename() && command.Structure.ValidDuckDBColumnRename(command.Type) ||
					structure.SupportsReviewedReconstruction() && command.Structure.ValidDuckDBReconstruction(command.Type) ||
					duckDBSequenceCreateOwner(physical) && command.Structure.ValidDuckDBSequenceCreate(command.Type) ||
					duckDBEnumCreateOwner(physical) && command.Structure.ValidDuckDBEnumCreate(command.Type) ||
					duckDBTableActionsOwner(physical) && command.Structure.ValidDuckDBTableActions(command.Type))
		case "structure.migration.reconcile":
			if command.Structure == nil || !command.Structure.ValidDuckDBAtomicCreateMigration(command.Type) || duckDBStructureCapability(physical) == "" {
				return false
			}
			n := len(command.Structure.Migration.DuckDBInspection.Tables)
			return n == 1 || n == 2 && duckDBTableActionsOwner(physical)
		case "structure.status", "structure.close":
			return command.Structure != nil && command.Structure.ValidDuckDBCreate(command.Type)
		case "cancel", "disconnect":
			return true
		default:
			return false
		}
	}
	switch command.Type {
	case "execute", "operation.assess", "cancel", "disconnect":
		return true
	case "monitor.snapshot":
		return duckDBLocalMonitor(physical) && command.ValidDuckDBLocalMonitor()
	case "monitor.schema":
		observer, ok := physical.(adapter.DuckDBSchemaObserver)
		return ok && observer.SupportsDuckDBSchemaWatch() && command.ValidDuckDBSchemaWatchPoll()
	case "catalog":
		if _, ok := physical.(adapter.DuckDBCatalogSession); !ok || command.Catalog == nil {
			return false
		}
		switch command.Catalog.Kind {
		case "completion":
			reader, ok := physical.(interface{ SupportsDuckDBCompletion() bool })
			return ok && reader.SupportsDuckDBCompletion() && command.ValidDuckDBCompletion()
		case protocol.DuckDBSearchPreviewKind:
			preview, ok := physical.(interface{ SupportsDuckDBSearchPreview() bool })
			return ok && preview.SupportsDuckDBSearchPreview() && command.ValidDuckDBSearchPreview()
		case protocol.DuckDBFreshSampleCatalogKind:
			sample, ok := physical.(interface{ SupportsDuckDBFreshSample() bool })
			return ok && sample.SupportsDuckDBFreshSample() && command.ValidDuckDBProfileSample()
		case protocol.DuckDBStorageInfoCatalogKind:
			storage, ok := physical.(interface{ SupportsDuckDBStorageInfo() bool })
			return ok && storage.SupportsDuckDBStorageInfo() && command.ValidDuckDBStorageInfo()
		case protocol.DuckDBIncomingRelationsCatalogKind, protocol.DuckDBExactIncomingCatalogKind:
			if command.Catalog.Kind == protocol.DuckDBExactIncomingCatalogKind {
				reader, ok := physical.(interface{ SupportsDuckDBExactBrowse() bool })
				if !ok || !reader.SupportsDuckDBExactBrowse() {
					return false
				}
			}
			incoming, ok := physical.(interface{ SupportsDuckDBIncomingRelations() bool })
			return ok && incoming.SupportsDuckDBIncomingRelations() && command.ValidDuckDBIncomingRelations()
		case protocol.DuckDBForeignKeyPickerCatalogKind:
			picker, ok := physical.(interface{ SupportsDuckDBReviewedForeignKey() bool })
			return ok && picker.SupportsDuckDBReviewedForeignKey() && command.ValidDuckDBForeignKeyPicker()
		default:
			return true
		}
	case "catalog.page", "catalog.batch", "catalog.close":
		reader, ok := physical.(adapter.DuckDBCatalogMetadataReader)
		if !ok || !reader.SupportsDuckDBCatalogMetadata() || !command.ValidDuckDBCatalogMetadataCommand() {
			return false
		}
		return !slices.ContainsFunc(command.CatalogMetadata.Selectors, protocol.DuckDBRelationMetadataSelector) ||
			duckDBRelationMetadataAvailable(physical)
	case "explain.run":
		_, ok := duckDBExplainSupport(physical)
		return ok && command.Explain != nil
	case "tuning.validate":
		trial, ok := physical.(duckDBTuningTrialOwner)
		return ok && trial.SupportsDuckDBTuningTrial() && command.TuningValidation != nil && command.TuningValidation.DuckDBTrial != nil && command.TuningValidation.Valid()
	case "tuning.inspect":
		tuning, ok := physical.(duckDBTuningInspector)
		return ok && tuning.SupportsDuckDBTuningInspect() && command.TuningInspect != nil && command.TuningInspect.Valid()
	case protocol.DuckDBCheckpointPreview, protocol.DuckDBCheckpointApply:
		return duckDBCheckpointAvailable(physical) && command.ValidDuckDBCheckpoint()
	case "duckdb.backup":
		_, ok := physical.(adapter.DuckDBBackupSession)
		return ok && command.DuckDBBackup != nil && command.DuckDBBackup.Valid()
	case "duckdb.logicalBackup":
		_, ok := physical.(adapter.DuckDBLogicalBackupSession)
		return ok && command.DuckDBLogicalBackup != nil && command.DuckDBLogicalBackup.ValidLogical()
	case "changes.preview", "changes.apply":
		changes, ok := physical.(adapter.DuckDBReviewedChangesSession)
		return ok && changes.SupportsReviewedChanges() && command.Changes != nil
	default:
		return false
	}
}

func duckDBTypedParametersSupported(physical adapter.Session) bool {
	session, ok := physical.(interface{ SupportsDuckDBTypedParameters() bool })
	return ok && session.SupportsDuckDBTypedParameters()
}

func duckDBScalarParametersSupported(physical adapter.Session) bool {
	session, ok := physical.(interface{ SupportsDuckDBScalarParameters() bool })
	return ok && session.SupportsDuckDBScalarParameters()
}

func duckDBParameterOwnerSupports(physical adapter.Session, command protocol.Command) bool {
	if !duckDBTypedParametersSupported(physical) {
		return false
	}
	if duckDBScalarParametersSupported(physical) {
		return true
	}
	requiresScalars := func(parameters []protocol.QueryParameter, explain *protocol.ExplainRequest) bool {
		return protocol.NeedsDuckDBScalarParameters(parameters) ||
			explain != nil && protocol.NeedsDuckDBScalarParameters(explain.Parameters)
	}
	if requiresScalars(command.Parameters, command.Explain) {
		return false
	}
	for _, operation := range command.Operations {
		if requiresScalars(operation.Parameters, operation.Explain) {
			return false
		}
	}
	return true
}

func hasDuckDBParameterIntent(command protocol.Command) bool {
	if command.Parameters != nil || command.Explain != nil && command.Explain.Parameters != nil {
		return true
	}
	for _, operation := range command.Operations {
		if operation.Parameters != nil || operation.Explain != nil && operation.Explain.Parameters != nil {
			return true
		}
	}
	return false
}

func duckDBRunToFileSupported(physical adapter.Session) bool {
	export, ok := physical.(interface{ SupportsDuckDBRunToFile() bool })
	_, streaming := physical.(adapter.StreamingSession)
	return ok && streaming && export.SupportsDuckDBRunToFile()
}

type duckDBParquetExporter interface {
	SupportsDuckDBParquetRunToFile() bool
	ExecuteToParquet(context.Context, protocol.Command, adapter.ResultSink) protocol.Response
}

func duckDBExportSupported(physical adapter.Session, request protocol.ExportRequest) bool {
	if !duckDBRunToFileSupported(physical) {
		return false
	}
	if request.Format == "parquet" {
		export, ok := physical.(duckDBParquetExporter)
		return ok && export.SupportsDuckDBParquetRunToFile() && request.ValidForDuckDBParquet()
	}
	return request.ValidForDuckDBRunToFile()
}

func duckDBExplainSupport(physical adapter.Session) (protocol.ExplainSupport, bool) {
	if witnessed, ok := physical.(interface{ AgentFileIdentityVerified() bool }); ok && witnessed.AgentFileIdentityVerified() {
		return protocol.ExplainSupport{}, false
	}
	if changes, ok := physical.(adapter.DuckDBReviewedChangesSession); ok && changes.SupportsReviewedChanges() {
		return protocol.ExplainSupport{}, false
	}
	explain, ok := physical.(adapter.ExplainSession)
	if !ok {
		return protocol.ExplainSupport{}, false
	}
	support := explain.ExplainSupport()
	return support, support.Engine == "duckdb" && support.Valid()
}

// Routing rejections happen before the adapter receives the submitted SQL.
// Keep them distinct from terminal failures of dispatched database commands.
func rejectedCommand(command protocol.Command, category, message string) protocol.Response {
	response := protocol.ErrorResponse(command, category, message)
	response.SQLNotExecuted = protocol.IsDuckDBCheckpoint(command.Type) || strings.HasPrefix(command.Type, "tuning.") || command.Type == "execute" || command.Type == "command.execute" || command.Type == "explain.run" || command.Type == "structure.apply" || command.Type == "structure.physical.apply" || command.Type == "structure.migration.apply" || command.Type == "structure.validate" || isImport(command.Type) ||
		command.Catalog != nil && (command.Catalog.Kind == protocol.DuckDBFreshSampleCatalogKind || command.Catalog.Kind == protocol.DuckDBStorageInfoCatalogKind)
	return response
}

// Close is an out-of-band abort used by EOF or transport failure. It also
// unblocks full response queues, then waits until all physical sessions close.
func (manager *Manager) Close() {
	manager.once.Do(func() { close(manager.stop) })
	<-manager.done
}

func (manager *Manager) run() {
	defer close(manager.done)
	defer close(manager.responses)
	defer manager.workers.Wait()
	owners := manager.owners
	var shutdown *protocol.Command
	beginShutdown := func(command protocol.Command) {
		shutdown = &command
		manager.controlMu.RLock()
		defer manager.controlMu.RUnlock()
		for _, owner := range owners {
			owner.requestStop(nil)
		}
	}
	emit := func(response protocol.Response) bool {
		for {
			select {
			case manager.responses <- response:
				return true
			case <-manager.stop:
				return false
			case command := <-manager.shutdownRequests:
				beginShutdown(command)
			}
		}
	}
	for {
		if shutdown != nil && len(owners) == 0 {
			emit(protocol.Response{Type: "shutdown.ack", RequestID: shutdown.RequestID})
			return
		}
		commands := manager.commands
		if shutdown != nil {
			commands = nil
		}
		select {
		case <-manager.stop:
			return
		case command := <-manager.shutdownRequests:
			beginShutdown(command)
		case result := <-manager.events:
			if result.closed {
				manager.controlMu.Lock()
				if closedOwner := owners[result.sessionID]; closedOwner != nil && closedOwner.structureOnly {
					manager.closedStructureSessions[result.sessionID] = true
					manager.closedStructureOrder = append(manager.closedStructureOrder, result.sessionID)
					if len(manager.closedStructureOrder) > 256 {
						old := manager.closedStructureOrder[0]
						manager.closedStructureOrder = manager.closedStructureOrder[1:]
						delete(manager.closedStructureSessions, old)
					}
				}
				delete(owners, result.sessionID)
				manager.controlMu.Unlock()
			} else if !emit(result.response) {
				return
			}
		case command := <-commands:
			if command.Type == "formatInserts" {
				if !emit(formatInserts(command)) {
					return
				}
				continue
			}
			if command.Type == "shutdown" {
				beginShutdown(command)
				continue
			}
			if command.Type == "connect" {
				manager.controlMu.RLock()
				quiescing := manager.quiescing
				manager.controlMu.RUnlock()
				if quiescing {
					if !emit(protocol.ErrorResponse(command, "cancelled", "Connection attempt was cancelled.")) {
						return
					}
					continue
				}
				if command.Connection == nil {
					if !emit(protocol.ErrorResponse(command, "protocol", "Connection settings are required.")) {
						return
					}
					continue
				}
				if command.Connection.DatabaseEngine() == "duckdb" && !command.Connection.Valid() {
					if !emit(protocol.ErrorResponse(command, "validation", "DuckDB requires an ordinary local file connection.")) {
						return
					}
					continue
				}
				if command.Connection.SessionPurpose == "monitor" && command.Connection.DatabaseEngine() != "postgresql" && command.Connection.DatabaseEngine() != "mysql" && command.Connection.DatabaseEngine() != "mariadb" {
					if !emit(protocol.ErrorResponse(command, "capability", "Session monitoring is available only for PostgreSQL and MySQL.")) {
						return
					}
					continue
				}
				if len(owners) >= MaxSessions {
					if !emit(protocol.ErrorResponse(command, "busy", "The maximum number of sessions is already open.")) {
						return
					}
					continue
				}
				var randomID [16]byte
				if _, err := rand.Read(randomID[:]); err != nil {
					if !emit(protocol.ErrorResponse(command, "connection", "Cannot create a session identifier.")) {
						return
					}
					continue
				}
				id := hex.EncodeToString(randomID[:])
				owner := &owner{id: id, structureOnly: command.Connection.SessionPurpose == "structure" || command.Connection.SessionPurpose == protocol.DuckDBARTIndexPurpose || command.Connection.SessionPurpose == protocol.DuckDBARTIndexDropPurpose || command.Connection.SessionPurpose == protocol.DuckDBPayloadWidenPurpose || command.Connection.SessionPurpose == protocol.DuckDBAtomicCreateMigrationPurpose || command.Connection.SessionPurpose == protocol.DuckDBColumnAppendPurpose || command.Connection.SessionPurpose == protocol.DuckDBColumnRenamePurpose || command.Connection.SessionPurpose == protocol.DuckDBReconstructionPurpose || command.Connection.SessionPurpose == protocol.DuckDBTableActionsPurpose || command.Connection.SessionPurpose == protocol.DuckDBSequenceCreatePurpose || command.Connection.SessionPurpose == protocol.DuckDBEnumCreatePurpose, importOnly: command.Connection.SessionPurpose == "import", monitorOnly: command.Connection.SessionPurpose == "monitor" || command.Connection.SessionPurpose == protocol.DuckDBSchemaWatchPurpose, manager: manager, commands: make(chan protocol.Command, 1), shutdown: make(chan struct{})}
				if id := command.Connection.DuckDBLinkOwner; id != "" {
					source := owners[id]
					if !command.Connection.Valid() || source.duckDBLinkOrigin(command.Connection.DuckDB.Path) == nil {
						if !emit(protocol.ErrorResponse(command, "capability", "The connected read-only DuckDB link target is unavailable.")) {
							return
						}
						continue
					}
					owner.linkSource = source
				}
				if command.Connection.SessionPurpose == protocol.DuckDBSchemaWatchPurpose {
					source := owners[command.Connection.DuckDBSchemaWatchSource]
					identity := source.schemaWatchSourceIdentity(command.Connection.DuckDB.Path)
					if identity == "" {
						if !emit(protocol.ErrorResponse(command, "capability", "The original DuckDB observation source is unavailable.")) {
							return
						}
						continue
					}
					owner.schemaWatchSource = source
					command.Connection.DuckDBSchemaWatchIdentity = identity
				}
				manager.controlMu.Lock()
				owners[id] = owner
				manager.controlMu.Unlock()
				manager.workers.Go(func() { owner.run(command) })
				continue
			}
			owner := owners[command.SessionID]
			if owner == nil {
				manager.forgetPending(command)
				if !emit(rejectedCommand(command, "connection", "Session identifier is not active.")) {
					return
				}
				continue
			}
			if category := owner.route(command); category != "" {
				manager.forgetPending(command)
				response := rejectedCommand(command, category, "Session is closing or its command queue is full.")
				response.Connected = category == "busy"
				if !emit(response) {
					return
				}
			}
		}
	}
}

type operation struct {
	session  adapter.Session
	response protocol.Response
	txStatus string
	err      error
}

type owner struct {
	mariaDBStorageConversionSource *tableedit.PhysicalObject

	mariaDBFiniteRangeSource            *tableedit.PhysicalObject
	mariaDBFiniteRangeRemoveSource      *tableedit.PhysicalObject
	mariaDBRangeTruncateSource          *tableedit.PhysicalObject
	mariaDBRangeExchangeSource          *tableedit.PhysicalObject
	mariaDBRangeInteriorDropSource      *tableedit.PhysicalObject
	mariaDBHashCreateSource             *tableedit.PhysicalObject
	mariaDBHashResizeSource             *tableedit.PhysicalObject
	mariaDBKeyCreateSource              *tableedit.PhysicalObject
	mariaDBKeyResizeSource              *tableedit.PhysicalObject
	mariaDBListSource                   *tableedit.PhysicalObject
	mariaDBNativeStorageAppendLoaded    bool
	mariaDBTimestampHistoryAppendLoaded bool
	mariaDBMixedRebuildLoaded           bool
	mariaDBVarcharWidenLoaded           bool
	mariaDBVarcharNarrowingLoaded       bool
	mariaDBDecimalNarrowingLoaded       bool
	mariaDBCharsetLoaded                bool
	mariaDBIntegerNarrowingLoaded       bool
	mariaDBAutoIncrementEnableLoaded    bool

	metadata            catalogmetadata.Store
	structure           tableedit.Store
	migration           tableedit.MigrationStore
	physicalDDL         tableedit.PhysicalStore
	structureOnly       bool
	importOnly          bool
	monitorOnly         bool
	linkSource          *owner
	linkPath            string
	linkOpener          adapter.OpenFunc
	schemaWatchSource   *owner
	schemaWatchPath     string
	schemaWatchIdentity string
	id                  string
	manager             *Manager
	commands            chan protocol.Command
	shutdown            chan struct{}
	routeMu             sync.Mutex
	closing             bool
	controlMu           sync.Mutex
	activeQuery         string
	activeCancel        context.CancelFunc
	credit              *creditState
	stopOnce            sync.Once
	externalDisconnect  *protocol.Command
	stopRequested       bool
	closedPhysical      bool
	authMu              sync.Mutex
	grant               *operationGrant
	approvedExplainSQL  string
}

// Control is deliberately separate from ordinary routing and result queues.
// The input reader validates handshake/IDs before calling it. Its effects never
// wait for stdout or for an outstanding stream credit.
func (manager *Manager) Control(command protocol.Command) *protocol.Response {
	if command.Type == "cancel" || command.Type == "disconnect" {
		manager.controlMu.RLock()
		owner := manager.owners[command.SessionID]
		manager.controlMu.RUnlock()
		if owner != nil {
			owner.invalidateGrant()
		}
	}
	if command.Type == "shutdown" {
		manager.shutdownOnce.Do(func() {
			manager.controlMu.Lock()
			manager.quiescing = true
			for _, owner := range manager.owners {
				owner.requestStop(nil)
			}
			manager.controlMu.Unlock()
		})
		return nil
	}
	if command.Type == "cancel" {
		manager.controlMu.Lock()
		pending, ok := manager.pendingQueries[command.QueryID]
		if ok && pending.sessionID == command.SessionID {
			pending.canceled = true
			manager.pendingQueries[command.QueryID] = pending
			manager.controlMu.Unlock()
			response := protocol.Response{Type: "cancel.ack", RequestID: command.RequestID, SessionID: command.SessionID, QueryID: command.QueryID, Status: "accepted"}
			return &response
		}
		manager.controlMu.Unlock()
	}
	manager.controlMu.RLock()
	owner := manager.owners[command.SessionID]
	knownStructureClosed := manager.closedStructureSessions[command.SessionID]
	manager.controlMu.RUnlock()
	if owner == nil {
		if command.Type == "disconnect" && knownStructureClosed {
			response := protocol.Response{Type: "disconnect.ack", RequestID: command.RequestID, SessionID: command.SessionID}
			return &response
		}
		if command.Type == "stream.ack" {
			return nil
		}
		response := protocol.ErrorResponse(command, "connection", "Session identifier is not active.")
		return &response
	}
	if command.Type == "disconnect" {
		if owner.requestStop(&command) {
			return nil
		}
		owner.controlMu.Lock()
		closed := owner.structureOnly && owner.closedPhysical
		owner.controlMu.Unlock()
		if closed {
			response := protocol.Response{Type: "disconnect.ack", RequestID: command.RequestID, SessionID: command.SessionID}
			return &response
		}
		response := protocol.ErrorResponse(command, "connection", "Session is closing.")
		return &response
	}
	owner.controlMu.Lock()
	defer owner.controlMu.Unlock()
	if command.Type == "stream.ack" {
		if owner.credit == nil || owner.activeQuery != command.QueryID {
			return nil
		}
		if owner.credit.ack(command.Sequence) {
			return nil
		}
		response := protocol.ErrorResponse(command, "protocol", "Unexpected stream credit.")
		return &response
	}
	status := "alreadyFinished"
	if owner.activeQuery == command.QueryID && owner.activeCancel != nil {
		owner.activeCancel()
		status = "accepted"
	}
	response := protocol.Response{Type: "cancel.ack", RequestID: command.RequestID, SessionID: command.SessionID, QueryID: command.QueryID, Status: status}
	return &response
}

func (owner *owner) requestStop(disconnect *protocol.Command) bool {
	owner.controlMu.Lock()
	if disconnect != nil && owner.structureOnly && owner.closedPhysical {
		owner.controlMu.Unlock()
		return false
	}
	if disconnect != nil && owner.stopRequested {
		owner.controlMu.Unlock()
		return false
	}
	owner.stopRequested = true
	if disconnect != nil && owner.externalDisconnect == nil {
		copy := *disconnect
		owner.externalDisconnect = &copy
	}
	if owner.activeCancel != nil {
		owner.activeCancel()
	}
	owner.controlMu.Unlock()
	owner.stopOnce.Do(func() { close(owner.shutdown) })
	return true
}

func (owner *owner) route(command protocol.Command) string {
	owner.routeMu.Lock()
	defer owner.routeMu.Unlock()
	if owner.closing {
		return "connection"
	}
	select {
	case owner.commands <- command:
		return ""
	default:
		return "busy"
	}
}

func (owner *owner) closeRouting() []protocol.Response {
	owner.routeMu.Lock()
	defer owner.routeMu.Unlock()
	owner.closing = true
	var rejected []protocol.Response
	for {
		select {
		case command := <-owner.commands:
			owner.manager.forgetPending(command)
			rejected = append(rejected, rejectedCommand(command, "connection", "Session is closing."))
		default:
			return rejected
		}
	}
}

func (owner *owner) run(connectCommand protocol.Command) {
	defer owner.metadata.Close()
	var physical adapter.Session
	defer func() {
		if physical != nil {
			physical.Close()
		}
		select {
		case owner.manager.events <- event{sessionID: owner.id, closed: true}:
		case <-owner.manager.stop:
		}
	}()
	connection := *connectCommand.Connection
	engine := connection.DatabaseEngine()
	managedDuckDBOwner := engine == "duckdb" && connection.DuckDB != nil && connection.DuckDB.ReviewedWrites
	duckDBSchemaWatchOwner := engine == "duckdb" && connection.SessionPurpose == protocol.DuckDBSchemaWatchPurpose
	duckDBValueSearchOwner := engine == "duckdb" && connection.SessionPurpose == protocol.DuckDBValueSearchPurpose
	ordinaryDuckDBOwner := engine == "duckdb" && !managedDuckDBOwner && connection.SessionPurpose == "" && connection.DuckDBFileIdentity == nil
	policy := protocol.ExecutionPolicy{Environment: "unspecified"}
	if connection.Policy != nil {
		policy = *connection.Policy
	}
	if owner.monitorOnly || engine == "duckdb" && !managedDuckDBOwner {
		policy.ReadOnly = true
		connection.Policy = &policy
	}
	pending := connectCommand
	result := make(chan operation, 1)
	connectTimeout := ConnectTimeout
	if connection.SSH != nil {
		connectTimeout = 30 * time.Second
	}
	if connection.PasswordCommand != nil {
		connectTimeout += credential.Timeout
	}
	ctx, cancel := context.WithTimeout(context.Background(), connectTimeout)
	defer func() { cancel() }()
	go func() {
		open := owner.manager.opener
		if connection.DuckDBLinkOwner != "" {
			open = owner.linkSource.duckDBLinkOrigin(connection.DuckDB.Path)
			if open == nil {
				result <- operation{err: &adapter.ConnectionError{Category: "conflict", Message: "The original DuckDB link target disconnected."}}
				return
			}
		}
		physical, err := open(ctx, connection)
		if physical == nil && err == nil {
			err = errors.New("adapter returned no session")
		}
		tx := ""
		if physical != nil && err == nil {
			if managedDuckDBOwner {
				changes, ok := physical.(adapter.DuckDBReviewedChangesSession)
				if !ok || !changes.SupportsReviewedChanges() {
					err = &adapter.ConnectionError{Category: "capability", Message: "Native DuckDB reviewed writes are unavailable."}
				}
				if owner.structureOnly {
					want := protocol.DuckDBStructureCreateCapability
					switch connection.SessionPurpose {
					case protocol.DuckDBARTIndexPurpose:
						want = protocol.DuckDBARTIndexCreateCapability
					case protocol.DuckDBARTIndexDropPurpose:
						want = protocol.DuckDBARTIndexDropCapability
					case protocol.DuckDBPayloadWidenPurpose:
						want = protocol.DuckDBPayloadWidenCapability
					case protocol.DuckDBAtomicCreateMigrationPurpose:
						want = protocol.DuckDBAtomicCreateMigrationCapability
					case protocol.DuckDBColumnAppendPurpose:
						want = protocol.DuckDBColumnAppendCapability
					case protocol.DuckDBColumnRenamePurpose:
						want = protocol.DuckDBColumnRenameCapability
					case protocol.DuckDBEnumCreatePurpose:
						want = protocol.DuckDBEnumCreateCapability
					case protocol.DuckDBSequenceCreatePurpose:
						want = protocol.DuckDBSequenceCreateCapability
					case protocol.DuckDBTableActionsPurpose:
						want = protocol.DuckDBTableActionsCapability
					case protocol.DuckDBReconstructionPurpose:
						want = protocol.DuckDBReconstructionCapability
					}
					if duckDBStructureCapability(physical) != want {
						err = &adapter.ConnectionError{Category: "capability", Message: "The dedicated native DuckDB structure operation is unavailable."}
					}
				}
			}
			if duckDBSchemaWatchOwner {
				observer, ok := physical.(adapter.DuckDBSchemaObserver)
				if !ok || !observer.SupportsDuckDBSchemaWatch() {
					err = &adapter.ConnectionError{Category: "capability", Message: "The dedicated DuckDB observer is unavailable."}
				}
			} else if owner.monitorOnly {
				if _, ok := physical.(adapter.SessionMonitor); !ok {
					err = &adapter.ConnectionError{Category: "capability", Message: "Session monitoring is unavailable for this adapter."}
				}
			}
			if err == nil && policy.ReadOnly && engine != "cassandra" && engine != "mongodb" {
				readOnly, ok := physical.(adapter.ReadOnlySession)
				if !ok {
					err = errors.New("adapter has no readonly mode")
				} else {
					err = readOnly.SetReadOnly(ctx, true)
				}
			}
			tx = physical.TransactionStatus()
		}
		result <- operation{session: physical, txStatus: tx, err: err}
	}()
	var active <-chan operation = result
	var disconnect *protocol.Command
	var beginExecution chan struct{}
	outgoing := make([]protocol.Response, 0, 4)
	txStatus := ""
	stopping, aborting, closed, routingClosed := false, false, false, false
	stop, shutdown := owner.manager.stop, owner.shutdown
	var transportDone <-chan struct{}
	transportFailed := false
	for {
		if stopping && !routingClosed {
			if engine == "duckdb" {
				owner.controlMu.Lock()
				owner.linkOpener = nil
				owner.schemaWatchIdentity = ""
				owner.controlMu.Unlock()
			}
			outgoing = append(outgoing, owner.closeRouting()...)
			routingClosed = true
		}
		if stopping && active == nil && !closed {
			if physical != nil {
				physical.Close()
				physical = nil
			}
			if owner.structureOnly {
				owner.controlMu.Lock()
				owner.closedPhysical = true
				if disconnect == nil && owner.externalDisconnect != nil {
					copy := *owner.externalDisconnect
					disconnect = &copy
				}
				owner.controlMu.Unlock()
			}
			closed = true
			if disconnect != nil {
				outgoing = append(outgoing, protocol.Response{Type: "disconnect.ack", RequestID: disconnect.RequestID, SessionID: owner.id})
			}
		}
		if aborting && active == nil {
			return
		}
		if closed && len(outgoing) == 0 {
			return
		}
		commands := owner.commands
		if stopping || len(outgoing) >= 2 {
			commands = nil
		}
		var send chan<- event
		var next event
		if len(outgoing) != 0 && !aborting {
			send = owner.manager.events
			next = event{sessionID: owner.id, response: outgoing[0]}
		}
		select {
		case <-transportDone:
			transportDone = nil
			transportFailed = true
			owner.invalidateGrant()
			stopping = true
			cancel()
		case <-stop:
			stop = nil
			stopping, aborting = true, true
			cancel()
			outgoing = nil
		case <-shutdown:
			shutdown = nil
			stopping = true
			owner.controlMu.Lock()
			disconnect = owner.externalDisconnect
			owner.controlMu.Unlock()
			cancel()
		case send <- next:
			if next.response.Type == "query.started" && beginExecution != nil {
				close(beginExecution)
				beginExecution = nil
			}
			outgoing[0] = protocol.Response{}
			outgoing = outgoing[1:]
		case completed := <-active:
			active = nil
			cancel()
			owner.controlMu.Lock()
			owner.activeQuery, owner.activeCancel, owner.credit = "", nil, nil
			owner.controlMu.Unlock()
			if pending.Type == "connect" {
				// SSH authentication is complete. Keep runtime control settings
				// without retaining the one-use authentication material in routing.
				if pending.Connection != nil && pending.Connection.SSH != nil {
					pending.Connection.SSH.Password, pending.Connection.SSH.Passphrase = "", ""
				}
				physical, txStatus = completed.session, completed.txStatus
				if owner.linkSource != nil {
					if owner.linkSource.duckDBLinkOrigin(connection.DuckDB.Path) == nil {
						completed.err = &adapter.ConnectionError{Category: "conflict", Message: "The original DuckDB link target disconnected."}
					}
					owner.linkSource = nil
				}
				if monitored, ok := physical.(interface{ TransportDone() <-chan struct{} }); ok {
					transportDone = monitored.TransportDone()
					select {
					case <-transportDone:
						transportDone = nil
						transportFailed = true
						if completed.err == nil {
							completed.err = &adapter.ConnectionError{Category: "ssh", Message: "The SSH tunnel disconnected."}
						}
					default:
					}
				}
				if completed.err != nil {
					outgoing = append(outgoing, connectError(pending, completed.err))
					stopping = true
				} else if stopping {
					outgoing = append(outgoing, protocol.ErrorResponse(pending, "cancelled", "Connection attempt was cancelled."))
				} else {
					response := protocol.Response{Type: "connect.result", RequestID: pending.RequestID, SessionID: owner.id, Engine: engine, Capabilities: adapter.Capabilities(engine), TransactionStatus: txStatus}
					if engine == "duckdb" {
						if owner.structureOnly {
							capability := duckDBStructureCapability(physical)
							response.Capabilities = []string{"cancel", "executionPolicy", "operationAssessment", tableedit.Capability,
								protocol.DuckDBReviewedWriteCapability, capability}
							if capability == protocol.DuckDBStructureCreateCapability || capability == protocol.DuckDBAtomicCreateMigrationCapability {
								response.Capabilities = append(response.Capabilities, protocol.DuckDBTypedStructureCreateCapability)
							}
							if capability == protocol.DuckDBAtomicCreateMigrationCapability {
								response.Capabilities = append(response.Capabilities, protocol.DuckDBAtomicCreateGroupCapability)
								if duckDBAllowsAtomicCreateAppend(physical) {
									response.Capabilities = append(response.Capabilities, protocol.DuckDBAtomicCreateAppendCapability)
								}
							}
							outgoing = append(outgoing, response)
							continue
						}
						if duckDBSchemaWatchOwner {
							if owner.schemaWatchSource.schemaWatchSourceIdentity(connection.DuckDB.Path) != connection.DuckDBSchemaWatchIdentity {
								outgoing = append(outgoing, protocol.ErrorResponse(pending, "conflict", "The original DuckDB observation source changed."))
								stopping = true
								continue
							}
							response.Capabilities = []string{"cancel", protocol.SchemaObservationCapability, protocol.DuckDBSchemaWatchCapability}
							outgoing = append(outgoing, response)
							continue
						}
						if duckDBValueSearchOwner {
							search, ok := physical.(interface{ SupportsDuckDBValueSearch() bool })
							if !ok || !search.SupportsDuckDBValueSearch() || !policy.ReadOnly || txStatus != "idle" {
								outgoing = append(outgoing, protocol.ErrorResponse(pending, "capability", "This helper cannot open a dedicated DuckDB search owner."))
								stopping = true
								continue
							}
							response.Capabilities = []string{"catalog", "cancel", "serverReadOnly", protocol.NativeResultValuesCapability,
								protocol.DuckDBReadOnlyCapability, protocol.DuckDBCatalogCapability, protocol.DuckDBBrowseCapability,
								protocol.BrowseFilterTreeCapability, protocol.DuckDBBrowseFiltersCapability, protocol.DuckDBValueSearchCapability}
							if paired, ok := physical.(interface{ SupportsDuckDBSearchMatchOpen() bool }); ok &&
								connection.DuckDBSearchMatches && paired.SupportsDuckDBSearchMatchOpen() {
								response.Capabilities = append(response.Capabilities, protocol.DuckDBSearchMatchOpenCapability)
								if connection.DuckDBSearchScalarMatches {
									response.Capabilities = append(response.Capabilities, protocol.DuckDBSearchScalarMatchesCapability)
									if ext, ok := physical.(interface{ SupportsDuckDBSearchPredicates() bool }); ok && connection.DuckDBSearchPredicates && ext.SupportsDuckDBSearchPredicates() {
										response.Capabilities = append(response.Capabilities, protocol.DuckDBSearchPredicatesCapability)
										if relations, ok := physical.(interface{ SupportsDuckDBSearchRelations() bool }); ok && connection.DuckDBSearchRelations && relations.SupportsDuckDBSearchRelations() {
											response.Capabilities = append(response.Capabilities, protocol.DuckDBSearchRelationsCapability)
											if p, ok := physical.(interface{ SupportsDuckDBSearchPreview() bool }); ok && connection.DuckDBSearchPreview && p.SupportsDuckDBSearchPreview() {
												response.Capabilities = append(response.Capabilities, protocol.DuckDBSearchPreviewCapability)
											}
										}
									}
								}
							}
							outgoing = append(outgoing, response)
							continue
						}
						if managedDuckDBOwner {
							if origin, ok := physical.(interface{ DuckDBManagedSchemaWatchIdentity() string }); ok {
								identity := origin.DuckDBManagedSchemaWatchIdentity()
								owner.controlMu.Lock()
								owner.schemaWatchPath, owner.schemaWatchIdentity = connection.DuckDB.Path, identity
								owner.controlMu.Unlock()
							}
							response.Capabilities = slices.DeleteFunc(response.Capabilities, func(capability string) bool {
								return capability == protocol.DuckDBReadOnlyCapability || capability == "serverReadOnly"
							})
							response.Capabilities = append(response.Capabilities, protocol.DuckDBReviewedWriteCapability, protocol.DuckDBReviewedRowsCapability, "gridEditing")
							if typedRows, ok := physical.(interface{ SupportsDuckDBReviewedTypedRows() bool }); ok && typedRows.SupportsDuckDBReviewedTypedRows() {
								response.Capabilities = append(response.Capabilities, protocol.DuckDBReviewedTypedRowsCapability, protocol.DuckDBReviewedScalarRowsCapability, protocol.DuckDBReviewedTableRowsCapability, protocol.DuckDBForeignKeyLabelsCapability)
							}
							if foreignKey, ok := physical.(interface{ SupportsDuckDBReviewedForeignKey() bool }); ok &&
								foreignKey.SupportsDuckDBReviewedForeignKey() {
								response.Capabilities = append(response.Capabilities, protocol.DuckDBReviewedForeignKeyCapability)
							}
							if _, ok := physical.(duckDBStructureCreator); ok {
								response.Capabilities = append(response.Capabilities, protocol.DuckDBStructureCreateCapability, protocol.DuckDBTypedStructureCreateCapability, protocol.DuckDBColumnDefinitionsCapability, protocol.DuckDBARTIndexCreateCapability, protocol.DuckDBARTIndexDropCapability, protocol.DuckDBARTExpressionCapability, protocol.DuckDBPayloadWidenCapability, protocol.DuckDBColumnAppendCapability, protocol.DuckDBColumnRenameCapability)
							}
							if rebuild, ok := physical.(interface{ SupportsDuckDBReconstruction() bool }); ok && rebuild.SupportsDuckDBReconstruction() {
								response.Capabilities = append(response.Capabilities, protocol.DuckDBReconstructionCapability, protocol.DuckDBReconstructionMetadataCapability, protocol.DuckDBReconstructionChecksCapability, protocol.DuckDBReconstructionViewsCapability, protocol.DuckDBTableActionsCapability, protocol.DuckDBSequenceCreateCapability, protocol.DuckDBEnumCreateCapability)
							}
							if _, ok := physical.(duckDBAtomicCreateMigrationOwner); ok {
								// Advertise optional migration extensions on the profile. Older
								// clients expect exact capabilities on the dedicated connection.
								response.Capabilities = append(response.Capabilities, protocol.DuckDBAtomicCreateMigrationCapability,
									protocol.DuckDBAtomicCreateGroupCapability, protocol.DuckDBAtomicMigrationAfterCapability)
							}
							if mixed, ok := physical.(interface{ SupportsDuckDBAtomicCreateAppend() bool }); ok && mixed.SupportsDuckDBAtomicCreateAppend() {
								response.Capabilities = append(response.Capabilities, protocol.DuckDBAtomicCreateAppendCapability,
									protocol.DuckDBAtomicCreateAppendGroupCapability, protocol.DuckDBAtomicMigrationColumnsCapability)
							}
						}
						if origin, ok := physical.(interface{ DuckDBLinkOpener() adapter.OpenFunc }); ok && ordinaryDuckDBOwner && policy.ReadOnly && txStatus == "idle" {
							if open := origin.DuckDBLinkOpener(); open != nil {
								owner.controlMu.Lock()
								owner.linkPath, owner.linkOpener = connection.DuckDB.Path, open
								owner.controlMu.Unlock()
								response.Capabilities = append(response.Capabilities, protocol.DuckDBLogicalLinkCapability)
							}
						}
						if (ordinaryDuckDBOwner || managedDuckDBOwner && connection.SessionPurpose == "") && txStatus == "idle" && duckDBLocalMonitor(physical) {
							response.Capabilities = append(response.Capabilities, protocol.DuckDBLocalMonitorCapability)
						}
						if managedDuckDBOwner && connection.SessionPurpose == "" && !policy.ReadOnly && txStatus == "idle" && duckDBCheckpointAvailable(physical) {
							response.Capabilities = append(response.Capabilities, protocol.DuckDBCheckpointCapability)
							if storage, ok := physical.(interface{ SupportsDuckDBStorageInfo() bool }); ok && storage.SupportsDuckDBStorageInfo() {
								response.Capabilities = append(response.Capabilities, protocol.DuckDBManagedStorageInfoCapability)
							}
						}
						if _, ok := physical.(adapter.DuckDBBackupSession); ok && ordinaryDuckDBOwner {
							response.Capabilities = append(response.Capabilities, protocol.DuckDBPhysicalBackupCapability)
						}
						if _, ok := physical.(adapter.DuckDBLogicalBackupSession); ok && ordinaryDuckDBOwner {
							response.Capabilities = append(response.Capabilities, protocol.DuckDBLogicalBackupCapability)
						}
						if witnessed, ok := physical.(interface{ AgentFileIdentityVerified() bool }); ok &&
							pending.Connection != nil && pending.Connection.DuckDBFileIdentity != nil && witnessed.AgentFileIdentityVerified() {
							response.Capabilities = append(response.Capabilities, protocol.DuckDBAgentFileIdentityCapability)
						}
						if _, ok := physical.(adapter.DuckDBCatalogSession); ok {
							response.Capabilities = append(response.Capabilities, "catalog", protocol.DuckDBCatalogCapability, protocol.DuckDBBrowseCapability)
							if sample, ok := physical.(interface{ SupportsDuckDBFreshSample() bool }); ok &&
								sample.SupportsDuckDBFreshSample() && txStatus == "idle" {
								response.Capabilities = append(response.Capabilities, protocol.DuckDBFreshSampleCapability)
							}
							if storage, ok := physical.(interface{ SupportsDuckDBStorageInfo() bool }); ok &&
								ordinaryDuckDBOwner && policy.ReadOnly && txStatus == "idle" && storage.SupportsDuckDBStorageInfo() {
								response.Capabilities = append(response.Capabilities, protocol.DuckDBStorageInfoCapability)
							}
							if reader, ok := physical.(interface{ SupportsDuckDBCompletion() bool }); ok &&
								ordinaryDuckDBOwner && policy.ReadOnly && txStatus == "idle" && reader.SupportsDuckDBCompletion() {
								response.Capabilities = append(response.Capabilities, protocol.DuckDBJoinCompletionCapability)
							}
							if incoming, ok := physical.(interface{ SupportsDuckDBIncomingRelations() bool }); ok &&
								ordinaryDuckDBOwner && policy.ReadOnly && txStatus == "idle" && incoming.SupportsDuckDBIncomingRelations() {
								response.Capabilities = append(response.Capabilities, protocol.DuckDBIncomingRelationsCapability)
								if reader, ok := physical.(interface{ SupportsDuckDBExactBrowse() bool }); ok && reader.SupportsDuckDBExactBrowse() {
									response.Capabilities = append(response.Capabilities, protocol.DuckDBExactIncomingCapability)
								}
							}
							if indexes, ok := physical.(interface{ SupportsDuckDBIndexCatalog() bool }); ok && indexes.SupportsDuckDBIndexCatalog() {
								response.Capabilities = append(response.Capabilities, protocol.DuckDBIndexCatalogCapability)
							}
							if filters, ok := physical.(adapter.DuckDBBrowseFilterSession); ok && filters.SupportsDuckDBBrowseFilters() {
								response.Capabilities = append(response.Capabilities, protocol.BrowseFilterTreeCapability, protocol.DuckDBBrowseFiltersCapability)
								if ext, ok := physical.(interface{ SupportsDuckDBSearchPredicates() bool }); ok && ordinaryDuckDBOwner && ext.SupportsDuckDBSearchPredicates() {
									response.Capabilities = append(response.Capabilities, protocol.DuckDBSearchPredicatesCapability)
								}
							}
							if sorting, ok := physical.(interface{ SupportsDuckDBBrowseSort() bool }); ok &&
								ordinaryDuckDBOwner && policy.ReadOnly && txStatus == "idle" && sorting.SupportsDuckDBBrowseSort() {
								response.Capabilities = append(response.Capabilities, protocol.DuckDBBrowseSortCapability)
								if exact, ok := physical.(interface{ SupportsDuckDBExactBrowse() bool }); ok && exact.SupportsDuckDBExactBrowse() {
									response.Capabilities = append(response.Capabilities, protocol.DuckDBExactBrowseCapability, protocol.DuckDBBrowseCursorCapability, protocol.DuckDBProfileRepresentationsCapability, protocol.DuckDBViewFiltersCapability)
								}
							}
						}
						if reader, ok := physical.(adapter.DuckDBCatalogMetadataReader); ok &&
							ordinaryDuckDBOwner && policy.ReadOnly && txStatus == "idle" && reader.SupportsDuckDBCatalogMetadata() {
							response.Capabilities = append(response.Capabilities, protocol.CatalogMetadataCapability, protocol.DuckDBCatalogMetadataCapability,
								protocol.DuckDBERDiscoveryCapability, protocol.DuckDBKeyMetadataCapability)
							if duckDBRelationMetadataAvailable(physical) {
								response.Capabilities = append(response.Capabilities, protocol.DuckDBRelationMetadataCapability)
							}
							if source, ok := physical.(interface{ DuckDBReadOnlySchemaWatchIdentity() string }); ok {
								if identity := source.DuckDBReadOnlySchemaWatchIdentity(); identity != "" {
									owner.controlMu.Lock()
									owner.schemaWatchPath, owner.schemaWatchIdentity = connection.DuckDB.Path, identity
									owner.controlMu.Unlock()
									response.Capabilities = append(response.Capabilities, protocol.DuckDBReadOnlySchemaWatchCapability)
								}
							}
						}
						if ordinaryDuckDBOwner && policy.ReadOnly && txStatus == "idle" && duckDBRunToFileSupported(physical) {
							response.Capabilities = append(response.Capabilities, protocol.DuckDBRunToFileCapability)
							if export, ok := physical.(duckDBParquetExporter); ok && export.SupportsDuckDBParquetRunToFile() {
								response.Capabilities = append(response.Capabilities, protocol.DuckDBParquetRunToFileCapability)
							}
						}
						typedParameters := ordinaryDuckDBOwner && policy.ReadOnly && txStatus == "idle" && duckDBTypedParametersSupported(physical)
						if typedParameters {
							response.Capabilities = append(response.Capabilities, protocol.QueryParametersCapability, protocol.DuckDBExactParametersCapability)
							if connection.DuckDBScalarParameters && duckDBScalarParametersSupported(physical) {
								response.Capabilities = append(response.Capabilities, protocol.DuckDBScalarParametersCapability)
							}
						}
						if support, ok := duckDBExplainSupport(physical); ok && ordinaryDuckDBOwner && policy.ReadOnly && txStatus == "idle" {
							response.ExplainSupport = &support
							response.Capabilities = append(response.Capabilities,
								protocol.VisualExplainCapability, protocol.DuckDBExplainCapability,
								protocol.DuckDBRawExplainFormatsCapability, protocol.DuckDBAdditionalRawExplainFormatsCapability)
							if tuning, ok := physical.(duckDBTuningInspector); ok && tuning.SupportsDuckDBTuningInspect() {
								response.Capabilities = append(response.Capabilities, protocol.DuckDBTuningInspectCapability)
								if trial, ok := physical.(duckDBTuningTrialOwner); ok && trial.SupportsDuckDBTuningTrial() {
									response.Capabilities = append(response.Capabilities, protocol.DuckDBTuningTrialCapability)
								}
							}
							if copyOwner, ok := physical.(interface{ SupportsDuckDBWorkingCopyExplain() bool }); ok && copyOwner.SupportsDuckDBWorkingCopyExplain() {
								response.Capabilities = append(response.Capabilities,
									protocol.DuckDBWorkingCopyExplainCapability, protocol.DuckDBWorkingCopyExplainCTECapability)
								if typedParameters {
									response.Capabilities = append(response.Capabilities, protocol.DuckDBWorkingCopyDMLCapability)
								}
							}
							if typedParameters {
								response.Capabilities = append(response.Capabilities, protocol.ExplainParametersCapability)
							}
						}
						if pending.ValidDuckDBOperationSupportRequest() && txStatus == "idle" {
							attachDuckDBSessionOperations(&response, policy)
						}
						outgoing = append(outgoing, response)
						continue
					}
					if !owner.structureOnly {
						response.Capabilities = slices.DeleteFunc(response.Capabilities, func(capability string) bool {
							return capability == protocol.StructureMariaDBNativeStorageAppendCapability || capability == protocol.StructureMariaDBIntegerNarrowingCapability || capability == protocol.StructureMariaDBCharsetCapability || capability == protocol.StructureMariaDBVarcharWidenCapability || capability == protocol.StructureMariaDBVarcharNarrowingCapability || capability == protocol.StructureMariaDBDecimalNarrowingCapability || capability == protocol.StructureMariaDBMixedRebuildCapability || capability == protocol.StructureMariaDBMixedReorderCapability || capability == protocol.StructureMariaDBStorageConversionCapability || capability == protocol.StructureMariaDBHashResizeCapability || capability == protocol.StructureMariaDBTimestampHistoryAppendCapability || capability == protocol.StructureMariaDBHashCreateCapability || capability == protocol.StructureMariaDBKeyCreateCapability || capability == protocol.StructureMariaDBKeyResizeCapability || capability == protocol.StructureMariaDBListCapability
						})
					}
					if support, ok := physical.(tableedit.AdvancedKindsAdapter); !ok || !support.SupportsAdvancedKinds() {
						response.Capabilities = slices.DeleteFunc(response.Capabilities, func(c string) bool { return c == protocol.StructureAdvancedKindsCapability })
					}
					if _, ok := physical.(tableedit.PhysicalAdapter); !ok {
						response.Capabilities = slices.DeleteFunc(response.Capabilities, func(c string) bool { return c == protocol.StructurePhysicalCapability })
					}
					support := adapter.SessionOperationSupport(engine, physical, policy)
					response.OperationSupport = &support
					if _, ok := physical.(adapter.NativeCommandSession); ok {
						response.Capabilities = append(response.Capabilities, protocol.NativeCommandsCapability)
						if !slices.Contains(response.Capabilities, protocol.NativeResultValuesCapability) {
							response.Capabilities = append(response.Capabilities, protocol.NativeResultValuesCapability)
						}
					}
					response.Capabilities = append(response.Capabilities, protocol.OperationSupportCapability)
					if _, ok := physical.(adapter.SchemaObserver); ok {
						response.Capabilities = append(response.Capabilities, protocol.SchemaObservationCapability)
					}
					if _, ok := physical.(adapter.CatalogMetadataReader); ok {
						response.Capabilities = append(response.Capabilities, protocol.CatalogMetadataCapability)
					}
					if explain, ok := physical.(adapter.ExplainSession); ok {
						support := explain.ExplainSupport()
						response.ExplainSupport = &support
						if !owner.structureOnly && !owner.importOnly && !owner.monitorOnly && tuningAvailable(physical) {
							response.Capabilities = append(response.Capabilities, protocol.TuningCapability)
						}
						response.Capabilities = append(response.Capabilities, protocol.VisualExplainCapability)
						if support.DML != nil {
							response.Capabilities = append(response.Capabilities, protocol.ExplainDMLCapability)
						}
						if support.Engine == "postgresql" || support.Engine == "mysql" || support.Engine == "mariadb" {
							response.Capabilities = append(response.Capabilities, protocol.ExplainMetricsCapability)
						}
						if support.DiagnosticModel != "" {
							response.Capabilities = append(response.Capabilities, protocol.EngineDiagnosticsCapability)
						} else {
							response.Capabilities = append(response.Capabilities, protocol.ExplainParametersCapability)
							if support.Options != nil {
								response.Capabilities = append(response.Capabilities, protocol.ExplainOptionsCapability)
							}
						}
					}
					if current, ok := physical.(interface{ CurrentKeyspace() string }); ok {
						keyspace := current.CurrentKeyspace()
						response.CurrentKeyspace = &keyspace
					}
					outgoing = append(outgoing, response)
				}
			} else {
				response := completed.response
				attachOperationSupport(&response, engine, policy)
				if transportFailed && response.Type == "error" {
					response.Connected = false
				}
				if response.Type == "error" {
					owner.invalidateGrant()
				}
				// Correlation belongs to the owner rather than a driver. A driver
				// cannot accidentally finish another execution or another session.
				response.RequestID, response.SessionID, response.QueryID = pending.RequestID, owner.id, pending.QueryID
				outgoing = append(outgoing, response)
				txStatus = response.TransactionStatus
				if response.Type == "error" && !response.Connected {
					stopping = true
				}
			}
		case command := <-commands:
			select {
			case <-transportDone:
				transportDone = nil
				transportFailed = true
				owner.invalidateGrant()
				owner.manager.forgetPending(command)
				outgoing = append(outgoing, rejectedCommand(command, "connection", "The SSH tunnel disconnected."))
				stopping = true
				cancel()
				continue
			default:
			}
			if command.Catalog != nil && command.Catalog.Kind == protocol.DuckDBStorageInfoCatalogKind &&
				(!ordinaryDuckDBOwner || !policy.ReadOnly || txStatus != "idle") {
				owner.manager.forgetPending(command)
				response := rejectedCommand(command, "capability", "DuckDB storage inspection requires the original read-only table session.")
				response.Connected, response.TransactionStatus = physical != nil, txStatus
				outgoing = append(outgoing, response)
				continue
			}
			if command.Catalog != nil && (protocol.IsDuckDBIncomingCatalog(command.Catalog.Kind) &&
				(!ordinaryDuckDBOwner || !policy.ReadOnly || txStatus != "idle") || command.Catalog.Kind == protocol.DuckDBSearchPreviewKind &&
				(!duckDBValueSearchOwner || !policy.ReadOnly || txStatus != "idle")) {
				owner.manager.forgetPending(command)
				response := rejectedCommand(command, "capability", "This read requires the original DuckDB owner.")
				response.Connected, response.TransactionStatus = physical != nil, txStatus
				outgoing = append(outgoing, response)
				continue
			}
			if command.Catalog != nil && command.Catalog.Kind == protocol.DuckDBFreshSampleCatalogKind &&
				(engine != "duckdb" || txStatus != "idle") {
				owner.manager.forgetPending(command)
				response := rejectedCommand(command, "capability", "A DuckDB sample requires its original idle table owner.")
				response.Connected, response.TransactionStatus = physical != nil, txStatus
				outgoing = append(outgoing, response)
				continue
			}
			if command.Catalog != nil && command.Catalog.Kind == protocol.DuckDBForeignKeyPickerCatalogKind &&
				(!managedDuckDBOwner || connection.SessionPurpose != "" || policy.ReadOnly || txStatus != "idle") {
				owner.manager.forgetPending(command)
				response := rejectedCommand(command, "capability", "The DuckDB related key picker requires its original managed table session.")
				response.Connected, response.TransactionStatus = physical != nil, txStatus
				outgoing = append(outgoing, response)
				continue
			}
			if protocol.IsDuckDBCheckpoint(command.Type) && (!managedDuckDBOwner || connection.SessionPurpose != "" || policy.ReadOnly || txStatus != "idle") {
				owner.manager.forgetPending(command)
				owner.invalidateGrant()
				response := rejectedCommand(command, "capability", "Checkpoint requires the original idle managed DuckDB owner.")
				response.Connected, response.TransactionStatus = physical != nil, txStatus
				outgoing = append(outgoing, response)
				continue
			}
			if isDuckDBFileBackup(command.Type) && (!ordinaryDuckDBOwner || txStatus != "idle") {
				owner.manager.forgetPending(command)
				response := rejectedCommand(command, "capability", "DuckDB file backup requires an ordinary idle local file owner.")
				response.Connected, response.TransactionStatus = physical != nil, txStatus
				outgoing = append(outgoing, response)
				continue
			}
			if engine == "duckdb" && (duckDBSchemaWatchOwner && command.Type != "cancel" && command.Type != "disconnect" && !command.ValidDuckDBSchemaWatchPoll() ||
				duckDBValueSearchOwner && !command.ValidDuckDBScopedSearch(connection.DuckDBSearchPredicates, connection.DuckDBSearchRelations, connection.DuckDBSearchPreview) ||
				!duckDBAllowsCommand(physical, command) ||
				command.Catalog != nil && command.Catalog.Kind == "completion" && (!ordinaryDuckDBOwner || !policy.ReadOnly || txStatus != "idle") ||
				hasDuckDBParameterIntent(command) &&
					(!ordinaryDuckDBOwner || !policy.ReadOnly || txStatus != "idle" || !duckDBParameterOwnerSupports(physical, command) || command.Export != nil) ||
				(command.Type == "explain.run" || command.Type == "tuning.inspect" || command.Type == "tuning.validate") && (!ordinaryDuckDBOwner || !policy.ReadOnly || txStatus != "idle") ||
				command.Type == "operation.assess" && len(command.Operations) == 1 && (command.Operations[0].Export != nil || command.Operations[0].Type == "tuning.validate") &&
					(!ordinaryDuckDBOwner || !policy.ReadOnly || txStatus != "idle")) {
				owner.manager.forgetPending(command)
				owner.invalidateGrant()
				response := rejectedCommand(command, "capability", "This operation is unavailable for the selected DuckDB owner.")
				if physical != nil && txStatus != "unknown" {
					response.Connected, response.TransactionStatus = true, txStatus
				}
				outgoing = append(outgoing, response)
				continue
			}
			var response protocol.Response
			switch command.Type {
			case "structure.physical.status":
				owner.manager.forgetPending(command)
				response = owner.physicalStatus(command)
				response.Connected = txStatus != "unknown"
				response.TransactionStatus = txStatus
			case "operation.assess":
				if owner.monitorOnly {
					response = protocol.ErrorResponse(command, "policy", "This session is reserved for readonly monitoring.")
				} else if active != nil || len(outgoing) != 0 {
					response = protocol.ErrorResponse(command, "busy", "Another operation is in progress in this session.")
				} else {
					response = owner.assess(command, engine, policy, physical)
				}
			case protocol.DuckDBCheckpointPreview, protocol.DuckDBCheckpointApply, "duckdb.backup", "duckdb.logicalBackup", "tuning.setting.observe", "tuning.inspect", "tuning.validate", "tuning.setting", "monitor.snapshot", "monitor.schema", "import.describe", "import.preview", "import.apply", "structure.physical.inspect", "structure.physical.preview", "structure.physical.apply", "structure.physical.reconcile", "structure.physical.close", "structure.migration.preview", "structure.migration.apply", "structure.migration.export", "structure.migration.status", "structure.migration.reconcile", "structure.migration.close", "structure.load", "structure.preview", "structure.apply", "structure.validate", "structure.status", "structure.close", "execute", "command.execute", "explain.run", "catalog", "catalog.page", "catalog.batch", "catalog.close", "changes.preview", "changes.apply":
				if active != nil || len(outgoing) != 0 {
					owner.manager.forgetPending(command)
					response = rejectedCommand(command, "busy", "Another operation is in progress in this session.")
				} else if owner.manager.pendingWasCancelled(command) {
					owner.manager.forgetPending(command)
					response = rejectedCommand(command, "cancelled", "Execution was cancelled before it started.")
				} else if owner.monitorOnly && command.Type != "monitor.snapshot" && command.Type != "monitor.schema" ||
					!owner.monitorOnly && (command.Type == "monitor.snapshot" && engine != "duckdb" || command.Type == "monitor.schema") {
					owner.manager.forgetPending(command)
					response = rejectedCommand(command, "policy", "Open a dedicated readonly monitor session to collect session activity.")
				} else if owner.importOnly && !isImport(command.Type) || !owner.importOnly && isImport(command.Type) {
					owner.manager.forgetPending(command)
					response = rejectedCommand(command, "policy", "Open a dedicated import session to import table data.")
				} else if owner.structureOnly && !isStructure(command.Type) {
					owner.manager.forgetPending(command)
					response = rejectedCommand(command, "policy", "This session is reserved for the table structure editor.")
				} else if command.Type == "command.execute" && !nativeCommandAvailable(physical, command) {
					owner.manager.forgetPending(command)
					owner.invalidateGrant()
					response = rejectedCommand(command, "capability", "Native commands are unavailable for this adapter.")
				} else if command.ResultValues != "" && command.Type != "command.execute" && !slices.Contains(adapter.Capabilities(engine), protocol.NativeResultValuesCapability) {
					owner.manager.forgetPending(command)
					response = rejectedCommand(command, "capability", "This adapter does not provide native result values.")
				} else if engine != "duckdb" && command.Export != nil && command.Export.Format == "parquet" {
					owner.manager.forgetPending(command)
					owner.invalidateGrant()
					response = rejectedCommand(command, "capability", "This Parquet export requires an ordinary read-only DuckDB owner.")
				} else if engine == "duckdb" && command.Export != nil &&
					(!ordinaryDuckDBOwner || !policy.ReadOnly || txStatus != "idle" ||
						command.Type != "execute" || command.ResultValues != protocol.NativeResultValuesFormat ||
						command.Export.Format == "parquet" && command.Parameters != nil ||
						!duckDBExportSupported(physical, *command.Export)) {
					owner.manager.forgetPending(command)
					owner.invalidateGrant()
					response = rejectedCommand(command, "capability", "DuckDB execution to a file is unavailable.")
				} else if command.Type == "execute" && queryParameterError(engine, command) != nil {
					owner.manager.forgetPending(command)
					owner.invalidateGrant()
					response = rejectedCommand(command, "validation", queryParameterError(engine, command).Error())
				} else if command.Catalog != nil && command.Catalog.RelationshipScope != nil && engine != "sqlite" {
					owner.manager.forgetPending(command)
					response = rejectedCommand(command, "capability", "Incoming relationship scopes require the SQLite adapter.")
				} else if !owner.authorize(command, engine, policy, physical) {
					owner.manager.forgetPending(command)
					response = rejectedCommand(command, "policy", "Execution is blocked by readonly policy or requires a fresh confirmation of this exact operation.")
				} else {
					command.PreparedExplainSQL = owner.takeApprovedExplainSQL()
					duration := owner.manager.timeout
					if command.Type == "structure.physical.apply" || isDuckDBFileBackup(command.Type) {
						duration = 30 * time.Minute
					} else if command.Catalog != nil && (command.Catalog.Kind == protocol.DuckDBFreshSampleCatalogKind ||
						protocol.IsDuckDBIncomingCatalog(command.Catalog.Kind) || command.Catalog.Kind == protocol.DuckDBSearchPreviewKind ||
						command.Catalog.Kind == protocol.DuckDBForeignKeyPickerCatalogKind) {
						duration = min(duration, 30*time.Second)
					}
					ctx, cancel = context.WithTimeout(context.Background(), duration)
					pending = command
					credit := newCreditState(owner, command)
					owner.manager.controlMu.Lock()
					owner.controlMu.Lock()
					queued := owner.manager.pendingQueries[command.QueryID]
					delete(owner.manager.pendingQueries, command.QueryID)
					if queued.canceled || owner.manager.quiescing || owner.stopRequested {
						owner.controlMu.Unlock()
						owner.manager.controlMu.Unlock()
						cancel()
						response = rejectedCommand(command, "cancelled", "Execution was cancelled before it started.")
						response.Connected, response.TransactionStatus = true, txStatus
						outgoing = append(outgoing, response)
						continue
					}
					owner.activeQuery, owner.activeCancel, owner.credit = command.QueryID, cancel, credit
					owner.controlMu.Unlock()
					owner.manager.controlMu.Unlock()
					result := make(chan operation, 1)
					active = result
					begin := make(chan struct{})
					beginExecution = begin
					outgoing = append(outgoing, protocol.Response{Type: "query.started", RequestID: command.RequestID, SessionID: owner.id, QueryID: command.QueryID})
					go func() {
						select {
						case <-begin:
						case <-ctx.Done():
						}
						if protocol.IsDuckDBCheckpoint(command.Type) {
							result <- operation{response: physical.(duckDBCheckpointOwner).DuckDBCheckpoint(ctx, command)}
						} else if command.Type == "duckdb.backup" {
							result <- operation{response: runDuckDBBackup(ctx, physical, command)}
						} else if command.Type == "duckdb.logicalBackup" {
							result <- operation{response: runDuckDBLogicalBackup(ctx, physical, command)}
						} else if engine == "duckdb" && (command.Type == "changes.preview" || command.Type == "changes.apply") {
							result <- operation{response: physical.(adapter.DuckDBReviewedChangesSession).ReviewedChanges(ctx, command)}
						} else if strings.HasPrefix(command.Type, "tuning.") {
							result <- operation{response: owner.runTuning(ctx, physical, command, engine)}
						} else if isCatalogMetadata(command.Type) {
							result <- operation{response: owner.runCatalogMetadata(ctx, physical, command)}
						} else if command.Type == "monitor.schema" {
							isOriginal := func() bool {
								return !duckDBSchemaWatchOwner || owner.schemaWatchSource.schemaWatchSourceIdentity(connection.DuckDB.Path) ==
									connection.DuckDBSchemaWatchIdentity
							}
							var response protocol.Response
							if isOriginal() {
								response = runSchemaObservation(ctx, physical, command, engine)
							}
							if !isOriginal() {
								response = protocol.ErrorResponse(command, "conflict", "The original DuckDB observation source changed.")
							}
							result <- operation{response: response}
						} else if command.Type == "monitor.snapshot" {
							result <- operation{response: runMonitor(ctx, physical, command, engine)}
						} else if isStructure(command.Type) {
							result <- operation{response: owner.runStructure(ctx, physical, command)}
						} else {
							result <- operation{response: runExecution(ctx, physical, command, credit)}
						}
					}()
					continue
				}
			case "cancel":
				status := "alreadyFinished"
				if active != nil && (strings.HasPrefix(pending.Type, "tuning.") || (pending.Type == "monitor.snapshot" || pending.Type == "monitor.schema") || pending.Type == "execute" || pending.Type == "command.execute" || pending.Type == "explain.run" || pending.Type == "catalog" || isCatalogMetadata(pending.Type) || pending.Type == "changes.preview" || pending.Type == "changes.apply" || isStructure(pending.Type) || isImport(pending.Type) || isDuckDBFileBackup(pending.Type) || protocol.IsDuckDBCheckpoint(pending.Type)) && pending.QueryID == command.QueryID {
					cancel()
					status = "accepted"
				}
				response = protocol.Response{Type: "cancel.ack", RequestID: command.RequestID, SessionID: owner.id, QueryID: command.QueryID, Status: status}
			case "disconnect":
				disconnect = &command
				stopping = true
				cancel()
				continue
			default:
				response = protocol.ErrorResponse(command, "protocol", "Command is unavailable in this session.")
			}
			if response.Type == "error" {
				response.Connected = physical != nil
				response.TransactionStatus = txStatus
			}
			outgoing = append(outgoing, response)
		}
	}
}

func connectError(command protocol.Command, err error) protocol.Response {
	response := protocol.ErrorResponse(command, "connection", "Cannot connect to the database. Check the address, TLS settings, and server availability.")
	var safe *adapter.ConnectionError
	if errors.As(err, &safe) {
		response.Category, response.Message, response.SQLState = safe.Category, safe.Message, safe.SQLState
	} else if errors.Is(err, context.DeadlineExceeded) {
		response.Category, response.Message = "timeout", "Connection attempt timed out."
	} else if errors.Is(err, context.Canceled) {
		response.Category, response.Message = "cancelled", "Connection attempt was cancelled."
	}
	return response
}

func (manager *Manager) pendingWasCancelled(command protocol.Command) bool {
	manager.controlMu.RLock()
	defer manager.controlMu.RUnlock()
	return manager.pendingQueries[command.QueryID].canceled
}

func queryParameterError(engine string, command protocol.Command) error {
	_, err := queryparams.Bind(engine, command.SQL, command.Parameters)
	return err
}

func isImport(kind string) bool {
	return kind == "import.describe" || kind == "import.preview" || kind == "import.apply"
}
