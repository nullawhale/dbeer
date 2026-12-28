import Darwin
import Foundation

/// Local command rejection before a request is registered or written to stdin.
/// Keep this distinct from a malformed or oversized reply from the helper.
enum BackendRequestError: LocalizedError, Sendable, Equatable {
    case cancelledBeforeDispatch, invalidCommand, duplicateRequest, frameTooLarge, encodingFailed, unsupportedSSHConfiguration, unsupportedPasswordCommand, unsupportedQueryParameters, unsupportedTableImport, unsupportedSessionMonitor, unsupportedDuckDB
    case unsupportedDuckDBCreation, unsupportedDuckDBAgentSharing, unsupportedDuckDBReviewedWrites

    var errorDescription: String? {
        let explanation: String
        switch self {
        case .cancelledBeforeDispatch: explanation = "The capture was stopped before dispatch."
        case .invalidCommand: explanation = "The command is invalid."
        case .duplicateRequest: explanation = "A command identifier was reused."
        case .frameTooLarge: explanation = "The command exceeds the 16 MiB transport limit."
        case .encodingFailed: explanation = "The command could not be encoded."
        case .unsupportedSSHConfiguration: explanation = "This helper does not support OpenSSH configuration. Rebuild the matching app and helper."
        case .unsupportedPasswordCommand: explanation = "This helper does not support password commands. Rebuild the matching app and helper."
        case .unsupportedQueryParameters: explanation = "This helper does not support query parameters. Rebuild the matching app and helper."
        case .unsupportedTableImport: explanation = "This helper does not support table import. Rebuild the matching app and helper."
        case .unsupportedDuckDB: explanation = "This helper does not support local read-only DuckDB connections."
        case .unsupportedDuckDBCreation: explanation = "This helper does not support creating local DuckDB files."
        case .unsupportedDuckDBAgentSharing: explanation = "This helper does not support binding shared DuckDB files."
        case .unsupportedDuckDBReviewedWrites: explanation = "This helper does not support reviewed DuckDB table edits."
        case .unsupportedSessionMonitor: explanation = "This helper does not support the session monitor. Rebuild the matching app and helper."
        }
        return explanation + " The command was not sent."
    }
}

/// Serial pipe writes run independently of the client actor, so a helper that
/// stops reading cannot prevent the actor's shutdown deadline from firing.
private final class PipeWriter: @unchecked Sendable {
    private let handle: FileHandle
    private let queue = DispatchQueue(label: "dbeer.helper.stdin")

    init(_ handle: FileHandle) {
        self.handle = handle
        // EPIPE must be a transport error rather than a signal killing the UI.
        _ = fcntl(handle.fileDescriptor, F_SETNOSIGPIPE, 1)
    }

    func write(_ data: Data, completion: @escaping @Sendable (Bool) -> Void) {
        write(data, captureAdmission: nil) { success, _ in completion(success) }
    }

    func write(_ data: Data, captureAdmission: ExplainCollectorAdmission?, completion: @escaping @Sendable (Bool, Bool) -> Void) {
        queue.async {
            do {
                // Admission is rechecked on the actual writer queue; this hop
                // is not a Swift task and cannot inherit Task cancellation.
                if let captureAdmission, !captureAdmission.beginDispatch() {
                    completion(false, true); return
                }
                try self.handle.write(contentsOf: data)
                completion(true, false)
            } catch {
                completion(false, false)
            }
        }
    }

    func close() {
        queue.async { try? self.handle.close() }
    }
}

actor BackendClient {
    struct Exit: Sendable { let status: Int32 }
    struct Shutdown: Sendable {
        let acknowledged: Bool
        let forced: Bool
    }

    private struct Pending {
        let command: BackendCommand
        let continuation: CheckedContinuation<BackendMessage, Error>
        let onEvent: (@Sendable (BackendMessage) -> Void)?
        var started = false
        var streamSequence = 0
        var streamSets: [QueryResultSet] = []
        var streamRows = 0
        var streamBytes = 0
    }

    private let executableURL: URL
    private let arguments: [String]
    private let environment: [String: String]
    private var process: Process?
    private var writer: PipeWriter?
    private var outputReader: Task<Void, Never>?
    private var errorReader: Task<Int, Never>?
    private var pending: [String: Pending] = [:]
    private var usedRequestIDs: Set<String> = []
    private var failure: BackendTransportError?
    private var failureWaiters: [CheckedContinuation<BackendTransportError, Never>] = []
    private var exit: Exit?
    private var exitWaiters: [CheckedContinuation<Exit, Never>] = []
    private var ready = false
    private var duckDBCreateSupported = false
    private var duckDBBackupSupported = false
    private var duckDBLogicalBackupSupported = false
    private var duckDBLogicalRestorePhase: DuckDBLogicalRestorePhase?
    private var isDuckDBLogicalRestoreWorker: Bool { arguments == [DuckDBLogicalRestoreProtocol.workerArgument] }
    private var duckDBReadOnlySupported = false
    private var duckDBValueSearchSupported = false
    private var duckDBSearchMatchOpenSupported = false
    private var duckDBSearchScalarMatchesSupported = false
    private var duckDBSearchPredicatesSupported = false
    private var duckDBSearchRelationsSupported = false
    private var duckDBSearchPreviewSupported = false
    private var duckDBOperationSupportEnabled = false
    private var duckDBLogicalLinkSupported = false
    private var duckDBReviewedWritesSupported = false
    private var duckDBStructureCreateSupported = false
    private var duckDBTypedStructureCreateSupported = false
    private var duckDBColumnDefinitionsSupported = false
    private var duckDBARTIndexSupported = false
    private var duckDBARTIndexDropSupported = false
    private var duckDBARTExpressionSupported = false
    private var duckDBPayloadWidenSupported = false
    private var duckDBAtomicCreateMigrationSupported = false
    private var duckDBAtomicCreateGroupSupported = false
    private var duckDBAtomicCreateAppendSupported = false
    private var duckDBAtomicCreateAppendGroupSupported = false
    private var duckDBAtomicMigrationAfterSupported = false
    private var duckDBAtomicMigrationColumnsSupported = false
    private var duckDBStructureInspectionSupported = false
    private var duckDBStructureInspectionViewsSupported = false
    private var duckDBColumnAppendSupported = false
    private var duckDBColumnRenameSupported = false
    private var duckDBTableActionsSupported = false
    private var duckDBSequenceCreateSupported = false
    private var duckDBEnumCreateSupported = false
    private var duckDBReconstructionSupported = false
    private var duckDBReconstructionMetadataSupported = false
    private var duckDBReconstructionViewsSupported = false
    private var duckDBReconstructionChecksSupported = false
    private var duckDBStructureCreateOwners: [String: DuckDBStructureCreateOwner] = [:]
    private var duckDBAtomicCreateMigrationOwners: [String: DuckDBAtomicCreateMigrationOwner] = [:]
    private var duckDBReviewedRowsSupported = false
    private var duckDBReviewedTypedRowsSupported = false
    private var duckDBReviewedScalarRowsSupported = false
    private var duckDBReviewedTableRowsSupported = false
    private var duckDBForeignKeyLabelsSupported = false
    private var duckDBCheckpointSupported = false
    private var duckDBCheckpoints = DuckDBCheckpointLedger()
    private var duckDBReviewedForeignKeySupported = false
    private var duckDBAgentFileIdentitySupported = false
    private var duckDBCatalogCapabilities: Set<String> = []
    private var duckDBCatalogMetadataSupported = false
    private var duckDBExplainSupported = false
    private var duckDBRawExplainFormatsSupported = false
    private var duckDBAdditionalRawExplainFormatsSupported = false
    private var duckDBWorkingCopyExplainSupported = false
    private var duckDBWorkingCopyExplainCTESupported = false
    private var duckDBWorkingCopyDMLSupported = false
    private var sessionDuckDBExplainSupport: [String: ExplainSupport] = [:]
    private var duckDBRunToFileSupported = false
    private var duckDBParquetRunToFileSupported = false
    private var capturedExportSupported = false
    private var sshTunnelsSupported = false
    private var sshConfigurationSupported = false
    private var passwordCommandSupported = false
    private var insertFormattingSupported = false
    private var resultComparisonSupported = false
    private var schemaComparisonSupported = false
    private var duckDBSchemaComparisonSupported = false
    private var duckDBSchemaCreatePlanSupported = false
    private var duckDBSchemaObjectsSupported = false
    private var duckDBSchemaEditedBundleSupported = false
    private var duckDBSchemaObjectJobs: Set<String> = []
    private var duckDBSchemaPlanDigests: [String: String] = [:]
    private var duckDBSchemaBundleSupported = false
    private var duckDBSchemaComparisonJobs: Set<String> = []
    private var schemaBundleSupported = false
    private var mariaDBDatabaseOptionsSupported = false
    private var schemaBundleSourceSupported = false
    private var dataComparisonSupported = false
    private var duckDBDataComparisonSupported = false
    private var duckDBDataComparisonScalarKeysSupported = false
    private var duckDBDataComparisonExtendedSupported = false
    private var duckDBDataSyncSupported = false
    private struct DuckDBDataComparisonJob {
        let scalarKeys: Bool
        let keyCount: Int?
        let extended: Bool
        let sync: Bool
        var modelDigest: String?
        var reviewDigest: String?
        var changeCount: Int?
        var consumed = false
    }
    private var duckDBDataComparisonJobs: [String: DuckDBDataComparisonJob] = [:]
    private var synchronizationPlanSupported = false
    private var explainDMLSupported = false
    private var sessionExplainDMLSupport: [String: ExplainSupport] = [:]
    private struct ExplainDMLGrant {
        let session: String
        let request: Data
        let target: ExplainDMLTarget
    }
    private var explainDMLGrants: [String: ExplainDMLGrant] = [:]
    private var explainDMLExecutionTargets: [String: ExplainDMLTarget] = [:]
    private var tuningSupported = false
    private var duckDBTuningInspectSupported = false
    private var duckDBTuningTrialSupported = false
    private var sessionTuningSupport: [String: ExplainSupport] = [:]
    private var sessionTuningTransaction: [String: TransactionStatus] = [:]
    private var tuningGrants = TuningGrantLedger()
    private var tuningAssessmentGenerations: [String: UUID] = [:]
    private var currentAssessmentRequests: [String: String] = [:]
    private var explainMetricsSupported = false
    private var sessionExplainMetricsSupport: [String: ExplainSupport] = [:]
    private var explainOptionsSupported = false
    private var sessionExplainOptionSupport: [String: ExplainSupport] = [:]
    private var explainParametersSupported = false
    private var engineDiagnosticsSupported = false
    private var sessionDiagnosticSupport: [String: ExplainSupport] = [:]
    private var queryParametersSupported = false
    private var tableImportSupported = false
    private var sessionMonitorSupported = false
    private var duckDBLocalMonitorSupported = false
    private var duckDBExactParametersSupported = false
    private var duckDBScalarParametersSupported = false
    private var schemaObservationSupported = false
    private var duckDBSchemaWatchSupported = false
    private var databaseToolsSupported = false
    private var dataTransferSupported = false
    private var duckDBTransferSourceSupported = false
    private var duckDBTransferTargetSupported = false
    private var duckDBTransferBooleanTargetSupported = false
    private var duckDBTransferAppendSupported = false
    private var duckDBTransferParquetSupported = false
    private var duckDBTransferScalarsSupported = false
    private var duckDBTransferFilePairSupported = false
    private var nativeCommandsSupported = false
    private var nativeResultValuesSupported = false
    private var destructiveStructureSupported = false
    private var indexAuthoringSupported = false
    private var reconstructionSupported = false
    private var mariaDBNumericReorderSupported = false
    private var mariaDBMixedRebuildSupported = false
    private var mariaDBMixedReorderSupported = false
    private var mariaDBMixedRebuildPlans: [String: (plan: StructurePlan, columnOrder: [String]?)] = [:]
    private var mariaDBMixedRebuildExecutions: [String: (receipt: MariaDBMixedRebuildReceipt, outcome: StructureOutcome?)] = [:]
    private var mariaDBNumericRebuildSupported = false
    private var mariaDBNumericRebuildPlans: [String: StructurePlan] = [:]
    private var mariaDBNumericRebuildExecutions: [String: MariaDBTableRebuildReceipt] = [:]
    private var migrationsSupported = false
    private var mariaDBMigrationCreateSupported = false
    private var mariaDBOrdinaryMigrationSupported = false
    private var mariaDBSupportingIndexMigrationSupported = false
    private var advancedKindsSupported = false
    private var mariaDBRangeAppendSupported = false
    private var mariaDBSignednessSupported = false
    private var mariaDBDropTableSupported = false
    private var mariaDBVirtualExpressionSupported = false
    private var mariaDBAutoIncrementRemovalSupported = false
    private var mariaDBAutoIncrementEnableSupported = false
    private var mariaDBCollationSupported = false
    private var mariaDBIntegerNarrowingSupported = false
    private var mariaDBCharsetSupported = false
    private var mariaDBVarcharWidenSupported = false
    private var mariaDBDecimalNarrowingSupported = false
    private var mariaDBVarcharNarrowingSupported = false
    private var mariaDBVarcharWidenPlans: [String: (plan: StructurePlan, change: StructureColumnChange)] = [:]
    private var mariaDBVarcharWidenExecutions: [String: (receipt: MariaDBVarcharWidenReceipt, outcome: StructureOutcome?)] = [:]
    private var mariaDBColumnConversionPlans: [String: (plan: StructurePlan, column: String, checkID: String, targetType: StructureDataType?)] = [:]
    private var mariaDBColumnConversionExecutions: [String: MariaDBColumnConversionReceipt] = [:]
    private var mariaDBColumnConversionValidations: [String: StructureValidationOutcome] = [:]
    private var mariaDBNativeStorageAppendSupported = false
    private var mariaDBStoredAppendSupported = false
    private var mariaDBTimestampHistoryAppendSupported = false
    private var mariaDBTimestampHistoryAppendPlans: [String: (StructurePlan, StructureColumn)] = [:]
    private var mariaDBTimestampHistoryAppendExecutions: [String: MariaDBTimestampHistoryAppendReceipt] = [:]
    private var mariaDBTimestampHistorySupported = false
    private var mariaDBTimestampHistoryPlans: [String: (StructurePlan, StructureDraft)] = [:]
    private var mariaDBTimestampHistoryExecutions: [String: MariaDBTimestampHistoryReceipt] = [:]
    private var mariaDBExplicitCreateSupported = false
    private var mariaDBExplicitCreates: [String: (plan: String, target: StructureTarget, engine: String)] = [:]
    private var mariaDBStructureBaselines: [String: StructureBaseline] = [:]
    private var mariaDBSignednessPlans: [String: StructurePlan] = [:]
    private var mariaDBDropTablePlans: [String: StructurePlan] = [:]
    private var mariaDBDropTableExecutions: [String: StructureApply] = [:]
    private var mariaDBAutoIncrementRemovalPlans: [String: StructurePlan] = [:]
    private var mariaDBAutoIncrementEnablePlans: [String: StructurePlan] = [:]
    private var mariaDBAutoIncrementEnableExecutions: [String: MariaDBTableRebuildReceipt] = [:]
    private var mariaDBAutoIncrementRemovalExecutions: [String: (invocation: StructureApply, target: StructureTarget)] = [:]
    private var mariaDBNativeStorageAppendOwners: Set<String> = []
    private var mariaDBNativeStorageAppendPlans: [String: (plan: StructurePlan, engine: String, column: String)] = [:]
    private var mariaDBNativeStorageAppendExecutions: [String: MariaDBNativeStorageAppendReceipt] = [:]
    private var physicalStructureSupported = false
    private var mariaDBRangeTailSupported = false
    private var mariaDBRangeTailDropSupported = false
    private var mariaDBRangeTailSplitSupported = false
    private var mariaDBStorageConversionSupported = false
    private var mariaDBPhysicalOwners: Set<String> = []
    private var mariaDBStorageSources: [String: StructurePhysicalObject] = [:]
    private var mariaDBStoragePlans: [String: StructurePhysicalPlan] = [:]
    private var mariaDBStorageExecutions: [String: MariaDBStorageConversionReceipt] = [:]
    private var mariaDBFiniteRangeCreateSupported = false
    private var mariaDBFiniteRangeRemoveSupported = false
    private var mariaDBRangeTruncateSupported = false
    private var mariaDBRangeExchangeSupported = false
    private var mariaDBRangeInteriorDropSupported = false
    private var mariaDBHashResizeSupported = false
    private var mariaDBHashCreateSupported = false
    private var mariaDBListSupported = false
    private var mariaDBKeyCreateSupported = false
    private var mariaDBKeyResizeSupported = false
    private var mariaDBFiniteRangeLeases: [String: MariaDBFiniteRangeLease] = [:]
    // One admission bit per logical owner, independent of preview count or plan IDs.
    private var reconstructionSessions: [String: Bool] = [:]
    private var sessionEngines: [String: DatabaseEngine] = [:]
    private var sessionCapabilities: [String: Set<String>] = [:]
    // Physical loss retires active admission; retained status stays on its logical helper owner.
    private var retainedStructureCapabilities: [String: Set<String>] = [:]
    private var shuttingDown = false
    private var wasForced = false
    private var shutdownTask: Task<Shutdown, Never>?

    init(executableURL: URL = BackendClient.bundledExecutableURL(), arguments: [String] = [], environment: [String: String] = [:]) {
        self.executableURL = executableURL
        self.arguments = arguments
        self.environment = environment
    }

    nonisolated static func bundledExecutableURL(bundleURL: URL = Bundle.main.bundleURL) -> URL {
        bundleURL.appendingPathComponent("Contents/Helpers/dbeer-core", isDirectory: false)
    }

    func start() async throws {
        guard process == nil else { throw BackendTransportError(.alreadyStarted) }
        guard FileManager.default.isExecutableFile(atPath: executableURL.path) else {
            throw BackendTransportError(.missingExecutable)
        }

        let child = Process()
        let stdin = Pipe()
        let stdout = Pipe()
        let stderr = Pipe()
        child.executableURL = executableURL
        child.arguments = arguments
        if !environment.isEmpty {
            child.environment = ProcessInfo.processInfo.environment.merging(environment) { _, replacement in replacement }
        }
        child.standardInput = stdin
        child.standardOutput = stdout
        child.standardError = stderr
        child.terminationHandler = { [weak self] child in
            let status = child.terminationStatus
            Task { await self?.didExit(status: status) }
        }
        try child.run()
        process = child
        writer = PipeWriter(stdin.fileHandleForWriting)
        try? stdin.fileHandleForReading.close()
        try? stdout.fileHandleForWriting.close()
        try? stderr.fileHandleForWriting.close()
        let errorHandle = stderr.fileHandleForReading
        errorReader = Task.detached {
            await withCheckedContinuation { continuation in
                DispatchQueue(label: "dbeer.helper.stderr", qos: .utility).async {
                    defer { try? errorHandle.close() }
                    var count = 0
                    // Never retain or display diagnostics that could contain SQL
                    // or credentials. Blocking reads use dedicated GCD threads.
                    while let data = try? Self.readChunk(errorHandle), !data.isEmpty {
                        count += data.count
                    }
                    continuation.resume(returning: count)
                }
            }
        }
        let outputHandle = stdout.fileHandleForReading
        outputReader = Task.detached { [weak self] in
            await withCheckedContinuation { continuation in
                DispatchQueue(label: "dbeer.helper.stdout", qos: .utility).async { [weak self] in
                    defer {
                        try? outputHandle.close()
                        continuation.resume()
                    }
                    var framer = NDJSONFramer()
                    do {
                        while let bytes = try Self.readChunk(outputHandle), !bytes.isEmpty {
                            for frame in try framer.append(bytes) {
                                let reply = try NDJSONFramer.decode(frame)
                                // Only the dedicated reader thread waits. The
                                // actor remains free to cancel or kill the child
                                // while pipe backpressure bounds unread replies.
                                Self.deliver { [weak self] in await self?.receive(reply) }
                            }
                        }
                        try framer.finish()
                        Self.deliver { [weak self] in await self?.outputEnded() }
                    } catch {
                        let failure = (error as? BackendTransportError) ?? BackendTransportError(.invalidMessage)
                        Self.deliver { [weak self] in await self?.fail(failure) }
                    }
                }
            }
        }

        let deadline = Task { [weak self] in
            do { try await Task.sleep(for: .seconds(5)) } catch { return }
            await self?.handshakeExpired()
        }
        defer { deadline.cancel() }
        _ = try await send(.hello(), lifecycle: true)
        guard !shuttingDown else { throw BackendTransportError(.notReady) }
        ready = true
    }

    /// Returns the terminal reply. `query.started` is delivered separately;
    /// cancelling a SQL query uses an explicit cancel command, not Task.cancel.
    func supportsNativeCommands(sessionId: String) -> Bool {
        nativeCommandsSupported && nativeResultValuesSupported &&
            sessionCapabilities[sessionId]?.contains(NativeCommand.capability) == true &&
            sessionCapabilities[sessionId]?.contains(NativeValue.capability) == true
    }
    private func supportsPhysicalStructure(sessionId: String?, retainedStatus: Bool = false) -> Bool {
        physicalStructureSupported && sessionId.flatMap { retainedStatus ? retainedStructureCapabilities[$0] : sessionCapabilities[$0] }?.contains(structurePhysicalCapability) == true
    }
    func supportsMariaDBStorageConversion(sessionId: String, retainedStatus: Bool = false) -> Bool {
        guard mariaDBStorageConversionSupported, mariaDBPhysicalOwners.contains(sessionId),
              retainedStructureCapabilities[sessionId]?.contains(structureMariaDBStorageConversionCapability) == true else { return false }
        return retainedStatus || sessionCapabilities[sessionId]?.contains(structureMariaDBStorageConversionCapability) == true
    }

    private func mariaDBStorageInvocation(_ invocation: StructureApply?, session: String) -> MariaDBStorageConversionReceipt? {
        guard let invocation, let plan = mariaDBStoragePlans[session],
              invocation.planId.utf8.elementsEqual(plan.id.utf8), invocation.digest == plan.digest else { return nil }
        return .init(invocation: invocation, plan: plan)
    }

    private func admitMariaDBStorageCommand(_ command: BackendCommand) throws {
        guard let session = command.sessionId, let request = command.structure?.physical else { return }
        if request.mariaDBStorageConversion != nil {
            guard request.mariaDBStorageConversion == true, supportsMariaDBStorageConversion(sessionId: session) else {
                throw BackendRequestError.invalidCommand
            }
        }
        if let draft = request.draft, draft.intent.kind == "storageEngine",
           sessionEngines[session] == .mariadb || mariaDBPhysicalOwners.contains(session) {
            guard supportsMariaDBStorageConversion(sessionId: session),
                  mariaDBStorageSources[session]?.acceptsMariaDBStorageConversion(draft) == true else { throw BackendRequestError.invalidCommand }
        }
        if let apply = request.apply, command.type == "structure.physical.apply" {
            if mariaDBStoragePlans[session] != nil {
                guard supportsMariaDBStorageConversion(sessionId: session), mariaDBStorageInvocation(apply, session: session) != nil,
                      !pending.values.contains(where: { $0.command.sessionId == session && $0.command.type == command.type }) else {
                    throw BackendRequestError.invalidCommand
                }
            }
            if let previous = mariaDBStorageExecutions[session], apply.planId.utf8.elementsEqual(previous.invocation.planId.utf8) {
                throw BackendRequestError.invalidCommand
            }
        }
    }

    private func retireMariaDBStorageConversion(_ session: String) {
        mariaDBPhysicalOwners.remove(session)
        clearMariaDBStorageReview(session)
    }

    private func clearMariaDBStorageReview(_ session: String) {
        mariaDBStorageSources.removeValue(forKey: session)
        mariaDBStoragePlans.removeValue(forKey: session)
        mariaDBStorageExecutions.removeValue(forKey: session)
    }

    private func retainMariaDBStorageConversion(_ command: BackendCommand, reply: BackendMessage) {
        guard let session = command.sessionId, mariaDBPhysicalOwners.contains(session) else { return }
        switch command.type {
        case "structure.physical.inspect":
            mariaDBStorageSources[session] = reply.structure?.physical?.inspection?.mariaDBStorageConversionSource
        case "structure.physical.preview":
            if reply.type == "structure.physical.preview.result" {
                let plan = reply.structure?.physical?.plan
                mariaDBStoragePlans[session] = plan?.draft.intent.kind == "storageEngine" ? plan : nil
                mariaDBStorageExecutions.removeValue(forKey: session)
            }
        case "structure.physical.apply":
            let receipt = mariaDBStorageInvocation(command.structure?.physical?.apply, session: session)
            if reply.type == "structure.physical.apply.result" || reply.outcomeUnknown == true && receipt != nil {
                mariaDBStorageExecutions[session] = receipt
                mariaDBStoragePlans.removeValue(forKey: session)
            }
        case "structure.physical.close":
            if reply.type == "structure.physical.close.result" { clearMariaDBStorageReview(session) }
        default: break
        }
    }

    @inline(never)
    private func validateMariaDBStorageReply(_ physical: StructurePhysicalReply?, command: BackendCommand) throws {
        guard let physical, let session = command.sessionId else { return }
        let storageInspection = physical.inspection?.engine == "mariadb" && physical.inspection?.operations.contains("storageEngine") == true
        let storagePlan = physical.plan?.engine == "mariadb" && physical.plan?.draft.intent.kind == "storageEngine"
        if storageInspection || storagePlan {
            guard supportsMariaDBStorageConversion(sessionId: session) else { throw BackendTransportError(.invalidMessage) }
        }
        if storagePlan {
            guard physical.plan?.objects.first == mariaDBStorageSources[session],
                  physical.plan?.matchesMariaDBStorageConversion == true else { throw BackendTransportError(.invalidMessage) }
        }
        if mariaDBPhysicalOwners.contains(session), physical.draft?.intent.kind == "storageEngine", physical.outcome != nil {
            let applying = command.structure?.physical?.apply ?? pending.values.first(where: {
                $0.command.sessionId == session && $0.command.type == "structure.physical.apply"
            })?.command.structure?.physical?.apply
            let receipt = mariaDBStorageExecutions[session] ?? mariaDBStorageInvocation(applying, session: session)
            guard supportsMariaDBStorageConversion(sessionId: session, retainedStatus: command.type == "structure.physical.status"),
                  receipt?.matches(physical) == true else { throw BackendTransportError(.invalidMessage) }
        } else if command.type == "structure.physical.status" || command.type == "structure.physical.reconcile" {
            guard mariaDBStorageExecutions[session] == nil else { throw BackendTransportError(.invalidMessage) }
        }
    }

    func supportsMariaDBFiniteRangeCreate(sessionId: String, retainedStatus: Bool = false) -> Bool {
        guard mariaDBFiniteRangeCreateSupported,
              retainedStructureCapabilities[sessionId]?.contains(structureMariaDBFiniteRangeCreateCapability) == true else { return false }
        return supportsPhysicalStructure(sessionId: sessionId, retainedStatus: retainedStatus) &&
            (retainedStatus || sessionEngines[sessionId] == .mariadb)
    }
    func supportsMariaDBFiniteRangeRemove(sessionId: String, retainedStatus: Bool = false) -> Bool {
        guard mariaDBFiniteRangeRemoveSupported,
              retainedStructureCapabilities[sessionId]?.contains(structureMariaDBFiniteRangeRemoveCapability) == true else { return false }
        return supportsPhysicalStructure(sessionId: sessionId, retainedStatus: retainedStatus) &&
            (retainedStatus || sessionEngines[sessionId] == .mariadb)
    }

    func supportsMariaDBRangeTruncate(sessionId: String, retainedStatus: Bool = false) -> Bool {
        guard mariaDBRangeTruncateSupported,
              retainedStructureCapabilities[sessionId]?.contains(structureMariaDBRangeTruncateCapability) == true else { return false }
        return supportsPhysicalStructure(sessionId: sessionId, retainedStatus: retainedStatus) &&
            (retainedStatus || sessionEngines[sessionId] == .mariadb)
    }

    func supportsMariaDBRangeExchange(sessionId: String, retainedStatus: Bool = false) -> Bool {
        guard mariaDBRangeExchangeSupported,
              retainedStructureCapabilities[sessionId]?.contains(structureMariaDBRangeExchangeCapability) == true else { return false }
        return supportsPhysicalStructure(sessionId: sessionId, retainedStatus: retainedStatus) &&
            (retainedStatus || sessionEngines[sessionId] == .mariadb)
    }

    func supportsMariaDBRangeInteriorDrop(sessionId: String, retainedStatus: Bool = false) -> Bool {
        guard mariaDBRangeInteriorDropSupported,
              retainedStructureCapabilities[sessionId]?.contains(structureMariaDBRangeInteriorDropCapability) == true else { return false }
        return supportsPhysicalStructure(sessionId: sessionId, retainedStatus: retainedStatus) &&
            (retainedStatus || sessionEngines[sessionId] == .mariadb)
    }

    func supportsMariaDBHashResize(sessionId: String, retainedStatus: Bool = false) -> Bool {
        guard mariaDBHashResizeSupported,
              retainedStructureCapabilities[sessionId]?.contains(structureMariaDBHashResizeCapability) == true else { return false }
        return supportsPhysicalStructure(sessionId: sessionId, retainedStatus: retainedStatus) &&
            (retainedStatus || sessionEngines[sessionId] == .mariadb)
    }

    func supportsMariaDBHashCreate(sessionId: String, retainedStatus: Bool = false) -> Bool {
        guard mariaDBHashCreateSupported,
              retainedStructureCapabilities[sessionId]?.contains(structureMariaDBHashCreateCapability) == true else { return false }
        return supportsPhysicalStructure(sessionId: sessionId, retainedStatus: retainedStatus) &&
            (retainedStatus || sessionEngines[sessionId] == .mariadb)
    }

    func supportsMariaDBList(sessionId: String, retainedStatus: Bool = false) -> Bool {
        guard mariaDBListSupported,
              retainedStructureCapabilities[sessionId]?.contains(structureMariaDBListCapability) == true else { return false }
        return supportsPhysicalStructure(sessionId: sessionId, retainedStatus: retainedStatus) &&
            (retainedStatus || sessionEngines[sessionId] == .mariadb)
    }

    func supportsMariaDBKeyCreate(sessionId: String, retainedStatus: Bool = false) -> Bool {
        guard mariaDBKeyCreateSupported,
              retainedStructureCapabilities[sessionId]?.contains(structureMariaDBKeyCreateCapability) == true else { return false }
        return supportsPhysicalStructure(sessionId: sessionId, retainedStatus: retainedStatus) &&
            (retainedStatus || sessionEngines[sessionId] == .mariadb)
    }

    func supportsMariaDBKeyResize(sessionId: String, retainedStatus: Bool = false) -> Bool {
        guard mariaDBKeyResizeSupported,
              retainedStructureCapabilities[sessionId]?.contains(structureMariaDBKeyResizeCapability) == true else { return false }
        return supportsPhysicalStructure(sessionId: sessionId, retainedStatus: retainedStatus) &&
            (retainedStatus || sessionEngines[sessionId] == .mariadb)
    }

    private func supportsMariaDBFiniteRangeScope(_ intent: StructurePhysicalIntent, session: String, retained: Bool = false) -> Bool {
        switch intent.kind {
        case structureMariaDBFiniteRangeCreateOperation: supportsMariaDBFiniteRangeCreate(sessionId: session, retainedStatus: retained)
        case structureMariaDBFiniteRangeRemoveOperation: supportsMariaDBFiniteRangeRemove(sessionId: session, retainedStatus: retained)
        case structureMariaDBRangeTruncateOperation: supportsMariaDBRangeTruncate(sessionId: session, retainedStatus: retained)
        case structureMariaDBRangeExchangeOperation: supportsMariaDBRangeExchange(sessionId: session, retainedStatus: retained)
        case structureMariaDBRangeInteriorDropOperation: supportsMariaDBRangeInteriorDrop(sessionId: session, retainedStatus: retained)
        case structureMariaDBHashResizeOperation: supportsMariaDBHashResize(sessionId: session, retainedStatus: retained)
        case structureMariaDBHashCreateOperation: supportsMariaDBHashCreate(sessionId: session, retainedStatus: retained)
        case structureMariaDBListCreateOperation, structureMariaDBListAppendOperation: supportsMariaDBList(sessionId: session, retainedStatus: retained)
        case structureMariaDBKeyCreateOperation: supportsMariaDBKeyCreate(sessionId: session, retainedStatus: retained)
        case structureMariaDBKeyResizeOperation: supportsMariaDBKeyResize(sessionId: session, retainedStatus: retained)
        default: false
        }
    }
    func supportsMariaDBRangeTailDrop(sessionId: String, retainedStatus: Bool = false) -> Bool {
        guard mariaDBRangeTailDropSupported else { return false }
        if retainedStatus { return retainedStructureCapabilities[sessionId]?.contains(structureMariaDBRangeTailDropCapability) == true }
        return sessionEngines[sessionId] == .mariadb && sessionCapabilities[sessionId]?.contains(structureMariaDBRangeTailDropCapability) == true
    }

    func supportsMariaDBRangeTailSplit(sessionId: String, retainedStatus: Bool = false) -> Bool {
        guard mariaDBRangeTailSplitSupported else { return false }
        if retainedStatus { return retainedStructureCapabilities[sessionId]?.contains(structureMariaDBRangeTailSplitCapability) == true }
        return sessionEngines[sessionId] == .mariadb && sessionCapabilities[sessionId]?.contains(structureMariaDBRangeTailSplitCapability) == true
    }
    func supportsMariaDBRangeTail(sessionId: String, retainedStatus: Bool = false) -> Bool {
        guard mariaDBRangeTailSupported else { return false }
        if retainedStatus { return retainedStructureCapabilities[sessionId]?.contains(structureMariaDBRangeTailCapability) == true }
        return sessionEngines[sessionId] == .mariadb && sessionCapabilities[sessionId]?.contains(structureMariaDBRangeTailCapability) == true
    }
    private func supportsMigrations(sessionId: String?, retainedStatus: Bool = false) -> Bool {
        guard let sessionId else { return false }
        if duckDBAtomicCreateMigrationOwners[sessionId] != nil {
            return retainedStatus || sessionEngines[sessionId] == .duckdb
        }
        let capabilities = retainedStatus ? retainedStructureCapabilities[sessionId] : sessionCapabilities[sessionId]
        return migrationsSupported && capabilities?.contains(structureMigrationsCapability) == true
    }
    private func supportsMariaDBMigrationCreate(sessionId: String?) -> Bool {
        guard mariaDBMigrationCreateSupported, let sessionId, sessionEngines[sessionId] == .mariadb else { return false }
        return retainedStructureCapabilities[sessionId]?.contains(structureMariaDBMigrationCreateCapability) == true
    }
    private func supportsMariaDBOrdinaryMigration(sessionId: String?, retainedStatus: Bool = false) -> Bool {
        guard mariaDBOrdinaryMigrationSupported, let sessionId,
              retainedStructureCapabilities[sessionId]?.contains(structureMariaDBOrdinaryMigrationCapability) == true else { return false }
        return retainedStatus || sessionEngines[sessionId] == .mariadb
    }
    private func supportsMariaDBSupportingIndexMigration(sessionId: String?, retainedStatus: Bool = false) -> Bool {
        guard mariaDBSupportingIndexMigrationSupported, let sessionId,
              retainedStructureCapabilities[sessionId]?.contains(structureMariaDBSupportingIndexMigrationCapability) == true else { return false }
        return retainedStatus || sessionEngines[sessionId] == .mariadb
    }
    private func supportsIndexAuthoring(sessionId: String?, retainedStatus: Bool = false) -> Bool {
        indexAuthoringSupported && sessionId.flatMap { retainedStatus ? retainedStructureCapabilities[$0] : sessionCapabilities[$0] }?.contains("tableStructureIndexAuthoringV1") == true
    }
    private func supportsDestructiveStructure(sessionId: String?, retainedStatus: Bool = false) -> Bool {
        destructiveStructureSupported && sessionId.flatMap { retainedStatus ? retainedStructureCapabilities[$0] : sessionCapabilities[$0] }?.contains("tableStructureDestructiveV1") == true
    }
    private func admitsMariaDBColumnDrop(_ command: BackendCommand) -> Bool {
        guard command.type == "structure.preview", let session = command.sessionId, sessionEngines[session] == .mariadb,
              sessionCapabilities[session]?.contains(structureMariaDBDropColumnCapability) == true else { return false }
        return command.structure?.draft?.isMariaDBSingleColumnDrop == true
    }
    func supportsMariaDBDropTable(sessionId: String?, retainedStatus: Bool = false) -> Bool {
        guard mariaDBDropTableSupported, let sessionId else { return false }
        if retainedStatus { return retainedStructureCapabilities[sessionId]?.contains(structureMariaDBDropTableCapability) == true }
        return sessionEngines[sessionId] == .mariadb && sessionCapabilities[sessionId]?.contains(structureMariaDBDropTableCapability) == true
    }
    func supportsMariaDBNativeStorageAppend(sessionId: String?, retainedStatus: Bool = false) -> Bool {
        guard mariaDBNativeStorageAppendSupported, let sessionId,
              retainedStructureCapabilities[sessionId]?.contains(structureMariaDBNativeStorageAppendCapability) == true else { return false }
        return retainedStatus || sessionEngines[sessionId] == .mariadb && sessionCapabilities[sessionId]?.contains(structureMariaDBNativeStorageAppendCapability) == true
    }
    private func mariaDBNativeStorageAppendPreview(_ command: BackendCommand) -> StructureBaseline? {
        guard command.type == "structure.preview", let session = command.sessionId,
              supportsMariaDBNativeStorageAppend(sessionId: session), mariaDBNativeStorageAppendOwners.contains(session),
              let baseline = mariaDBStructureBaselines[session], command.structure?.baselineId?.utf8.elementsEqual(baseline.id.utf8) == true,
              let draft = command.structure?.draft, draft.allowDestructive == true, draft.mariaDBNativeStorageAppendColumn(in: baseline) != nil else { return nil }
        return baseline
    }
    private func mariaDBNativeStorageAppendApply(_ invocation: StructureApply?, sessionId: String?) -> MariaDBNativeStorageAppendReceipt? {
        guard let invocation, let sessionId, supportsMariaDBNativeStorageAppend(sessionId: sessionId),
              let review = mariaDBNativeStorageAppendPlans[sessionId], let baseline = mariaDBStructureBaselines[sessionId],
              invocation.planId.utf8.elementsEqual(review.plan.id.utf8), invocation.digest == review.plan.digest else { return nil }
        return .init(invocation: invocation, target: review.plan.target, engine: review.engine, columns: baseline.columns, addedColumn: review.column)
    }
    private func mariaDBDropTablePreview(_ command: BackendCommand) -> (StructureDraft, StructureBaseline)? {
        guard command.type == "structure.preview", let session = command.sessionId,
              supportsMariaDBDropTable(sessionId: session), let baseline = mariaDBStructureBaselines[session], baseline.admitsMariaDBDropTable,
              command.structure?.baselineId?.utf8.elementsEqual(baseline.id.utf8) == true,
              let draft = command.structure?.draft, draft.isMariaDBDropTable, draft.allowDestructive == true else { return nil }
        return (draft, baseline)
    }
    private func mariaDBDropTableApply(_ invocation: StructureApply?, sessionId: String?) -> StructureApply? {
        guard let invocation, let sessionId, supportsMariaDBDropTable(sessionId: sessionId),
              let plan = mariaDBDropTablePlans[sessionId], invocation.planId.utf8.elementsEqual(plan.id.utf8), invocation.digest == plan.digest else { return nil }
        return invocation
    }
    func supportsMariaDBAutoIncrementRemoval(sessionId: String?, retainedStatus: Bool = false) -> Bool {
        guard mariaDBAutoIncrementRemovalSupported, let sessionId else { return false }
        if retainedStatus { return retainedStructureCapabilities[sessionId]?.contains(structureMariaDBAutoIncrementRemovalCapability) == true }
        return sessionEngines[sessionId] == .mariadb && sessionCapabilities[sessionId]?.contains(structureMariaDBAutoIncrementRemovalCapability) == true
    }
    private func mariaDBAutoIncrementRemovalPreview(_ command: BackendCommand) -> (StructureDraft, StructureBaseline)? {
        guard command.type == "structure.preview", let sessionId = command.sessionId,
              supportsMariaDBAutoIncrementRemoval(sessionId: sessionId),
              let baseline = mariaDBStructureBaselines[sessionId], let draft = command.structure?.draft,
              command.structure?.baselineId?.utf8.elementsEqual(baseline.id.utf8) == true,
              draft.allowDestructive == true, draft.removesMariaDBAutoIncrement(in: baseline) else { return nil }
        return (draft, baseline)
    }
    private func mariaDBAutoIncrementRemovalApply(_ invocation: StructureApply?, sessionId: String?) -> (invocation: StructureApply, target: StructureTarget)? {
        guard let invocation, let sessionId, supportsMariaDBAutoIncrementRemoval(sessionId: sessionId),
              let plan = mariaDBAutoIncrementRemovalPlans[sessionId],
              invocation.planId.utf8.elementsEqual(plan.id.utf8), invocation.digest == plan.digest else { return nil }
        return (invocation, plan.target)
    }
    func supportsMariaDBAutoIncrementEnable(sessionId: String?, retainedStatus: Bool = false) -> Bool {
        guard mariaDBAutoIncrementEnableSupported, let sessionId,
              retainedStructureCapabilities[sessionId]?.contains(structureMariaDBAutoIncrementEnableCapability) == true else { return false }
        return retainedStatus || sessionEngines[sessionId] == .mariadb && sessionCapabilities[sessionId]?.contains(structureMariaDBAutoIncrementEnableCapability) == true
    }
    private func mariaDBAutoIncrementEnablePreview(_ command: BackendCommand) -> (StructureDraft, StructureBaseline)? {
        guard command.type == "structure.preview", let session = command.sessionId,
              supportsMariaDBAutoIncrementEnable(sessionId: session),
              let baseline = mariaDBStructureBaselines[session],
              command.structure?.baselineId?.utf8.elementsEqual(baseline.id.utf8) == true,
              let draft = command.structure?.draft, draft.allowDestructive == true,
              draft.enablesMariaDBAutoIncrement(in: baseline) else { return nil }
        return (draft, baseline)
    }
    private func mariaDBAutoIncrementEnableApply(_ invocation: StructureApply?, sessionId: String?) -> MariaDBTableRebuildReceipt? {
        guard let invocation, let sessionId, supportsMariaDBAutoIncrementEnable(sessionId: sessionId),
              let plan = mariaDBAutoIncrementEnablePlans[sessionId],
              invocation.planId.utf8.elementsEqual(plan.id.utf8), invocation.digest == plan.digest else { return nil }
        return .init(invocation: invocation, target: plan.target)
    }
    func supportsMariaDBVirtualExpression(sessionId: String?) -> Bool {
        guard mariaDBVirtualExpressionSupported, let sessionId else { return false }
        return sessionEngines[sessionId] == .mariadb && sessionCapabilities[sessionId]?.contains(structureMariaDBVirtualExpressionCapability) == true
    }
    private func mariaDBVirtualExpressionPreview(_ command: BackendCommand) -> (StructureDraft, StructureBaseline)? {
        guard command.type == "structure.preview", let session = command.sessionId,
              supportsMariaDBVirtualExpression(sessionId: session), let baseline = mariaDBStructureBaselines[session],
              command.structure?.baselineId?.utf8.elementsEqual(baseline.id.utf8) == true,
              let draft = command.structure?.draft, draft.mariaDBVirtualExpressionColumn(in: baseline) != nil else { return nil }
        return (draft, baseline)
    }
    func supportsMariaDBCollation(sessionId: String?) -> Bool {
        guard mariaDBCollationSupported, let sessionId else { return false }
        return sessionEngines[sessionId] == .mariadb && sessionCapabilities[sessionId]?.contains(structureMariaDBCollationCapability) == true
    }
    private func mariaDBCollationPreview(_ command: BackendCommand) -> (StructureDraft, StructureBaseline)? {
        guard command.type == "structure.preview", let session = command.sessionId,
              supportsMariaDBCollation(sessionId: session), let baseline = mariaDBStructureBaselines[session],
              command.structure?.baselineId?.utf8.elementsEqual(baseline.id.utf8) == true,
              let draft = command.structure?.draft, draft.allowDestructive == true,
              draft.mariaDBCollationColumn(in: baseline) != nil else { return nil }
        return (draft, baseline)
    }
    func supportsMariaDBIntegerNarrowing(sessionId: String?, retainedStatus: Bool = false) -> Bool {
        guard mariaDBIntegerNarrowingSupported, let sessionId,
              retainedStructureCapabilities[sessionId]?.contains(structureMariaDBIntegerNarrowingCapability) == true else { return false }
        return retainedStatus || sessionEngines[sessionId] == .mariadb && sessionCapabilities[sessionId]?.contains(structureMariaDBIntegerNarrowingCapability) == true
    }

    func supportsMariaDBCharset(sessionId: String?, retainedStatus: Bool = false) -> Bool {
        guard mariaDBCharsetSupported, let sessionId,
              retainedStructureCapabilities[sessionId]?.contains(structureMariaDBCharsetCapability) == true else { return false }
        return retainedStatus || sessionEngines[sessionId] == .mariadb && sessionCapabilities[sessionId]?.contains(structureMariaDBCharsetCapability) == true
    }

    func supportsMariaDBVarcharWiden(sessionId: String?, retainedStatus: Bool = false) -> Bool {
        guard mariaDBVarcharWidenSupported, let sessionId,
              retainedStructureCapabilities[sessionId]?.contains(structureMariaDBVarcharWidenCapability) == true else { return false }
        return retainedStatus || sessionEngines[sessionId] == .mariadb &&
            sessionCapabilities[sessionId]?.contains(structureMariaDBVarcharWidenCapability) == true
    }

    private func mariaDBVarcharWidenPreview(_ command: BackendCommand) -> (StructureDraft, StructureBaseline)? {
        guard command.type == "structure.preview", let session = command.sessionId,
              supportsMariaDBVarcharWiden(sessionId: session), let draft = command.structure?.draft,
              let baseline = mariaDBStructureBaselines[session], command.structure?.baselineId == baseline.id,
              draft.mariaDBVarcharWidenColumn(in: baseline) != nil else { return nil }
        return (draft, baseline)
    }

    private func mariaDBVarcharWidenApply(_ invocation: StructureApply?, sessionId: String?) -> MariaDBVarcharWidenReceipt? {
        guard let sessionId, supportsMariaDBVarcharWiden(sessionId: sessionId), let invocation,
              let reviewed = mariaDBVarcharWidenPlans[sessionId], let baseline = mariaDBStructureBaselines[sessionId],
              invocation.planId.utf8.elementsEqual(reviewed.plan.id.utf8), invocation.digest == reviewed.plan.digest else { return nil }
        return MariaDBVarcharWidenReceipt(invocation: invocation, baseline: baseline, change: reviewed.change)
    }

    @inline(never)
    private func admitMariaDBVarcharWidenCommand(_ command: inout BackendCommand) throws {
        if let opted = command.structure?.observeMariaDBVarcharWiden {
            guard opted, command.type == "structure.load", command.structure?.target?.create == false,
                  command.structure?.target?.reconcile != true, supportsMariaDBVarcharWiden(sessionId: command.sessionId) else {
                throw BackendRequestError.invalidCommand
            }
            command.structure?.target?.reconcile = nil
        }
        if command.structure?.draft?.mariaDBVarcharWiden == true, mariaDBVarcharWidenPreview(command) == nil {
            throw BackendRequestError.invalidCommand
        }
        if command.type == "structure.apply", let session = command.sessionId {
            if mariaDBVarcharWidenPlans[session] != nil, mariaDBVarcharWidenApply(command.structure?.apply, sessionId: session) == nil {
                throw BackendRequestError.invalidCommand
            }
            if let retained = mariaDBVarcharWidenExecutions[session],
               command.structure?.apply?.planId.utf8.elementsEqual(retained.receipt.invocation.planId.utf8) == true {
                throw BackendRequestError.invalidCommand
            }
        }
    }

    func supportsMariaDBVarcharNarrowing(sessionId: String?, retainedStatus: Bool = false) -> Bool {
        guard mariaDBVarcharNarrowingSupported, let sessionId,
              retainedStructureCapabilities[sessionId]?.contains(structureMariaDBVarcharNarrowingCapability) == true else { return false }
        return retainedStatus || sessionEngines[sessionId] == .mariadb &&
            sessionCapabilities[sessionId]?.contains(structureMariaDBVarcharNarrowingCapability) == true
    }

    func supportsMariaDBDecimalNarrowing(sessionId: String?, retainedStatus: Bool = false) -> Bool {
        guard mariaDBDecimalNarrowingSupported, let sessionId,
              retainedStructureCapabilities[sessionId]?.contains(structureMariaDBDecimalNarrowingCapability) == true else { return false }
        return retainedStatus || sessionEngines[sessionId] == .mariadb &&
            sessionCapabilities[sessionId]?.contains(structureMariaDBDecimalNarrowingCapability) == true
    }

    private func mariaDBColumnConversionPreview(_ command: BackendCommand) -> (StructureDraft, StructureBaseline)? {
        guard command.type == "structure.preview", let session = command.sessionId,
              let baseline = mariaDBStructureBaselines[session], command.structure?.baselineId?.utf8.elementsEqual(baseline.id.utf8) == true,
              let draft = command.structure?.draft, draft.allowDestructive == true else { return nil }
        if draft.mariaDBDecimalNarrowing {
            guard supportsMariaDBDecimalNarrowing(sessionId: session), draft.mariaDBDecimalNarrowingColumn(in: baseline) != nil else { return nil }
            return (draft, baseline)
        }
        if draft.mariaDBVarcharNarrowing {
            guard supportsMariaDBVarcharNarrowing(sessionId: session), draft.mariaDBVarcharNarrowingColumn(in: baseline) != nil else { return nil }
            return (draft, baseline)
        }
        guard supportsMariaDBIntegerNarrowing(sessionId: session) && draft.mariaDBIntegerNarrowingColumn(in: baseline) != nil ||
              supportsMariaDBCharset(sessionId: session) && draft.mariaDBCharsetColumn(in: baseline) != nil else { return nil }
        return (draft, baseline)
    }

    private func mariaDBColumnConversionInvocation(_ invocation: StructureApply?, sessionId: String?) -> MariaDBColumnConversionReceipt? {
        guard let invocation, let sessionId,
              let reviewed = mariaDBColumnConversionPlans[sessionId], let baseline = mariaDBStructureBaselines[sessionId],
              invocation.planId.utf8.elementsEqual(reviewed.plan.id.utf8), invocation.digest == reviewed.plan.digest else { return nil }
        switch reviewed.checkID {
        case mariaDBCharsetCheckID:
            guard supportsMariaDBCharset(sessionId: sessionId) else { return nil }
        case mariaDBDecimalNarrowingCheckID:
            guard supportsMariaDBDecimalNarrowing(sessionId: sessionId) else { return nil }
        case mariaDBVarcharNarrowingCheckID:
            guard supportsMariaDBVarcharNarrowing(sessionId: sessionId) else { return nil }
        case mariaDBIntegerNarrowingCheckID:
            guard supportsMariaDBIntegerNarrowing(sessionId: sessionId) else { return nil }
        default: return nil
        }
        return .init(invocation: invocation, baseline: baseline, column: reviewed.column, checkID: reviewed.checkID,
                     targetType: reviewed.targetType)
    }

    private func supportsMariaDBSignedness(sessionId: String?, retainedStatus: Bool = false) -> Bool {
        guard mariaDBSignednessSupported, let sessionId else { return false }
        if retainedStatus { return retainedStructureCapabilities[sessionId]?.contains(structureMariaDBSignednessCapability) == true }
        return sessionEngines[sessionId] == .mariadb && sessionCapabilities[sessionId]?.contains(structureMariaDBSignednessCapability) == true
    }
    private func mariaDBSignednessPreview(_ command: BackendCommand) -> (StructureDraft, StructureBaseline)? {
        guard command.type == "structure.preview", let session = command.sessionId,
              supportsMariaDBSignedness(sessionId: session), let baseline = mariaDBStructureBaselines[session],
              command.structure?.baselineId?.utf8.elementsEqual(baseline.id.utf8) == true,
              let draft = command.structure?.draft, draft.allowDestructive == true, draft.mariaDBSignednessColumn(in: baseline) != nil else { return nil }
        return (draft, baseline)
    }
    private func admitsMariaDBSignednessValidation(_ invocation: StructureApply?, sessionId: String?) -> Bool {
        guard let invocation, let sessionId, supportsMariaDBSignedness(sessionId: sessionId),
              let plan = mariaDBSignednessPlans[sessionId] else { return false }
        return invocation.planId.utf8.elementsEqual(plan.id.utf8) && invocation.digest == plan.digest
    }
    func supportsMariaDBStoredAppend(sessionId: String?) -> Bool {
        guard let sessionId, sessionEngines[sessionId] == .mariadb else { return false }
        return retainedStructureCapabilities[sessionId]?.contains(structureMariaDBStoredAppendCapability) == true
    }

    func supportsMariaDBTimestampHistoryAppend(sessionId: String?, retainedStatus: Bool = false) -> Bool {
        guard mariaDBTimestampHistoryAppendSupported, let sessionId,
              retainedStructureCapabilities[sessionId]?.contains(structureMariaDBTimestampHistoryAppendCapability) == true else { return false }
        return retainedStatus || sessionEngines[sessionId] == .mariadb
    }

    private func mariaDBTimestampHistoryAppendPreview(_ command: BackendCommand) -> (StructureDraft, StructureBaseline)? {
        guard command.type == "structure.preview", let session = command.sessionId,
              supportsMariaDBTimestampHistoryAppend(sessionId: session), let baseline = mariaDBStructureBaselines[session],
              command.structure?.baselineId?.utf8.elementsEqual(baseline.id.utf8) == true,
              let draft = command.structure?.draft, draft.mariaDBTimestampHistoryAppendColumn(in: baseline) != nil else { return nil }
        return (draft, baseline)
    }

    private func mariaDBTimestampHistoryAppendApply(_ invocation: StructureApply?, sessionId: String?) -> MariaDBTimestampHistoryAppendReceipt? {
        guard let invocation, let sessionId, let (plan, column) = mariaDBTimestampHistoryAppendPlans[sessionId],
              let baseline = mariaDBStructureBaselines[sessionId], invocation.planId.utf8.elementsEqual(plan.id.utf8),
              invocation.digest == plan.digest else { return nil }
        return .init(invocation: invocation, baseline: baseline, column: column)
    }

    func supportsMariaDBTimestampHistory(sessionId: String?, retainedStatus: Bool = false) -> Bool {
        guard mariaDBTimestampHistorySupported, let sessionId,
              retainedStructureCapabilities[sessionId]?.contains(structureMariaDBTimestampHistoryCapability) == true else { return false }
        return retainedStatus || sessionEngines[sessionId] == .mariadb
    }

    private func mariaDBTimestampHistoryPreview(_ command: BackendCommand) -> (StructureDraft, StructureBaseline)? {
        guard command.type == "structure.preview", let session = command.sessionId,
              supportsMariaDBTimestampHistory(sessionId: session), let baseline = mariaDBStructureBaselines[session],
              baseline.target.create, baseline.advanced == nil, baseline.columns.isEmpty,
              command.structure?.baselineId?.utf8.elementsEqual(baseline.id.utf8) == true,
              let draft = command.structure?.draft, draft.hasMariaDBTimestampHistoryShape else { return nil }
        return (draft, baseline)
    }

    private func mariaDBTimestampHistoryApply(_ invocation: StructureApply?, sessionId: String?) -> MariaDBTimestampHistoryReceipt? {
        guard let invocation, let sessionId, let (plan, draft) = mariaDBTimestampHistoryPlans[sessionId],
              invocation.planId.utf8.elementsEqual(plan.id.utf8), invocation.digest == plan.digest else { return nil }
        if let retained = mariaDBTimestampHistoryExecutions[sessionId], retained.invocation == invocation { return retained }
        return MariaDBTimestampHistoryReceipt(invocation: invocation, target: plan.target, draft: draft)
    }

    func supportsMariaDBExplicitCreate(sessionId: String, retainedStatus: Bool = false) -> Bool {
        guard mariaDBExplicitCreateSupported else { return false }
        if retainedStatus { return retainedStructureCapabilities[sessionId]?.contains(structureMariaDBExplicitCreateEngineCapability) == true }
        return sessionEngines[sessionId] == .mariadb && sessionCapabilities[sessionId]?.contains(structureMariaDBExplicitCreateEngineCapability) == true
    }
    private func supportsMariaDBBackfill(sessionId: String?, retainedStatus: Bool = false) -> Bool {
        guard let sessionId else { return false }
        if retainedStatus { return retainedStructureCapabilities[sessionId]?.contains(structureMariaDBRequiredBackfillCapability) == true }
        return sessionEngines[sessionId] == .mariadb && sessionCapabilities[sessionId]?.contains(structureMariaDBRequiredBackfillCapability) == true
    }
    func supportsMariaDBNumericReorder(sessionId: String, retainedStatus: Bool = false) -> Bool {
        guard mariaDBNumericReorderSupported else { return false }
        if retainedStatus { return retainedStructureCapabilities[sessionId]?.contains(structureMariaDBNumericReorderCapability) == true }
        return sessionEngines[sessionId] == .mariadb && sessionCapabilities[sessionId]?.contains(structureMariaDBNumericReorderCapability) == true
    }
    private func mariaDBNumericReorderPreview(_ command: BackendCommand) -> (StructureDraft, StructureBaseline)? {
        guard command.type == "structure.preview", let session = command.sessionId, supportsMariaDBNumericReorder(sessionId: session),
              let baseline = mariaDBStructureBaselines[session], command.structure?.baselineId?.utf8.elementsEqual(baseline.id.utf8) == true,
              let draft = command.structure?.draft, draft.allowDestructive == true, !draft.mariaDBNumericMoves(in: baseline).isEmpty else { return nil }
        return (draft, baseline)
    }
    func supportsMariaDBMixedRebuild(sessionId: String?, retainedStatus: Bool = false) -> Bool {
        guard mariaDBMixedRebuildSupported, let sessionId,
              retainedStructureCapabilities[sessionId]?.contains(structureMariaDBMixedRebuildCapability) == true else { return false }
        return retainedStatus || sessionEngines[sessionId] == .mariadb &&
            sessionCapabilities[sessionId]?.contains(structureMariaDBMixedRebuildCapability) == true
    }

    func supportsMariaDBMixedReorder(sessionId: String) -> Bool {
        mariaDBMixedReorderSupported && supportsMariaDBMixedRebuild(sessionId: sessionId) &&
            sessionCapabilities[sessionId]?.contains(structureMariaDBMixedReorderCapability) == true
    }

    private func mariaDBMixedRebuildPreview(_ command: BackendCommand) -> (StructureDraft, StructureBaseline)? {
        guard command.type == "structure.preview", let session = command.sessionId, supportsMariaDBMixedRebuild(sessionId: session),
              let baseline = mariaDBStructureBaselines[session], baseline.admitsMariaDBMixedRebuild,
              command.structure?.baselineId?.utf8.elementsEqual(baseline.id.utf8) == true,
              let draft = command.structure?.draft, draft.hasMariaDBMixedRebuildShape else { return nil }
        if draft.isMariaDBMixedReorder {
            guard supportsMariaDBMixedReorder(sessionId: session), !draft.mariaDBMixedReorderMoves(in: baseline).isEmpty else { return nil }
        }
        return (draft, baseline)
    }

    private func mariaDBMixedRebuildApply(_ invocation: StructureApply?, sessionId: String?) -> MariaDBMixedRebuildReceipt? {
        guard let invocation, let sessionId, supportsMariaDBMixedRebuild(sessionId: sessionId),
              let pending = mariaDBMixedRebuildPlans[sessionId], let baseline = mariaDBStructureBaselines[sessionId],
              invocation.planId.utf8.elementsEqual(pending.plan.id.utf8), invocation.digest == pending.plan.digest else { return nil }
        return .init(invocation: invocation, baseline: baseline, columnOrder: pending.columnOrder)
    }

    @inline(never)
    private func admitMariaDBMixedRebuildCommand(_ command: inout BackendCommand) throws {
        if let opted = command.structure?.observeMariaDBMixedRebuild {
            guard opted, command.type == "structure.load", command.structure?.target?.create == false,
                  command.structure?.target?.reconcile != true, supportsMariaDBMixedRebuild(sessionId: command.sessionId) else {
                throw BackendRequestError.invalidCommand
            }
            command.structure?.target?.reconcile = nil
        }
        if command.structure?.draft?.mariaDBMixedRebuild == true, mariaDBMixedRebuildPreview(command) == nil {
            throw BackendRequestError.invalidCommand
        }
        if command.type == "structure.apply", let session = command.sessionId {
            if mariaDBMixedRebuildPlans[session] != nil, mariaDBMixedRebuildApply(command.structure?.apply, sessionId: session) == nil {
                throw BackendRequestError.invalidCommand
            }
            if let retained = mariaDBMixedRebuildExecutions[session],
               command.structure?.apply?.planId.utf8.elementsEqual(retained.receipt.invocation.planId.utf8) == true {
                throw BackendRequestError.invalidCommand
            }
        }
    }

    func supportsMariaDBNumericRebuild(sessionId: String?, retainedStatus: Bool = false) -> Bool {
        guard mariaDBNumericRebuildSupported, let sessionId else { return false }
        if retainedStatus { return retainedStructureCapabilities[sessionId]?.contains(structureMariaDBNumericRebuildCapability) == true }
        return sessionEngines[sessionId] == .mariadb && sessionCapabilities[sessionId]?.contains(structureMariaDBNumericRebuildCapability) == true
    }
    private func mariaDBNumericRebuildPreview(_ command: BackendCommand) -> (StructureDraft, StructureBaseline)? {
        guard command.type == "structure.preview", let session = command.sessionId, supportsMariaDBNumericRebuild(sessionId: session),
              let baseline = mariaDBStructureBaselines[session], baseline.admitsMariaDBNumericRebuild,
              command.structure?.baselineId?.utf8.elementsEqual(baseline.id.utf8) == true,
              let draft = command.structure?.draft, draft.hasMariaDBNumericRebuildShape else { return nil }
        return (draft, baseline)
    }
    private final class MariaDBTableRebuildReceipt {
        let invocation: StructureApply
        let target: StructureTarget

        init(invocation: StructureApply, target: StructureTarget) {
            self.invocation = invocation
            self.target = target
        }
    }

    private func mariaDBNumericRebuildApply(_ invocation: StructureApply?, sessionId: String?) -> MariaDBTableRebuildReceipt? {
        guard let invocation, let sessionId, supportsMariaDBNumericRebuild(sessionId: sessionId),
              let plan = mariaDBNumericRebuildPlans[sessionId],
              invocation.planId.utf8.elementsEqual(plan.id.utf8), invocation.digest == plan.digest else { return nil }
        return .init(invocation: invocation, target: plan.target)
    }
    private func supportsReconstruction(_ command: BackendCommand) -> Bool {
        if command.sessionId.flatMap({ duckDBStructureCreateOwners[$0]?.scope }) == .reconstruction { return true }
        let retainedStatus = command.type == "structure.status"
        if supportsFullReconstruction(sessionId: command.sessionId, retainedStatus: retainedStatus) { return true }
        if mariaDBNumericReorderPreview(command) != nil || mariaDBNumericRebuildPreview(command) != nil || mariaDBMixedRebuildPreview(command) != nil { return true }
        let supportsReorder = command.sessionId.map { supportsMariaDBNumericReorder(sessionId: $0, retainedStatus: retainedStatus) } == true
        let supportsBackfill = supportsMariaDBBackfill(sessionId: command.sessionId, retainedStatus: retainedStatus)
        switch command.type {
        case "structure.preview":
            guard supportsBackfill, let baseline = command.sessionId.flatMap({ mariaDBStructureBaselines[$0] }),
                  command.structure?.baselineId == baseline.id, !baseline.target.create, baseline.advanced == nil else { return false }
            return command.structure?.draft?.hasMariaDBRequiredBackfillShape == true
        case "structure.apply", "structure.status":
            let supportsRebuild = supportsMariaDBNumericRebuild(sessionId: command.sessionId, retainedStatus: retainedStatus) ||
                supportsMariaDBMixedRebuild(sessionId: command.sessionId, retainedStatus: retainedStatus)
            return (supportsReorder || supportsBackfill || supportsRebuild) && command.sessionId.flatMap { reconstructionSessions[$0] } == true
        default: return false
        }
    }
    private func supportsFullReconstruction(sessionId: String?, retainedStatus: Bool = false) -> Bool {
        reconstructionSupported && sessionId.flatMap { retainedStatus ? retainedStructureCapabilities[$0] : sessionCapabilities[$0] }?.contains("tableStructureReconstructionV1") == true
    }
    private func reconstructionOwnerIsKnown(_ sessionId: String?) -> Bool {
        sessionId.flatMap { reconstructionSessions[$0] } != nil
    }
    private func requiresReconstruction(_ command: BackendCommand) -> Bool {
        command.structure?.draft?.requiresReconstructionAuthoring == true ||
            command.sessionId.flatMap { reconstructionSessions[$0] } == true &&
                ["structure.apply", "structure.validate", "structure.status"].contains(command.type)
    }
    func supportsCapturedExport() -> Bool { capturedExportSupported }
    func supportsDuckDBRunToFile(sessionId: String? = nil, format: String = "json") -> Bool {
        guard duckDBRunToFileSupported && capturedExportSupported && nativeResultValuesSupported,
              format != "parquet" || duckDBParquetRunToFileSupported else { return false }
        guard let sessionId else { return true }
        let capabilities = sessionCapabilities[sessionId] ?? []
        return sessionEngines[sessionId] == .duckdb && sessionTuningTransaction[sessionId] == .idle &&
            capabilities.isSuperset(of: [duckDBReadOnlyCapability, DuckDBRunToFileAdmission.capability, NativeValue.capability]) &&
            (format != "parquet" || capabilities.contains(DuckDBRunToFileAdmission.parquetCapability))
    }
    func supportsInsertFormatting() -> Bool { insertFormattingSupported }
    func supportsResultComparison() -> Bool { resultComparisonSupported }
    func supportsTuning() -> Bool { tuningSupported }
    func supportsExplainDML() -> Bool { explainDMLSupported }
    func supportsExplainMetrics() -> Bool { explainMetricsSupported }
    func supportsExplainOptions() -> Bool { explainOptionsSupported }
    func supportsExplainParameters() -> Bool { explainParametersSupported }
    func supportsDuckDBExplain(sessionId: String) -> Bool {
        duckDBExplainSupported && sessionDuckDBExplainSupport[sessionId] != nil && sessionTuningTransaction[sessionId] == .idle
    }
    func supportsDuckDBRawExplain(sessionId: String, format: DuckDBRawExplainFormat) -> Bool {
        guard duckDBRawExplainFormatsSupported, supportsDuckDBExplain(sessionId: sessionId),
              let capabilities = sessionCapabilities[sessionId],
              DuckDBExplainAdmission.canUseRawFormat(format, capabilities: capabilities) else { return false }
        return !format.requiresAdditionalCapability || duckDBAdditionalRawExplainFormatsSupported
    }
    func supportsDuckDBWorkingCopyExplain(sessionId: String, statement: DuckDBWorkingCopyStatement? = nil,
                                         parameters: [QueryParameterBinding]? = nil) -> Bool {
        guard duckDBWorkingCopyExplainSupported, supportsDuckDBExplain(sessionId: sessionId),
              let capabilities = sessionCapabilities[sessionId],
              capabilities.contains(DuckDBExplainAdmission.workingCopyCapability) else { return false }
        guard let statement else { return parameters == nil }
        return DuckDBExplainAdmission.canUseWorkingCopy(statement, capabilities: capabilities, parameters: parameters) &&
            (parameters == nil || supportsDuckDBExplainParameters(sessionId: sessionId, parameters: parameters))
    }
    func supportsDuckDBExplainParameters(sessionId: String, parameters: [QueryParameterBinding]? = nil) -> Bool {
        explainParametersSupported && supportsDuckDBQueryParameters(sessionId: sessionId, parameters: parameters) &&
            supportsDuckDBExplain(sessionId: sessionId) &&
            sessionCapabilities[sessionId]?.contains(DuckDBQueryParameters.explainCapability) == true
    }
    func supportsEngineDiagnostics() -> Bool { engineDiagnosticsSupported }
    func supportsQueryParameters() -> Bool { queryParametersSupported }
    func supportsDuckDBScalarParameters() -> Bool {
        duckDBReadOnlySupported && queryParametersSupported && duckDBExactParametersSupported && duckDBScalarParametersSupported
    }
    func supportsDuckDBQueryParameters(sessionId: String, parameters: [QueryParameterBinding]? = nil) -> Bool {
        let capabilities = sessionCapabilities[sessionId] ?? []
        if let parameters, DuckDBQueryParameters.needsScalarOwner(parameters) {
            guard supportsDuckDBScalarParameters(), capabilities.contains(DuckDBQueryParameters.scalarCapability) else { return false }
        }
        if parameters?.contains(where: { $0.type.duckDBExtendedType != nil }) == true {
            guard duckDBExactParametersSupported && capabilities.contains(DuckDBQueryParameters.exactCapability) else { return false }
        }
        return queryParametersSupported && sessionEngines[sessionId] == .duckdb && sessionTuningTransaction[sessionId] == .idle &&
            capabilities.isSuperset(of: [duckDBReadOnlyCapability, DuckDBQueryParameters.queryCapability])
    }
    func supportsTableImport() -> Bool { tableImportSupported }
    func supportsSessionMonitor() -> Bool { sessionMonitorSupported }
    func supportsSchemaObservation() -> Bool { schemaObservationSupported }
    func supportsDuckDBSearchMatchOpen() -> Bool { duckDBValueSearchSupported && duckDBSearchMatchOpenSupported }
    func supportsDuckDBSearchPredicates() -> Bool { supportsDuckDBSearchScalarMatches() && duckDBSearchPredicatesSupported }
    func supportsDuckDBSearchPreview() -> Bool { supportsDuckDBSearchRelations() && duckDBSearchPreviewSupported }
    func supportsDuckDBSearchRelations() -> Bool { supportsDuckDBSearchPredicates() && duckDBSearchRelationsSupported }
    func supportsDuckDBOperations() -> Bool { duckDBReadOnlySupported && duckDBOperationSupportEnabled }
    func supportsDuckDBSearchScalarMatches() -> Bool { supportsDuckDBSearchMatchOpen() && duckDBSearchScalarMatchesSupported }

    func supportsDuckDBSchemaWatch() -> Bool { schemaObservationSupported && duckDBSchemaWatchSupported }
    func supportsDuckDBSchemaPlans() -> Bool {
        synchronizationPlanSupported && duckDBSchemaComparisonSupported && duckDBSchemaCreatePlanSupported
    }
    func supportsDatabaseTools() -> Bool { databaseToolsSupported }
    func supportsDataTransfer() -> Bool { dataTransferSupported }
    func supportsDuckDBTransferBooleanTarget() -> Bool { duckDBTransferBooleanTargetSupported }
    func supportsDuckDBTransferScalars() -> Bool { duckDBTransferScalarsSupported }
    func supportsDuckDBDataComparisonExtended() -> Bool { duckDBDataComparisonExtendedSupported }
    func supportsDuckDBDataComparisonScalarKeys() -> Bool { duckDBDataComparisonScalarKeysSupported }

    /// Check on the transport actor immediately before writing a cancel frame.
    /// A retired capture cannot cancel a later query or invalidate its grant.
    func cancelPendingCapture(sessionID: String, queryID: String) async {
        guard pending.values.contains(where: { $0.command.type == "explain.run" &&
            $0.command.sessionId == sessionID && $0.command.queryId == queryID }) else { return }
        _ = try? await request(.cancel(sessionId: sessionID, queryId: queryID))
    }

    /// A late assessment is retired only while it is still this owner's latest
    /// operation. A newer operation has already retired it at the helper.
    func discardAssessmentIfCurrent(_ reply: BackendMessage) async {
        guard reply.type == "operation.assessment", let session = reply.sessionId, let query = reply.queryId,
              currentAssessmentRequests[session] == reply.requestId else { return }
        currentAssessmentRequests.removeValue(forKey: session)
        _ = try? await request(.cancel(sessionId: session, queryId: query))
    }

    func request(_ command: BackendCommand, captureAdmission: ExplainCollectorAdmission? = nil,
                 onEvent: (@Sendable (BackendMessage) -> Void)? = nil) async throws -> BackendMessage {
        if command.duckdbOperationSupport != nil {
            guard supportsDuckDBOperations(), DuckDBOperationSupport.admits(command) else { throw BackendRequestError.invalidCommand }
        }
        if let connection = command.connection, connection.duckdbScalarParameters != nil {
            guard supportsDuckDBScalarParameters(), connection.hasValidNativeFields,
                  command == BackendCommand(type: "connect", requestId: command.requestId, connection: connection,
                                            duckdbOperationSupport: command.duckdbOperationSupport) else {
                throw BackendRequestError.invalidCommand
            }
        }
        if isDuckDBLogicalRestoreWorker || command.duckdbLogicalRestore != nil || DuckDBLogicalRestoreProtocol.isRestoreCommand(command.type) {
            guard isDuckDBLogicalRestoreWorker, duckDBLogicalRestorePhase != nil,
                  captureAdmission == nil, onEvent == nil else { throw BackendRequestError.invalidCommand }
            if Task.isCancelled { throw BackendRequestError.cancelledBeforeDispatch }
            try duckDBLogicalRestorePhase?.admit(command)
            return try await send(command)
        }
        if let inspection = command.structure?.migration?.duckDBInspection {
            guard duckDBStructureInspectionSupported, let session = command.sessionId, sessionEngines[session] == .duckdb,
                  (inspection.sequence != nil) == (duckDBStructureCreateOwners[session]?.scope == .sequenceCreate),
                  (inspection.duckDBEnum != nil) == (duckDBStructureCreateOwners[session]?.scope == .enumCreate),
                  inspection.includeViews != true || duckDBStructureInspectionViewsSupported && duckDBStructureCreateOwners[session]?.scope == .reconstruction,
                  inspection.includeMetadata != true || duckDBReconstructionMetadataSupported && duckDBARTExpressionSupported,
                  duckDBAtomicCreateMigrationOwners[session] != nil ||
                    (duckDBStructureCreateOwners[session] != nil && inspection.tables.count == 1) ||
                    (duckDBStructureCreateOwners[session]?.scope == .tableActions && inspection.tables.count == 2),
                  let query = command.queryId, BackendMessage.validID(query), inspection.valid,
                  captureAdmission == nil, onEvent == nil, !pending.values.contains(where: { $0.command.sessionId == session }),
                  command == .init(type: "structure.migration.reconcile", requestId: command.requestId,
                      sessionId: session, queryId: query, structure: .init(migration: .init(duckDBInspection: inspection))) else {
                throw BackendRequestError.invalidCommand
            }
            if Task.isCancelled { throw BackendRequestError.cancelledBeforeDispatch }
            return try await send(command)
        }
        if let session = command.sessionId {
            if duckDBAtomicCreateMigrationOwners[session] != nil {
                if !duckDBColumnDefinitionsSupported,
                   command.structure?.migration?.draft?.objects.contains(where: {
                       $0.target.create && DuckDBColumnDefinition.needed($0.draft)
                   }) == true { throw BackendRequestError.invalidCommand }
                guard captureAdmission == nil, onEvent == nil,
                      !pending.values.contains(where: { $0.command.sessionId == session }) ||
                        ["cancel", "structure.migration.status"].contains(command.type) else { throw BackendRequestError.invalidCommand }
                if Task.isCancelled { throw BackendRequestError.cancelledBeforeDispatch }
                try duckDBAtomicCreateMigrationOwners[session]?.admit(command, live: sessionEngines[session] == .duckdb)
                return try await send(command)
            }
            if let owner = duckDBStructureCreateOwners[session] {
                var command = command
                if owner.scope == .reconstruction, command.type == "structure.load", duckDBReconstructionViewsSupported {
                    guard command.structure?.observeDuckDBViews != false else { throw BackendRequestError.invalidCommand }
                    command.structure?.observeDuckDBViews = true
                } else if command.structure?.observeDuckDBViews != nil { throw BackendRequestError.invalidCommand }
                if owner.scope == .reconstruction, command.type == "structure.preview",
                   duckDBReconstructionChecksSupported, let draft = command.structure?.draft,
                   DuckDBReconstructionAdmission.canCheck(draft) {
                    guard command.structure?.duckDBReconstructionChecks != false else { throw BackendRequestError.invalidCommand }
                    command.structure?.duckDBReconstructionChecks = true
                } else if command.structure?.duckDBReconstructionChecks != nil { throw BackendRequestError.invalidCommand }
                if owner.scope == .artIndex, command.type == "structure.load", duckDBTuningTrialSupported {
                    guard command.structure?.observeDuckDBARTContent != false else { throw BackendRequestError.invalidCommand }
                    command.structure?.observeDuckDBARTContent = true
                } else if command.structure?.observeDuckDBARTContent != nil { throw BackendRequestError.invalidCommand }
                if owner.scope == .artIndex, !duckDBARTExpressionSupported,
                   command.structure?.draft?.requiresIndexAuthoring == true { throw BackendRequestError.invalidCommand }
                if owner.scope == .reconstruction, !duckDBReconstructionMetadataSupported,
                   let draft = command.structure?.draft, DuckDBReconstructionAdmission.needsMetadata(draft) {
                    throw BackendRequestError.invalidCommand
                }
                if owner.scope == .table, !duckDBColumnDefinitionsSupported, let draft = command.structure?.draft,
                   DuckDBColumnDefinition.needed(draft) { throw BackendRequestError.invalidCommand }
                guard captureAdmission == nil, onEvent == nil,
                      !pending.values.contains(where: { $0.command.sessionId == session }) || ["cancel", "structure.status"].contains(command.type) else {
                    throw BackendRequestError.invalidCommand
                }
                if Task.isCancelled { throw BackendRequestError.cancelledBeforeDispatch }
                try duckDBStructureCreateOwners[session]?.admit(command, live: sessionEngines[session] == .duckdb)
                return try await send(command)
            }
            if sessionEngines[session] == .duckdb &&
                (command.type.hasPrefix("structure.") || command.operations?.contains(where: { $0.type.hasPrefix("structure.") }) == true) {
                throw BackendRequestError.invalidCommand
            }
        }
        guard command.structure?.observeDuckDBViews == nil, command.structure?.duckDBReconstructionChecks == nil else { throw BackendRequestError.invalidCommand }
        if captureAdmission != nil {
            guard command.type == "explain.run" else { throw BackendRequestError.invalidCommand }
            try checkCaptureAdmission(captureAdmission)
        }
        var command = command
        try projectMariaDBDatabaseOptions(&command)
        try projectDuckDBSchemaObjects(&command)
        try admitMariaDBVarcharWidenCommand(&command)
        try admitMariaDBMixedRebuildCommand(&command)
        let observeMariaDBSignedness = StructureRequest.permitsMariaDBSignednessObservation(for: command.type) &&
            supportsMariaDBSignedness(sessionId: command.sessionId, retainedStatus: command.type == "structure.status")
        if let requested = command.structure?.observeMariaDBSignedness, !requested || !observeMariaDBSignedness {
            throw BackendRequestError.invalidCommand
        }
        if observeMariaDBSignedness { command.structure?.observeMariaDBSignedness = true }
        let observeMariaDBVirtualExpression = command.type == "structure.load" && command.structure?.target?.create == false &&
            supportsMariaDBVirtualExpression(sessionId: command.sessionId)
        if let requested = command.structure?.observeMariaDBVirtualExpression, !requested || !observeMariaDBVirtualExpression {
            throw BackendRequestError.invalidCommand
        }
        if observeMariaDBVirtualExpression { command.structure?.observeMariaDBVirtualExpression = true }

        let observeMariaDBAutoIncrementRemoval = command.type == "structure.load" && command.structure?.target?.create == false &&
            supportsMariaDBAutoIncrementRemoval(sessionId: command.sessionId)
        if let requested = command.structure?.observeMariaDBAutoIncrementRemoval, !requested || !observeMariaDBAutoIncrementRemoval {
            throw BackendRequestError.invalidCommand
        }
        if observeMariaDBAutoIncrementRemoval { command.structure?.observeMariaDBAutoIncrementRemoval = true }
        let observeMariaDBAutoIncrementEnable = command.type == "structure.load" && command.structure?.target?.create == false &&
            command.structure?.target?.reconcile != true && supportsMariaDBAutoIncrementEnable(sessionId: command.sessionId)
        if let requested = command.structure?.observeMariaDBAutoIncrementEnable, !requested || !observeMariaDBAutoIncrementEnable {
            throw BackendRequestError.invalidCommand
        }
        if observeMariaDBAutoIncrementEnable { command.structure?.observeMariaDBAutoIncrementEnable = true }
        let observeMariaDBCollation = command.type == "structure.load" && command.structure?.target?.create == false &&
            supportsMariaDBCollation(sessionId: command.sessionId)
        if let requested = command.structure?.observeMariaDBCollation, !requested || !observeMariaDBCollation {
            throw BackendRequestError.invalidCommand
        }
        if observeMariaDBCollation { command.structure?.observeMariaDBCollation = true }
        if let opted = command.structure?.observeMariaDBCharset {
            guard opted, command.type == "structure.load", command.structure?.target?.create == false,
                  command.structure?.target?.reconcile != true, supportsMariaDBCharset(sessionId: command.sessionId) else {
                throw BackendRequestError.invalidCommand
            }
        }
        let observeMariaDBNumericRebuild = command.type == "structure.load" && command.structure?.target?.create == false &&
            supportsMariaDBNumericRebuild(sessionId: command.sessionId)
        if let requested = command.structure?.observeMariaDBNumericRebuild, !requested || !observeMariaDBNumericRebuild {
            throw BackendRequestError.invalidCommand
        }
        if observeMariaDBNumericRebuild { command.structure?.observeMariaDBNumericRebuild = true }
        let hasTuningPayload = command.tuningInspect != nil || command.tuningValidation != nil || command.tuningSetting != nil || command.tuningSettingObservation != nil
        if hasTuningPayload || command.type.hasPrefix("tuning.") {
            guard let session = command.sessionId, let owner = sessionTuningSupport[session],
                  TuningTransportAdmission.validOwner(support: owner, engine: owner.engine,
                      capabilities: sessionCapabilities[session] ?? [], helperSupports: tuningSupported && (owner.engine != .duckdb || duckDBTuningInspectSupported)) else { throw BackendRequestError.invalidCommand }
            if command.tuningValidation?.duckDBTrial != nil {
                guard duckDBTuningTrialSupported, sessionCapabilities[session]?.contains(DuckDBTuningTrial.capability) == true else { throw BackendRequestError.invalidCommand }
            }
            try TuningTransportAdmission.validateCommand(command, owner: owner, transaction: sessionTuningTransaction[session])
        }
        let tuningOperations = (command.operations ?? []).filter { $0.tuningValidation != nil || $0.tuningSetting != nil || $0.type.hasPrefix("tuning.") }
        if !tuningOperations.isEmpty {
            guard command.type == "operation.assess", command.operations?.count == 1,
                  let session = command.sessionId, let owner = sessionTuningSupport[session] else { throw BackendRequestError.invalidCommand }
            if tuningOperations[0].tuningValidation?.duckDBTrial != nil {
                guard duckDBTuningTrialSupported, sessionCapabilities[session]?.contains(DuckDBTuningTrial.capability) == true else { throw BackendRequestError.invalidCommand }
            }
            try TuningTransportAdmission.validateOperation(tuningOperations[0], session: session, owner: owner, transaction: sessionTuningTransaction[session])
        }
        if nativeResultValuesSupported,
           let session = command.sessionId, sessionCapabilities[session]?.contains(NativeValue.capability) == true,
           command.type == "execute" || command.type == "command.execute" || command.type == "catalog" &&
            (command.catalog?.kind == "browse" || command.catalog?.kind == DuckDBForeignKeyPickerAdmission.kind) {
            command.resultValues = NativeValue.format
        }
        if let format = command.resultValues {
            guard nativeResultValuesSupported, format == NativeValue.format,
                  command.type == "execute" || command.type == "command.execute" ||
                    (command.type == "catalog" && (command.catalog?.kind == "browse" || command.catalog?.kind == DuckDBCatalogAdmission.sampleKind ||
                        command.catalog?.kind == DuckDBForeignKeyPickerAdmission.kind || command.catalog?.kind == DuckDBSearchPreview.kind)),
                  command.sessionId.flatMap({ sessionCapabilities[$0] })?.contains(NativeValue.capability) == true else {
                throw BackendRequestError.invalidCommand
            }
        }
        if command.type == "command.execute" {
            guard let session = command.sessionId, supportsNativeCommands(sessionId: session),
                  command.queryId.map(BackendMessage.validID) == true, command.nativeCommand?.valid == true,
                  command.resultValues == NativeValue.format, command.sql == nil, command.parameters == nil,
                  command.connection == nil, command.catalog == nil, command.catalogMetadata == nil,
                  command.stream == nil, command.export == nil, command.sequence == nil, command.changes == nil,
                  command.operations == nil, command.sshTrust == nil, command.insert == nil, command.comparison == nil,
                  command.schemaComparison == nil, command.dataComparison == nil, command.explain == nil,
                  command.structure == nil, command.tableImport == nil, command.databaseTools == nil,
                  command.transfer == nil, command.schemaObservation == nil, command.protocolVersion == nil,
                  command.authorization.map(BackendMessage.validID) == true else { throw BackendRequestError.invalidCommand }
        } else if command.nativeCommand != nil { throw BackendRequestError.invalidCommand }
        for operation in command.operations ?? [] {
            if operation.type == "command.execute" {
                guard command.type == "operation.assess", let session = command.sessionId,
                      supportsNativeCommands(sessionId: session), operation.nativeCommand?.valid == true,
                      operation.queryId.map(BackendMessage.validID) == true, operation.sql == nil,
                      operation.parameters == nil, operation.export == nil, operation.changes == nil,
                      operation.explain == nil, operation.structure == nil, operation.tableImport == nil else { throw BackendRequestError.invalidCommand }
            } else if operation.nativeCommand != nil || operation.queryId != nil { throw BackendRequestError.invalidCommand }
        }
        if command.type == "monitor.schema" {
            guard schemaObservationSupported, command.validSchemaObservationCommand else { throw BackendRequestError.invalidCommand }
            if let session = command.sessionId, sessionEngines[session] == .duckdb {
                guard supportsDuckDBSchemaWatch(), sessionCapabilities[session] == DuckDBSchemaWatchAdmission.ownerCapabilities,
                      command.schemaObservation?.action == "poll" else { throw BackendRequestError.invalidCommand }
            }
        } else if command.schemaObservation != nil { throw BackendRequestError.invalidCommand }
        let isCatalogMetadata = ["catalog.page", "catalog.batch", "catalog.close"].contains(command.type)
        if isCatalogMetadata {
            if let session = command.sessionId, sessionEngines[session] == .duckdb {
                let capabilities = sessionCapabilities[session] ?? []
                guard duckDBCatalogMetadataSupported, capabilities.contains(DuckDBCatalogAdmission.metadataCapability),
                      capabilities.contains("catalogMetadataV1"),
                      command.catalogMetadata?.selectors.allSatisfy({
                          DuckDBCatalogAdmission.supportsPagedMetadata($0, capabilities: capabilities)
                      }) == true else { throw BackendRequestError.invalidCommand }
            }
            guard command.catalogMetadata?.valid(for: command.type) == true,
                  command.sessionId.map(BackendMessage.validID) == true, command.queryId.map(BackendMessage.validID) == true,
                  command.catalog == nil, command.sql == nil, command.connection == nil, command.stream == nil,
                  command.changes == nil, command.explain == nil, command.structure == nil, command.operations == nil,
                  command.authorization == nil, command.parameters == nil, command.tableImport == nil,
                  command.databaseTools == nil, command.transfer == nil, command.comparison == nil,
                  command.schemaComparison == nil, command.dataComparison == nil, command.protocolVersion == nil,
                  command.export == nil, command.sequence == nil, command.sshTrust == nil, command.insert == nil else {
                throw BackendRequestError.invalidCommand
            }
        } else if command.catalogMetadata != nil { throw BackendRequestError.invalidCommand }
        if command.type.hasPrefix("dbtools.") || command.type.hasPrefix("transfer.") {
            guard command.sessionId == nil, command.queryId == nil, command.connection == nil, command.sql == nil,
                  command.catalog == nil, command.stream == nil, command.export == nil, command.sequence == nil,
                  command.changes == nil, command.operations == nil, command.authorization == nil, command.sshTrust == nil,
                  command.insert == nil, command.comparison == nil, command.schemaComparison == nil, command.dataComparison == nil,
                  command.explain == nil, command.structure == nil, command.parameters == nil, command.tableImport == nil,
                  command.protocolVersion == nil else { throw BackendRequestError.invalidCommand }
            let settings: [ConnectionSettings]
            if command.type.hasPrefix("dbtools.") {
                guard databaseToolsSupported, command.databaseTools?.valid(for: command.type) == true, command.transfer == nil else {
                    throw BackendRequestError.invalidCommand
                }
                settings = command.databaseTools?.connection.map { [$0] } ?? []
            } else {
                guard dataTransferSupported, command.transfer?.valid(for: command.type) == true, command.databaseTools == nil else {
                    throw BackendRequestError.invalidCommand
                }
                if command.transfer?.source?.connection.engine == .duckdb, !duckDBTransferSourceSupported {
                    throw BackendRequestError.invalidCommand
                }
                if command.transfer?.duckDBScalars == true, !duckDBTransferScalarsSupported {
                    throw BackendRequestError.invalidCommand
                }
                if command.transfer?.duckDBFilePair == true, !duckDBTransferFilePairSupported {
                    throw BackendRequestError.invalidCommand
                }
                if command.transfer?.target?.connection.engine == .duckdb {
                    guard duckDBTransferTargetSupported,
                          duckDBTransferAppendSupported || command.transfer?.duckDBAppend == nil,
                          duckDBTransferParquetSupported || command.transfer?.duckDBParquet == nil,
                          duckDBTransferBooleanTargetSupported || command.transfer?.columns?.contains(where: { $0.type == "boolean" }) != true
                    else { throw BackendRequestError.invalidCommand }
                }
                settings = command.transfer?.transportConnections ?? []
            }
            for connection in settings {
                if connection.passwordCommand != nil, !passwordCommandSupported { throw BackendRequestError.unsupportedPasswordCommand }
                if connection.ssh?.authMethod == .openSSH, !sshConfigurationSupported { throw BackendRequestError.unsupportedSSHConfiguration }
            }
        } else if command.databaseTools != nil || command.transfer != nil {
            throw BackendRequestError.invalidCommand
        }
        if command.type == "monitor.snapshot" {
            guard sessionMonitorSupported else { throw BackendRequestError.unsupportedSessionMonitor }
            if let session = command.sessionId, sessionEngines[session] == .duckdb {
                guard duckDBLocalMonitorSupported,
                      sessionCapabilities[session]?.contains(DuckDBLocalMonitor.capability) == true,
                      command == BackendCommand(type: command.type, requestId: command.requestId,
                                                sessionId: session, queryId: command.queryId) else {
                    throw BackendRequestError.invalidCommand
                }
            }
            guard command.sessionId.map(BackendMessage.validID) == true, command.queryId.map(BackendMessage.validID) == true,
                  command.protocolVersion == nil, command.connection == nil, command.sql == nil, command.catalog == nil,
                  command.stream == nil, command.export == nil, command.sequence == nil, command.changes == nil,
                  command.operations == nil, command.authorization == nil, command.sshTrust == nil, command.insert == nil,
                  command.comparison == nil, command.schemaComparison == nil, command.dataComparison == nil,
                  command.explain == nil, command.structure == nil, command.parameters == nil, command.tableImport == nil else {
                throw BackendRequestError.invalidCommand
            }
        }
        if command.type.hasPrefix("import.") {
            guard tableImportSupported else { throw BackendRequestError.unsupportedTableImport }
            guard command.tableImport?.valid(for: command.type) == true,
                  command.sessionId.map(BackendMessage.validID) == true, command.queryId.map(BackendMessage.validID) == true,
                  command.sql == nil, command.parameters == nil, command.catalog == nil, command.connection == nil,
                  command.stream == nil, command.export == nil, command.changes == nil, command.operations == nil,
                  command.explain == nil, command.structure == nil, command.comparison == nil,
                  command.schemaComparison == nil, command.dataComparison == nil, command.insert == nil,
                  command.protocolVersion == nil, command.sequence == nil, command.sshTrust == nil,
                  command.type == "import.apply" || command.authorization == nil else { throw BackendRequestError.invalidCommand }
        } else if command.tableImport != nil { throw BackendRequestError.invalidCommand }
        for operation in command.operations ?? [] where operation.type == "import.apply" || operation.tableImport != nil {
            guard tableImportSupported else { throw BackendRequestError.unsupportedTableImport }
            guard command.type == "operation.assess", operation.type == "import.apply",
                  operation.tableImport?.valid(for: "import.apply") == true, operation.sql == nil,
                  operation.parameters == nil, operation.export == nil, operation.changes == nil,
                  operation.structure == nil, operation.explain == nil else { throw BackendRequestError.invalidCommand }
        }
        if let parameters = command.parameters {
            guard queryParametersSupported else { throw BackendRequestError.unsupportedQueryParameters }
            if let session = command.sessionId, sessionEngines[session] == .duckdb {
                guard supportsDuckDBQueryParameters(sessionId: session, parameters: parameters), command.export == nil,
                      command.authorization.map(BackendMessage.validID) == true,
                      let sql = command.sql, DuckDBQueryParameters.preparedSQL(sql, parameters) != nil else {
                    throw BackendRequestError.invalidCommand
                }
            } else if parameters.contains(where: { $0.type.requiresDuckDB }) {
                throw BackendRequestError.invalidCommand
            }
            guard command.type == "execute", command.catalog == nil, command.changes == nil,
                  command.explain == nil, command.structure == nil else { throw BackendRequestError.invalidCommand }
            do { try QueryParameterBinding.validate(parameters) }
            catch { throw BackendRequestError.invalidCommand }
        }
        for operation in command.operations ?? [] {
            if operation.type == "structure.physical.apply" {
                guard command.type == "operation.assess", supportsPhysicalStructure(sessionId: command.sessionId),
                      operation.structure?.valid == true, operation.sql == nil, operation.export == nil,
                      operation.changes == nil, operation.explain == nil, operation.parameters == nil,
                      operation.tableImport == nil, operation.nativeCommand == nil, operation.queryId == nil else { throw BackendRequestError.invalidCommand }
                if let session = command.sessionId, mariaDBStoragePlans[session] != nil {
                    guard command.operations?.count == 1, mariaDBStorageInvocation(operation.structure, session: session) != nil else {
                        throw BackendRequestError.invalidCommand
                    }
                }
                if let session = command.sessionId, let lease = mariaDBFiniteRangeLeases[session], lease.plan != nil {
                    guard command.operations?.count == 1, lease.invocation(operation.structure) != nil else { throw BackendRequestError.invalidCommand }
                }
            } else if operation.type == "structure.migration.apply" {
                guard command.type == "operation.assess", supportsMigrations(sessionId: command.sessionId),
                      operation.structure?.valid == true, operation.sql == nil, operation.export == nil,
                      operation.changes == nil, operation.explain == nil, operation.parameters == nil,
                      operation.tableImport == nil, operation.nativeCommand == nil, operation.queryId == nil else { throw BackendRequestError.invalidCommand }
            } else if ["structure.apply", "structure.validate"].contains(operation.type),
                      let session = command.sessionId, mariaDBColumnConversionPlans[session] != nil {
                guard command.type == "operation.assess", command.operations?.count == 1, operation.structure?.valid == true,
                      operation.sql == nil, operation.export == nil, operation.changes == nil, operation.explain == nil, operation.parameters == nil,
                      operation.tableImport == nil, operation.nativeCommand == nil, operation.queryId == nil,
                      mariaDBColumnConversionInvocation(operation.structure, sessionId: session) != nil else { throw BackendRequestError.invalidCommand }
            } else if operation.type == "structure.apply", let session = command.sessionId,
                      mariaDBNumericRebuildPlans[session] != nil || mariaDBMixedRebuildPlans[session] != nil || mariaDBAutoIncrementEnablePlans[session] != nil {
                guard command.type == "operation.assess", command.operations?.count == 1, operation.structure?.valid == true,
                      operation.sql == nil, operation.export == nil, operation.changes == nil, operation.explain == nil, operation.parameters == nil,
                      operation.tableImport == nil, operation.nativeCommand == nil, operation.queryId == nil,
                      mariaDBNumericRebuildApply(operation.structure, sessionId: session) != nil ||
                        mariaDBMixedRebuildApply(operation.structure, sessionId: session) != nil ||
                        mariaDBAutoIncrementEnableApply(operation.structure, sessionId: session) != nil else { throw BackendRequestError.invalidCommand }
            } else if operation.structure != nil {
                guard !reconstructionSupported || reconstructionOwnerIsKnown(command.sessionId),
                      command.sessionId.flatMap({ reconstructionSessions[$0] }) != true || supportsFullReconstruction(sessionId: command.sessionId) ||
                          operation.type == "structure.apply" && supportsMariaDBBackfill(sessionId: command.sessionId) else {
                    throw BackendRequestError.invalidCommand
                }
            }
            if operation.type == "structure.apply", let session = command.sessionId, mariaDBTimestampHistoryAppendPlans[session] != nil {
                guard command.type == "operation.assess", command.operations?.count == 1,
                      operation.structure?.valid == true, operation.sql == nil, operation.export == nil,
                      operation.changes == nil, operation.parameters == nil, operation.explain == nil, operation.tableImport == nil,
                      operation.nativeCommand == nil, operation.queryId == nil,
                      mariaDBTimestampHistoryAppendApply(operation.structure, sessionId: session) != nil else { throw BackendRequestError.invalidCommand }
            }
            if operation.type == "structure.apply", let session = command.sessionId, mariaDBTimestampHistoryPlans[session] != nil {
                guard command.type == "operation.assess", command.operations?.count == 1,
                      operation.structure?.valid == true, operation.sql == nil, operation.export == nil,
                      operation.changes == nil, operation.parameters == nil, operation.explain == nil, operation.tableImport == nil,
                      operation.nativeCommand == nil, operation.queryId == nil,
                      mariaDBTimestampHistoryApply(operation.structure, sessionId: session) != nil else { throw BackendRequestError.invalidCommand }
            }
            if operation.type == "structure.apply", let session = command.sessionId, mariaDBDropTablePlans[session] != nil {
                guard mariaDBDropTableApply(operation.structure, sessionId: session) != nil else { throw BackendRequestError.invalidCommand }
            }
            if operation.type == "structure.apply", let session = command.sessionId, mariaDBAutoIncrementRemovalPlans[session] != nil {
                guard command.type == "operation.assess", command.operations?.count == 1, operation.structure?.valid == true,
                      operation.sql == nil, operation.export == nil, operation.changes == nil, operation.explain == nil, operation.parameters == nil,
                      operation.tableImport == nil, operation.nativeCommand == nil, operation.queryId == nil,
                      mariaDBAutoIncrementRemovalApply(operation.structure, sessionId: session) != nil else { throw BackendRequestError.invalidCommand }
            }
            if operation.type == "structure.apply", let session = command.sessionId, mariaDBNativeStorageAppendPlans[session] != nil {
                guard command.type == "operation.assess", command.operations?.count == 1, operation.structure?.valid == true,
                      operation.sql == nil, operation.export == nil, operation.changes == nil, operation.explain == nil, operation.parameters == nil,
                      operation.tableImport == nil, operation.nativeCommand == nil, operation.queryId == nil,
                      mariaDBNativeStorageAppendApply(operation.structure, sessionId: session) != nil else { throw BackendRequestError.invalidCommand }
            }
            if operation.type == "structure.validate" {
                guard command.type == "operation.assess", operation.structure?.valid == true,
                      operation.sql == nil, operation.export == nil, operation.changes == nil, operation.explain == nil,
                      operation.parameters == nil, operation.tableImport == nil, operation.nativeCommand == nil, operation.queryId == nil,
                      supportsDestructiveStructure(sessionId: command.sessionId) ||
                          admitsMariaDBSignednessValidation(operation.structure, sessionId: command.sessionId) ||
                          mariaDBColumnConversionInvocation(operation.structure, sessionId: command.sessionId) != nil else { throw BackendRequestError.invalidCommand }
            }
            if let parameters = operation.parameters {
                guard queryParametersSupported else { throw BackendRequestError.unsupportedQueryParameters }
                if let session = command.sessionId, sessionEngines[session] == .duckdb {
                    guard supportsDuckDBQueryParameters(sessionId: session, parameters: parameters), command.operations?.count == 1,
                          let sql = operation.sql, operation == .init(type: "execute", sql: sql, parameters: parameters),
                          DuckDBQueryParameters.preparedSQL(sql, parameters) != nil else {
                        throw BackendRequestError.invalidCommand
                    }
                } else if parameters.contains(where: { $0.type.requiresDuckDB }) {
                    throw BackendRequestError.invalidCommand
                }
                guard command.type == "operation.assess", operation.type == "execute",
                      operation.changes == nil, operation.explain == nil, operation.structure == nil else {
                    throw BackendRequestError.invalidCommand
                }
                do { try QueryParameterBinding.validate(parameters) }
                catch { throw BackendRequestError.invalidCommand }
            }
        }
        let explainRequests = [command.explain].compactMap { $0 } + (command.operations ?? []).compactMap(\.explain)
        for explain in explainRequests {
            guard let session = command.sessionId, explain.valid,
                  explain.context.map({ $0.sessionId == session }) ?? true else { throw BackendRequestError.invalidCommand }
            if let format = explain.duckDBFormat, !supportsDuckDBRawExplain(sessionId: session, format: format) {
                throw BackendRequestError.invalidCommand
            }
            if explain.duckDBWorkingCopy == true,
               !supportsDuckDBWorkingCopyExplain(sessionId: session, statement: explain.workingCopyStatement, parameters: explain.parameters) {
                throw BackendRequestError.invalidCommand
            }
            if sessionEngines[session] == .duckdb {
                guard supportsDuckDBExplain(sessionId: session), DuckDBExplainAdmission.accepts(explain, sessionID: session),
                      explain.parameters == nil || supportsDuckDBExplainParameters(sessionId: session, parameters: explain.parameters),
                      command.type == "explain.run" && command.authorization.map(BackendMessage.validID) == true ||
                        command.type == "operation.assess" && command.operations?.count == 1 && command.operations?.first?.type == "explain.run" else {
                    throw BackendRequestError.invalidCommand
                }
                continue
            }
            if explain.parameters?.contains(where: { $0.type.requiresDuckDB }) == true { throw BackendRequestError.invalidCommand }
            if explain.writeIntent != nil || sessionExplainDMLSupport[session] != nil && ExplainDMLAdmission.possibleDML(explain.sql, engine: sessionExplainDMLSupport[session]!.engine) {
                guard let owner = sessionExplainDMLSupport[session], ExplainDMLAdmission.validOwner(support: owner,
                    engine: owner.engine, capabilities: sessionCapabilities[session] ?? [], helperSupports: explainDMLSupported) else {
                    throw BackendRequestError.invalidCommand
                }
            }
            if let options = explain.options {
                guard ExplainOptionsAdmission.validOwner(support: sessionExplainOptionSupport[session],
                    engine: sessionExplainOptionSupport[session]?.engine,
                    capabilities: sessionCapabilities[session] ?? [], helperSupports: explainOptionsSupported),
                    let support = sessionExplainOptionSupport[session],
                    ExplainOptionsAdmission.accepts(options, support: support, mode: explain.mode) else {
                    throw BackendRequestError.invalidCommand
                }
            }
            if let support = sessionDiagnosticSupport[session] {
                guard ExplainDiagnosticAdmission.validOwner(support: support,
                    capabilities: sessionCapabilities[session] ?? [], helperSupports: engineDiagnosticsSupported,
                    transaction: .unsupported, parameters: explain.parameters, planKind: explain.planKind),
                    explain.context?.transactionStatus == "unsupported", support.modes.contains(explain.mode) else {
                    throw BackendRequestError.invalidCommand
                }
            } else if explain.parameters != nil || explain.planKind != nil || explain.context != nil {
                guard explainParametersSupported, sessionCapabilities[session]?.contains("explainParametersV1") == true,
                      explain.context?.transactionStatus != "unsupported" else { throw BackendRequestError.invalidCommand }
            }
        }
        if command.type == "explain.run" {
            guard command.explain?.valid == true, command.sessionId.map(BackendMessage.validID) == true,
                  command.queryId.map(BackendMessage.validID) == true, command.sql == nil, command.catalog == nil,
                  command.stream == nil, command.export == nil, command.changes == nil, command.operations == nil,
                  command.connection == nil, command.comparison == nil, command.schemaComparison == nil, command.dataComparison == nil,
                  command.structure == nil, command.protocolVersion == nil, command.sequence == nil,
                  command.insert == nil, command.sshTrust == nil else { throw BackendRequestError.invalidCommand }
        } else if command.explain != nil { throw BackendRequestError.invalidCommand }
        if command.type.hasPrefix("structure.") {
            if command.structure?.observeMariaDBDecimalNarrowing == true,
               !supportsMariaDBDecimalNarrowing(sessionId: command.sessionId) { throw BackendRequestError.invalidCommand }
            if command.structure?.draft?.mariaDBDecimalNarrowing == true,
               mariaDBColumnConversionPreview(command) == nil { throw BackendRequestError.invalidCommand }
            if command.structure?.observeMariaDBVarcharNarrowing == true,
               !supportsMariaDBVarcharNarrowing(sessionId: command.sessionId) { throw BackendRequestError.invalidCommand }
            if command.structure?.draft?.mariaDBVarcharNarrowing == true,
               mariaDBColumnConversionPreview(command) == nil { throw BackendRequestError.invalidCommand }
            if command.structure?.observeMariaDBIntegerNarrowing == true,
               !supportsMariaDBIntegerNarrowing(sessionId: command.sessionId) { throw BackendRequestError.invalidCommand }
            if command.structure?.reconcileMariaDBTimestampHistory != nil,
               !supportsMariaDBTimestampHistory(sessionId: command.sessionId) { throw BackendRequestError.invalidCommand }
            if command.structure?.draft?.mariaDBTimestampHistory == true,
               mariaDBTimestampHistoryPreview(command) == nil { throw BackendRequestError.invalidCommand }
            if command.structure?.observeMariaDBTimestampHistoryAppend != nil,
               !supportsMariaDBTimestampHistoryAppend(sessionId: command.sessionId) { throw BackendRequestError.invalidCommand }
            if command.type == "structure.preview", let session = command.sessionId,
               command.structure?.draft?.mariaDBTimestampHistoryAppend == true || mariaDBStructureBaselines[session]?.mariaDBTimestampHistory == true {
                guard mariaDBTimestampHistoryAppendPreview(command) != nil else { throw BackendRequestError.invalidCommand }
            }
            if command.type == "structure.apply", let session = command.sessionId {
                if mariaDBTimestampHistoryAppendPlans[session] != nil,
                   mariaDBTimestampHistoryAppendApply(command.structure?.apply, sessionId: session) == nil { throw BackendRequestError.invalidCommand }
                if let receipt = mariaDBTimestampHistoryAppendExecutions[session],
                   command.structure?.apply?.planId.utf8.elementsEqual(receipt.invocation.planId.utf8) == true { throw BackendRequestError.invalidCommand }
                if mariaDBTimestampHistoryPlans[session] != nil,
                   mariaDBTimestampHistoryApply(command.structure?.apply, sessionId: session) == nil { throw BackendRequestError.invalidCommand }
                if let receipt = mariaDBTimestampHistoryExecutions[session],
                   command.structure?.apply?.planId.utf8.elementsEqual(receipt.invocation.planId.utf8) == true { throw BackendRequestError.invalidCommand }
            }
            if command.structure?.observeMariaDBNativeStorageAppend == true,
               !supportsMariaDBNativeStorageAppend(sessionId: command.sessionId) { throw BackendRequestError.invalidCommand }
            if command.type == "structure.preview", let session = command.sessionId, mariaDBNativeStorageAppendOwners.contains(session),
               mariaDBNativeStorageAppendPreview(command) == nil { throw BackendRequestError.invalidCommand }
            if command.structure?.mariaDBCreateEngine != nil {
                guard let session = command.sessionId, supportsMariaDBExplicitCreate(sessionId: session) else { throw BackendRequestError.invalidCommand }
            }
            if let draft = command.structure?.draft, draft.mariaDBCreateEngine != nil {
                guard command.type == "structure.preview", draft.hasMariaDBExplicitCreateShape, let session = command.sessionId,
                      supportsMariaDBExplicitCreate(sessionId: session), let baseline = mariaDBStructureBaselines[session],
                      baseline.target.create, baseline.advanced == nil, command.structure?.baselineId == baseline.id else { throw BackendRequestError.invalidCommand }
            }
            if command.type == "structure.preview", let session = command.sessionId, let baseline = mariaDBStructureBaselines[session],
               baseline.admitsMariaDBRangeAppend {
                guard command.structure?.baselineId == baseline.id,
                      command.structure?.draft?.isMariaDBRangeAppend == true else { throw BackendRequestError.invalidCommand }
            }
            if command.type.hasPrefix("structure.physical.") {
                guard supportsPhysicalStructure(sessionId: command.sessionId, retainedStatus: ["structure.physical.status", "structure.physical.close"].contains(command.type)) else { throw BackendRequestError.invalidCommand }
                try admitMariaDBStorageCommand(command)
                if let physical = command.structure?.physical, physical.mariaDBRangeTail != nil || physical.draft?.intent.kind == structureMariaDBRangeTailOperation {
                    guard let session = command.sessionId, supportsMariaDBRangeTail(sessionId: session) else { throw BackendRequestError.invalidCommand }
                }
                if let physical = command.structure?.physical, physical.mariaDBRangeTailDrop != nil || physical.draft?.intent.kind == structureMariaDBRangeTailDropOperation {
                    guard let session = command.sessionId, supportsMariaDBRangeTailDrop(sessionId: session) else { throw BackendRequestError.invalidCommand }
                }
                if let physical = command.structure?.physical, physical.mariaDBRangeTailSplit != nil || physical.draft?.intent.kind == structureMariaDBRangeTailSplitOperation {
                    guard let session = command.sessionId, supportsMariaDBRangeTailSplit(sessionId: session) else { throw BackendRequestError.invalidCommand }
                }
                try validateMariaDBFiniteRangeCommand(command)
            }
            if command.type.hasPrefix("structure.migration.") {
                guard supportsMigrations(sessionId: command.sessionId, retainedStatus: ["structure.migration.status", "structure.migration.close"].contains(command.type)) else { throw BackendRequestError.invalidCommand }
                if let session = command.sessionId, sessionEngines[session] == .mariadb,
                   command.structure?.migration?.draft?.wantsMariaDBSupportingIndex == true,
                   !supportsMariaDBSupportingIndexMigration(sessionId: session) { throw BackendRequestError.invalidCommand }
                if let session = command.sessionId, sessionEngines[session] == .mariadb,
                   let intent = command.structure?.migration?.draft, intent.wantsMariaDBMigrationCreate {
                    guard supportsMariaDBMigrationCreate(sessionId: session), intent.mariaDBMigrationCreateObject != nil else {
                        throw BackendRequestError.invalidCommand
                    }
                }
                if let session = command.sessionId, sessionEngines[session] == .mariadb,
                   let intent = command.structure?.migration?.draft, intent.wantsMariaDBOrdinaryMigration {
                    guard supportsMariaDBOrdinaryMigration(sessionId: session),
                          intent.objects.allSatisfy({ !$0.draft.hasMariaDBOrdinaryMigrationIntent ||
                              $0.draft.mariaDBOrdinaryMigration?.admits($0.target) == true }) else { throw BackendRequestError.invalidCommand }
                }
            }
            guard !reconstructionSupported || reconstructionOwnerIsKnown(command.sessionId) else { throw BackendRequestError.invalidCommand }
            if requiresReconstruction(command), !supportsReconstruction(command) {
                throw BackendRequestError.invalidCommand
            }
            if command.structure?.draft?.requiresIndexAuthoring == true || command.structure?.draft?.authoringVersion == 3,
               !supportsIndexAuthoring(sessionId: command.sessionId) {
                throw BackendRequestError.invalidCommand
            }
            if command.type == "structure.apply", let session = command.sessionId, mariaDBDropTablePlans[session] != nil {
                guard mariaDBDropTableApply(command.structure?.apply, sessionId: session) != nil else { throw BackendRequestError.invalidCommand }
            }
            if command.type == "structure.apply", let session = command.sessionId, mariaDBAutoIncrementRemovalPlans[session] != nil {
                guard mariaDBAutoIncrementRemovalApply(command.structure?.apply, sessionId: session) != nil else { throw BackendRequestError.invalidCommand }
            }
            if command.type == "structure.apply", let session = command.sessionId {
                if mariaDBAutoIncrementEnablePlans[session] != nil {
                    guard mariaDBAutoIncrementEnableApply(command.structure?.apply, sessionId: session) != nil else { throw BackendRequestError.invalidCommand }
                }
                if let receipt = mariaDBAutoIncrementEnableExecutions[session],
                   command.structure?.apply?.planId.utf8.elementsEqual(receipt.invocation.planId.utf8) == true {
                    throw BackendRequestError.invalidCommand
                }
            }
            if command.type == "structure.apply", let session = command.sessionId, mariaDBNativeStorageAppendPlans[session] != nil {
                guard mariaDBNativeStorageAppendApply(command.structure?.apply, sessionId: session) != nil else { throw BackendRequestError.invalidCommand }
            }
            if command.type == "structure.apply", let session = command.sessionId {
                if mariaDBColumnConversionPlans[session] != nil {
                    guard mariaDBColumnConversionInvocation(command.structure?.apply, sessionId: session) != nil else { throw BackendRequestError.invalidCommand }
                }
                if let receipt = mariaDBColumnConversionExecutions[session],
                   command.structure?.apply?.planId.utf8.elementsEqual(receipt.invocation.planId.utf8) == true { throw BackendRequestError.invalidCommand }
                if mariaDBNumericRebuildPlans[session] != nil {
                    guard mariaDBNumericRebuildApply(command.structure?.apply, sessionId: session) != nil else { throw BackendRequestError.invalidCommand }
                }
                if let receipt = mariaDBNumericRebuildExecutions[session],
                   command.structure?.apply?.planId.utf8.elementsEqual(receipt.invocation.planId.utf8) == true {
                    throw BackendRequestError.invalidCommand
                }
            }
            if command.structure?.draft?.requiresDestructiveAuthoring == true || command.structure?.draft?.authoringVersion == 4 || command.type == "structure.validate",
               !supportsDestructiveStructure(sessionId: command.sessionId), !admitsMariaDBColumnDrop(command), mariaDBDropTablePreview(command) == nil, mariaDBSignednessPreview(command) == nil,
               mariaDBAutoIncrementRemovalPreview(command) == nil, mariaDBAutoIncrementEnablePreview(command) == nil,
               mariaDBNativeStorageAppendPreview(command) == nil, mariaDBCollationPreview(command) == nil, mariaDBColumnConversionPreview(command) == nil,
               !admitsMariaDBSignednessValidation(command.structure?.validation, sessionId: command.sessionId),
               mariaDBColumnConversionInvocation(command.structure?.validation, sessionId: command.sessionId) == nil { throw BackendRequestError.invalidCommand }
            if command.structure?.draft?.mariaDBStoredAppend == true {
                guard mariaDBStoredAppendPreview(command) != nil else { throw BackendRequestError.invalidCommand }
            }
            // Only a live MariaDB owner admits its extensions; unknown owners retain legacy syntax.
            let engine = command.sessionId.flatMap { sessionEngines[$0] }
            if engine == .mariadb, let draft = command.structure?.draft {
                if draft.dropTable, mariaDBDropTablePreview(command) == nil { throw BackendRequestError.invalidCommand }
                if draft.reconstruct == true, mariaDBNumericRebuildPreview(command) == nil, mariaDBMixedRebuildPreview(command) == nil { throw BackendRequestError.invalidCommand }
                let capabilities = command.sessionId.flatMap { sessionCapabilities[$0] } ?? []
                // The helper binds stored generation to the loaded create target.
                guard mariaDBVirtualExpressionPreview(command) != nil || mariaDBAutoIncrementRemovalPreview(command) != nil || mariaDBAutoIncrementEnablePreview(command) != nil ||
                    draft.mariaDBColumnAuthoringPermitted(generatedColumnsSupported: capabilities.contains(structureMariaDBGeneratedColumnsCapability),
                                                           allowStoredGeneration: true,
                    autoIncrementCreateSupported: capabilities.contains(structureMariaDBAutoIncrementCreateCapability)) else { throw BackendRequestError.invalidCommand }
            }
            guard command.structure?.valid(for: command.type) == true,
                  command.structure?.draft.map({ $0.valid(for: engine) }) ?? true,
                  command.structure?.physical?.draft.map({ $0.valid(for: engine) }) ?? true,
                  command.sessionId.map(BackendMessage.validID) == true, command.queryId.map(BackendMessage.validID) == true,
                  command.sql == nil, command.catalog == nil, command.connection == nil, command.stream == nil,
                  command.changes == nil, command.export == nil, command.operations == nil,
                  command.comparison == nil, command.schemaComparison == nil, command.dataComparison == nil,
                  command.protocolVersion == nil, command.sequence == nil, command.insert == nil, command.sshTrust == nil, command.explain == nil,
                  ["structure.apply", "structure.validate", "structure.migration.apply", "structure.physical.apply"].contains(command.type) || command.authorization == nil else { throw BackendRequestError.invalidCommand }
        } else if command.structure != nil { throw BackendRequestError.invalidCommand }
        if command.type == "data.plan" || command.type == "schema.plan" {
            guard synchronizationPlanSupported else { throw BackendRequestError.invalidCommand }
        }
        if command.type.hasPrefix("data.") {
            guard dataComparisonSupported, command.dataComparison?.valid(for: command.type) == true,
                  command.sessionId == nil, command.queryId == nil, command.connection == nil, command.sql == nil, command.catalog == nil,
                  command.protocolVersion == nil, command.stream == nil, command.export == nil, command.changes == nil,
                  command.operations == nil, command.authorization == nil, command.sequence == nil, command.sshTrust == nil,
                  command.insert == nil, command.comparison == nil, command.schemaComparison == nil else { throw BackendRequestError.invalidCommand }
            if command.dataComparison?.usesDuckDB == true && !duckDBDataComparisonSupported ||
                command.dataComparison?.duckDBScalarKeys == true && !duckDBDataComparisonScalarKeysSupported ||
                command.dataComparison?.duckDBExtended == true && !duckDBDataComparisonExtendedSupported ||
                command.dataComparison?.duckDBSync == true && !duckDBDataSyncSupported ||
                command.type == "data.plan" && command.dataComparison?.jobId.flatMap({ duckDBDataComparisonJobs[$0] }) != nil {
                throw BackendRequestError.invalidCommand
            }
            if command.type == "data.duckdbPreview" || command.type == "data.duckdbApply" {
                try admitDuckDBDataReview(command)
            }
            for settings in [command.dataComparison?.source?.connection, command.dataComparison?.target?.connection].compactMap({ $0 }) {
                if settings.passwordCommand != nil, !passwordCommandSupported { throw BackendRequestError.unsupportedPasswordCommand }
                if settings.ssh?.authMethod == .openSSH, !sshConfigurationSupported { throw BackendRequestError.unsupportedSSHConfiguration }
            }
        } else if command.dataComparison != nil { throw BackendRequestError.invalidCommand }
        if command.type.hasPrefix("schema.") {
            let supported = command.type.hasPrefix("schema.import.") ? schemaBundleSourceSupported :
                command.type.hasPrefix("schema.bundle.") ? schemaBundleSupported : schemaComparisonSupported
            guard supported, command.schemaComparison?.valid(for: command.type) == true,
                  command.sessionId == nil, command.queryId == nil, command.connection == nil, command.sql == nil, command.catalog == nil,
                  command.protocolVersion == nil, command.stream == nil, command.export == nil, command.changes == nil,
                  command.operations == nil, command.authorization == nil, command.sequence == nil, command.sshTrust == nil,
                  command.insert == nil, command.comparison == nil else { throw BackendRequestError.invalidCommand }
            let supportsDuckDB = command.type == "schema.bundle.start" ? duckDBSchemaBundleSupported : duckDBSchemaComparisonSupported
            if command.schemaComparison?.usesDuckDB == true && !supportsDuckDB { throw BackendRequestError.invalidCommand }
            if command.type == "schema.plan", let job = command.schemaComparison?.jobId, duckDBSchemaComparisonJobs.contains(job),
               !supportsDuckDBSchemaPlans() || duckDBSchemaPlanDigests[job] != command.schemaComparison?.modelDigest {
                throw BackendRequestError.invalidCommand
            }
            if command.schemaComparison?.source?.bundle != nil || command.schemaComparison?.target?.bundle != nil {
                guard schemaBundleSourceSupported else { throw BackendRequestError.invalidCommand }
            }
            for settings in [command.schemaComparison?.source?.connection, command.schemaComparison?.target?.connection].compactMap({ $0 }) {
                if settings.passwordCommand != nil, !passwordCommandSupported { throw BackendRequestError.unsupportedPasswordCommand }
                if settings.ssh?.authMethod == .openSSH, !sshConfigurationSupported { throw BackendRequestError.unsupportedSSHConfiguration }
            }
        } else if command.schemaComparison != nil { throw BackendRequestError.invalidCommand }
        if command.type.hasPrefix("compare.") {
            guard resultComparisonSupported else { throw BackendTransportError(.unsupportedResultComparison) }
            guard command.comparison?.valid(for: command.type) == true,
                  command.sessionId == nil, command.queryId == nil, command.connection == nil,
                  command.sql == nil, command.catalog == nil, command.protocolVersion == nil,
                  command.stream == nil, command.export == nil, command.changes == nil,
                  command.operations == nil, command.authorization == nil, command.sequence == nil,
                  command.sshTrust == nil, command.insert == nil else { throw BackendRequestError.invalidCommand }
        } else if command.comparison != nil { throw BackendRequestError.invalidCommand }
        if let catalog = command.catalog, catalog.kind == DuckDBStorageInfoAdmission.kind {
            try validateDuckDBStorageInfoCommand(command, catalog: catalog)
        }
        if let catalog = command.catalog, catalog.kind == DuckDBSearchPreview.kind || catalog.duckDBSearchSourceQueryId != nil {
            guard supportsDuckDBSearchPreview(), let session = command.sessionId, sessionEngines[session] == .duckdb,
                  sessionTuningTransaction[session] == .idle, sessionCapabilities[session] == DuckDBValueSearchAdmission.previewOwnerCapabilities,
                  DuckDBSearchPreview.admits(command) else { throw BackendRequestError.invalidCommand }
        }
        if let catalog = command.catalog, DuckDBIncomingRelationsAdmission.includes(catalog.kind) || catalog.duckDBIncomingSourceQueryId != nil {
            try validateDuckDBIncomingCommand(command, catalog: catalog)
        }
        if let catalog = command.catalog, catalog.kind == DuckDBForeignKeyPickerAdmission.kind || catalog.duckDBForeignKeyPickerSourceQueryId != nil ||
            catalog.duckDBForeignKeyPickerType != nil || catalog.duckDBForeignKeyPickerLabel != nil {
            try validateDuckDBForeignKeyPickerCommand(command, catalog: catalog)
        }
        if let catalog = command.catalog, catalog.kind == DuckDBCatalogAdmission.sampleKind || catalog.duckDBProfileSample != nil {
            guard duckDBCatalogCapabilities.contains(DuckDBCatalogAdmission.sampleCapability), nativeResultValuesSupported,
                  let session = command.sessionId, let query = command.queryId, BackendMessage.validID(query),
                  catalog.duckDBProfileSample?.sourceQueryId != query,
                  sessionEngines[session] == .duckdb, sessionTuningTransaction[session] == .idle,
                  command == BackendCommand(type: "catalog", requestId: command.requestId, sessionId: session,
                      queryId: query, catalog: catalog, resultValues: NativeValue.format) else {
                throw BackendRequestError.invalidCommand
            }
        }
        if let session = command.sessionId, sessionEngines[session] == .duckdb, !isCatalogMetadata,
           command.type == "catalog" || command.type.hasPrefix("catalog.") {
            guard command.type == "catalog", let request = command.catalog,
                  DuckDBCatalogAdmission.admits(request, capabilities: sessionCapabilities[session] ?? []) else {
                throw BackendRequestError.invalidCommand
            }
        }
        if let connection = command.connection,
           connection.duckdbSearchMatches != nil || connection.duckdbSearchMatchOpen != nil ||
           connection.duckdbSearchScalarMatches != nil || connection.duckdbSearchPredicates != nil || connection.duckdbSearchRelations != nil ||
           connection.duckdbSearchPreview != nil {
            guard supportsDuckDBSearchMatchOpen(), connection.hasValidNativeFields,
                  connection.duckdbSearchScalarMatches == nil || supportsDuckDBSearchScalarMatches(),
                  connection.duckdbSearchPredicates == nil || supportsDuckDBSearchPredicates(),
                  connection.duckdbSearchRelations == nil || supportsDuckDBSearchRelations(),
                  connection.duckdbSearchPreview == nil || supportsDuckDBSearchPreview(),
                  command == BackendCommand(type: "connect", requestId: command.requestId, connection: connection) else {
                throw BackendRequestError.invalidCommand
            }
        }
        if let connection = command.connection, let origin = connection.duckdbLinkOwner {
            guard duckDBLogicalLinkSupported, connection.hasValidNativeFields,
                  sessionEngines[origin] == .duckdb,
                  sessionCapabilities[origin]?.contains(LogicalRelationship.duckDBLinkCapability) == true,
                  command == BackendCommand(type: "connect", requestId: command.requestId, connection: connection) else {
                throw BackendRequestError.invalidCommand
            }
        }
        if let connection = command.connection, connection.duckdbFileIdentity != nil {
            guard command.type == "connect", connection.engine == .duckdb, connection.hasValidNativeFields,
                  command == BackendCommand(type: command.type, requestId: command.requestId, connection: connection) else {
                throw BackendRequestError.invalidCommand
            }
            guard duckDBAgentFileIdentitySupported else { throw BackendRequestError.unsupportedDuckDBAgentSharing }
        }
        if let kind = DuckDBBackupKind(rawValue: command.type) {
            let supported = kind == .file ? duckDBBackupSupported : duckDBLogicalBackupSupported
            let backup = kind == .file ? command.duckdbBackup : command.duckdbLogicalBackup
            guard supported, let session = command.sessionId, let query = command.queryId,
                  sessionEngines[session] == .duckdb,
                  sessionCapabilities[session]?.contains(kind.capability) == true,
                  let backup, backup.valid(for: kind),
                  command == BackendCommand(type: command.type, requestId: command.requestId, sessionId: session,
                                            queryId: query, duckdbBackup: kind == .file ? backup : nil,
                                            duckdbLogicalBackup: kind == .logical ? backup : nil) else {
                throw BackendRequestError.invalidCommand
            }
            if Task.isCancelled { throw BackendRequestError.cancelledBeforeDispatch }
        } else if command.duckdbBackup != nil || command.duckdbLogicalBackup != nil {
            throw BackendRequestError.invalidCommand
        }
        if let session = command.sessionId, sessionEngines[session] == .duckdb {
            let capabilities = sessionCapabilities[session] ?? []
            if capabilities.contains(DuckDBSchemaWatchAdmission.capability),
               !["monitor.schema", "cancel", "disconnect"].contains(command.type) {
                throw BackendRequestError.invalidCommand
            }
            if capabilities.contains(DuckDBValueSearchAdmission.capability), !DuckDBValueSearchAdmission.admits(command,
                extended: capabilities.contains(DuckDBSearchPredicates.capability),
                relations: capabilities.contains(DuckDBValueSearchAdmission.relationCapability),
                preview: capabilities.contains(DuckDBSearchPreview.capability)) {
                throw BackendRequestError.invalidCommand
            }
            try validateDuckDBReviewedWriteCommand(command, capabilities: capabilities)
        }
        if command.type == "duckdb.create" {
            guard let connection = command.connection, connection.engine == .duckdb, connection.hasValidNativeFields,
                  connection.duckdb?.reviewedWrites != true, connection.sessionPurpose == nil,
                  command == BackendCommand(type: command.type, requestId: command.requestId, connection: connection) else {
                throw BackendRequestError.invalidCommand
            }
            guard duckDBCreateSupported else { throw BackendRequestError.unsupportedDuckDBCreation }
            if Task.isCancelled { throw BackendRequestError.cancelledBeforeDispatch }
        } else if let connection = command.connection, connection.engine == .duckdb || connection.duckdb != nil {
            guard command.type == "connect", connection.engine == .duckdb, connection.hasValidNativeFields else {
                throw BackendRequestError.invalidCommand
            }
            if connection.duckdb?.reviewedWrites == true {
                guard duckDBReviewedWritesSupported else { throw BackendRequestError.unsupportedDuckDBReviewedWrites }
            } else {
                guard duckDBReadOnlySupported else { throw BackendRequestError.unsupportedDuckDB }
            }
        }
        if command.connection?.sessionPurpose == DuckDBSchemaWatchAdmission.purpose ||
           command.connection?.sessionPurpose == DuckDBValueSearchAdmission.purpose {
            guard command.type == "connect", let connection = command.connection, connection.engine == .duckdb,
                  command == BackendCommand(type: command.type, requestId: command.requestId, connection: connection) else {
                throw BackendRequestError.invalidCommand
            }
            if connection.sessionPurpose == DuckDBSchemaWatchAdmission.purpose {
                guard supportsDuckDBSchemaWatch(), let source = connection.duckdbSchemaWatchSource,
                      sessionEngines[source] == .duckdb, let sourceCapabilities = sessionCapabilities[source],
                      sourceCapabilities.contains(DuckDBReviewedWriteAdmission.capability) ||
                        DuckDBSchemaWatchAdmission.allowsReadOnlySource(sourceCapabilities),
                      duckDBStructureCreateOwners[source] == nil, duckDBAtomicCreateMigrationOwners[source] == nil else {
                    throw BackendRequestError.unsupportedDuckDB
                }
            } else {
                guard duckDBValueSearchSupported else { throw BackendRequestError.unsupportedDuckDB }
            }
        } else if command.connection?.sessionPurpose == DuckDBAtomicCreateMigrationAdmission.purpose {
            guard duckDBAtomicCreateMigrationSupported, duckDBReviewedWritesSupported, command.type == "connect",
                  let connection = command.connection, connection.engine == .duckdb, connection.duckdb?.reviewedWrites == true,
                  !connection.policy.readOnly,
                  command == BackendCommand(type: "connect", requestId: command.requestId, connection: connection) else {
                throw BackendRequestError.invalidCommand
            }
        } else if let purpose = command.connection?.sessionPurpose {
            let localStructure = command.connection?.engine == .duckdb && command.type == "connect" &&
                command.connection?.duckdb?.reviewedWrites == true &&
                (DuckDBStructureScope(rawValue: purpose).map(supportsDuckDBStructure) ?? false)
            if let scope = DuckDBStructureScope(rawValue: purpose), scope != .table {
                guard localStructure, let connection = command.connection,
                      command == BackendCommand(type: "connect", requestId: command.requestId, connection: connection) else {
                    throw BackendRequestError.invalidCommand
                }
            }
            guard localStructure || ["structure", "import", "monitor"].contains(purpose) && ["connect", "ssh.probe", "ssh.trust"].contains(command.type) &&
                command.connection.map({ (purpose == "monitor" ? [.postgresql, .mysql, .mariadb] : [.postgresql, .mysql, .mariadb, .sqlite]).contains($0.engine) }) == true else {
                throw BackendRequestError.invalidCommand
            }
            if purpose == "import", !tableImportSupported { throw BackendRequestError.unsupportedTableImport }
            if purpose == "monitor", !sessionMonitorSupported { throw BackendRequestError.unsupportedSessionMonitor }
        }
        if command.connection?.passwordCommand != nil, !passwordCommandSupported {
            throw BackendRequestError.unsupportedPasswordCommand
        }
        if command.connection?.ssh?.authMethod == .openSSH, !sshConfigurationSupported {
            throw BackendRequestError.unsupportedSSHConfiguration
        }
        if command.export?.destination != nil, !capturedExportSupported { throw BackendTransportError(.unsupportedCapturedExport) }
        if let session = command.sessionId, sessionEngines[session] == .duckdb {
            try validateDuckDBRunToFileCommand(command, session: session)
        } else if command.export?.format == "parquet" || command.operations?.contains(where: { $0.export?.format == "parquet" }) == true {
            throw BackendRequestError.invalidCommand
        }
        if command.type == "formatInserts" {
            guard insertFormattingSupported else { throw BackendTransportError(.unsupportedInsertFormatting) }
            guard command.insert?.valid == true, command.sessionId == nil, command.queryId == nil,
                  command.connection == nil, command.sql == nil, command.catalog == nil,
                  command.protocolVersion == nil, command.stream == nil, command.export == nil,
                  command.changes == nil, command.operations == nil, command.authorization == nil,
                  command.sequence == nil, command.sshTrust == nil else {
                throw BackendRequestError.invalidCommand
            }
        }
        if command.hasCheckpointIntent {
            guard duckDBCheckpointSupported, let session = command.sessionId, sessionEngines[session] == .duckdb,
                  sessionTuningTransaction[session] == .idle, sessionCapabilities[session]?.contains(DuckDBCheckpoint.capability) == true else {
                throw BackendRequestError.invalidCommand
            }
            if Task.isCancelled { throw BackendRequestError.cancelledBeforeDispatch }
            try duckDBCheckpoints.submit(command)
        }
        if command.type == "cancel", let session = command.sessionId {
            duckDBCheckpoints.retire(session)
            explainDMLGrants = explainDMLGrants.filter { $0.value.session != session }
        }
        if command.type == "explain.run", let request = command.explain, request.writeIntent != nil {
            guard let authorization = command.authorization, let grant = explainDMLGrants.removeValue(forKey: authorization),
                  grant.session == command.sessionId, grant.request == request.exactBindingData else { throw BackendRequestError.invalidCommand }
            explainDMLExecutionTargets[command.requestId] = grant.target
        }
        if let session = command.sessionId {
            if command.type == "tuning.validate" || command.type == "tuning.setting" {
                let operation = OperationRequest(type: command.type, tuningValidation: command.tuningValidation, tuningSetting: command.tuningSetting)
                guard tuningGrants.consume(command.authorization, session: session, operation: operation) else { throw BackendRequestError.invalidCommand }
            }
            if command.type == "operation.assess" { currentAssessmentRequests[session] = command.requestId }
            else if captureAdmission == nil { currentAssessmentRequests.removeValue(forKey: session) }
            let generation = tuningGrants.begin(session)
            if !tuningOperations.isEmpty { tuningAssessmentGenerations[command.requestId] = generation }
        }
        defer {
            explainDMLExecutionTargets.removeValue(forKey: command.requestId)
            tuningAssessmentGenerations.removeValue(forKey: command.requestId)
        }
        return try await send(command, captureAdmission: captureAdmission, onEvent: onEvent)
    }

    func waitForFailure() async -> BackendTransportError {
        if let failure { return failure }
        if shuttingDown { return BackendTransportError(.notReady) }
        return await withCheckedContinuation { failureWaiters.append($0) }
    }

    func hasExited() -> Bool { exit != nil }

    func waitForExit() async -> Exit {
        if let exit { return exit }
        return await withCheckedContinuation { exitWaiters.append($0) }
    }

    func stderrBytesRead() async -> Int {
        await errorReader?.value ?? 0
    }

    func shutdown() async -> Shutdown {
        if let shutdownTask { return await shutdownTask.value }
        let task = Task { await self.performShutdown() }
        shutdownTask = task
        return await task.value
    }

    private func performShutdown() async -> Shutdown {
        guard process != nil else { return Shutdown(acknowledged: false, forced: false) }
        shuttingDown = true
        ready = false
        // Release observers on intentional shutdown too, so replacing a failed
        // helper does not retain its process client and suspended observer.
        for waiter in failureWaiters { waiter.resume(returning: BackendTransportError(.notReady)) }
        failureWaiters.removeAll()
        let shutdownGrace: Duration = sshTunnelsSupported ? .seconds(6) : databaseToolsSupported ? .seconds(4) : .seconds(2)
        let deadline = Task { [weak self] in
            do { try await Task.sleep(for: shutdownGrace) } catch { return }
            await self?.forceExitIfNeeded()
        }
        var acknowledged = false
        if exit == nil, failure == nil {
            acknowledged = (try? await send(.shutdown(), lifecycle: true))?.type == "shutdown.ack"
        }
        writer?.close()
        _ = await waitForExit()
        deadline.cancel()
        await outputReader?.value
        _ = await errorReader?.value
        return Shutdown(acknowledged: acknowledged, forced: wasForced)
    }

    private func send(_ command: BackendCommand, lifecycle: Bool = false, captureAdmission: ExplainCollectorAdmission? = nil,
                      onEvent: (@Sendable (BackendMessage) -> Void)? = nil) async throws -> BackendMessage {
        if let failure { throw failure }
        guard lifecycle || (ready && !shuttingDown), let writer else {
            throw BackendTransportError(.notReady)
        }
        guard BackendMessage.validID(command.requestId), command.terminalType != nil else {
            throw BackendRequestError.invalidCommand
        }
        guard !usedRequestIDs.contains(command.requestId) else {
            throw BackendRequestError.duplicateRequest
        }
        var data: Data
        do { data = try JSONEncoder().encode(command) }
        catch { throw BackendRequestError.encodingFailed }
        guard data.count <= BackendProtocol.maxFrameBytes else { throw BackendRequestError.frameTooLarge }
        data.append(0x0A)
        let frame = data
        if captureAdmission != nil { try checkCaptureAdmission(captureAdmission) }
        return try await withCheckedThrowingContinuation { continuation in
            do {
                let enqueue = {
                    self.usedRequestIDs.insert(command.requestId)
                    self.pending[command.requestId] = Pending(command: command, continuation: continuation, onEvent: onEvent)
                    writer.write(frame, captureAdmission: captureAdmission) { [weak self] success, cancelled in
                        if cancelled { Task { await self?.captureWasNotDispatched(command.requestId) } }
                        else if !success { Task { await self?.fail(BackendTransportError(.writeFailed)) } }
                    }
                }
                if let captureAdmission {
                    try captureAdmission.whileWaiting { try Task.checkCancellation(); enqueue() }
                } else { enqueue() }
            } catch { continuation.resume(throwing: BackendRequestError.cancelledBeforeDispatch) }
        }
    }

    private func checkCaptureAdmission(_ admission: ExplainCollectorAdmission?) throws {
        do { try Task.checkCancellation(); try admission?.whileWaiting {} }
        catch { throw BackendRequestError.cancelledBeforeDispatch }
    }

    private func captureWasNotDispatched(_ requestID: String) {
        guard let request = pending.removeValue(forKey: requestID) else { return }
        request.continuation.resume(throwing: BackendRequestError.cancelledBeforeDispatch)
    }

    @inline(never)
    private func validateDuckDBRunToFileCommand(_ command: BackendCommand, session: String) throws {
        if let export = command.export {
            guard supportsDuckDBRunToFile(sessionId: session, format: export.format), DuckDBRunToFileAdmission.admits(export),
                  let query = command.queryId, let sql = command.sql, !sql.isEmpty,
                  let authorization = command.authorization, BackendMessage.validID(query), BackendMessage.validID(authorization),
                  command == BackendCommand(type: "execute", requestId: command.requestId, sessionId: session,
                    queryId: query, sql: sql, stream: command.stream, resultValues: NativeValue.format,
                    export: export, authorization: authorization) else { throw BackendRequestError.invalidCommand }
        }
        if let operations = command.operations, operations.contains(where: { $0.export != nil }) {
            guard command.type == "operation.assess", operations.count == 1,
                  let operation = operations.first, let export = operation.export,
                  supportsDuckDBRunToFile(sessionId: session, format: export.format), DuckDBRunToFileAdmission.admits(export),
                  let sql = operation.sql, !sql.isEmpty,
                  operation == .init(type: "execute", sql: sql, export: export) else { throw BackendRequestError.invalidCommand }
        }
    }

    private func supportsDuckDBStructure(_ scope: DuckDBStructureScope) -> Bool {
        switch scope {
        case .table: duckDBStructureCreateSupported
        case .artIndex: duckDBARTIndexSupported
        case .artIndexDrop: duckDBARTIndexDropSupported
        case .payloadWiden: duckDBPayloadWidenSupported
        case .columnAppend: duckDBColumnAppendSupported
        case .columnRename: duckDBColumnRenameSupported
        case .tableActions: duckDBTableActionsSupported
        case .sequenceCreate: duckDBSequenceCreateSupported
        case .enumCreate: duckDBEnumCreateSupported
        case .reconstruction: duckDBReconstructionSupported
        }
    }

    @inline(never)
    private func validateDuckDBConnect(_ reply: BackendMessage, connection: ConnectionSettings?) -> Bool {
        let capabilities = Set(reply.capabilities ?? [])
        let reviewedWrites = connection?.duckdb?.reviewedWrites == true
        let expectsAgentIdentity = connection?.duckdbFileIdentity != nil
        let explains = capabilities.contains(DuckDBExplainAdmission.capability)
        let creates = capabilities.contains(DuckDBStructureCreateAdmission.capability)
        let indexCreate = capabilities.contains(DuckDBARTIndexAdmission.capability)
        let indexDrop = capabilities.contains(DuckDBARTIndexAdmission.dropCapability)
        let payloadWiden = capabilities.contains(DuckDBPayloadWidenAdmission.capability)
        let atomicCreate = capabilities.contains(DuckDBAtomicCreateMigrationAdmission.capability)
        let atomicCreateGroup = capabilities.contains(DuckDBAtomicCreateMigrationAdmission.groupCapability)
        let atomicCreateAppend = capabilities.contains(DuckDBAtomicCreateMigrationAdmission.createAppendCapability)
        if connection?.sessionPurpose == DuckDBAtomicCreateMigrationAdmission.purpose {
            var expected = DuckDBAtomicCreateMigrationAdmission.ownerCapabilities
            if duckDBTypedStructureCreateSupported, capabilities.contains(DuckDBStructureCreateAdmission.typedCapability) {
                expected.insert(DuckDBStructureCreateAdmission.typedCapability)
            }
            if duckDBAtomicCreateGroupSupported, atomicCreateGroup {
                expected.insert(DuckDBAtomicCreateMigrationAdmission.groupCapability)
            }
            if duckDBAtomicCreateAppendSupported, atomicCreateAppend {
                expected.insert(DuckDBAtomicCreateMigrationAdmission.createAppendCapability)
            }
            return duckDBAtomicCreateMigrationSupported && duckDBReviewedWritesSupported && reviewedWrites &&
                !expectsAgentIdentity && connection?.policy.readOnly == false &&
                reply.capabilities?.count == expected.count && capabilities == expected &&
                reply.transactionStatus == .idle && reply.explainSupport == nil
        }
        let columnAppend = capabilities.contains(DuckDBColumnAppendAdmission.capability)
        let columnRename = capabilities.contains(DuckDBColumnRenameAdmission.capability)
        if let purpose = connection?.sessionPurpose, let scope = DuckDBStructureScope(rawValue: purpose) {
            var expected = scope.dedicatedCapabilities
            if scope == .table, duckDBTypedStructureCreateSupported,
               capabilities.contains(DuckDBStructureCreateAdmission.typedCapability) {
                expected.insert(DuckDBStructureCreateAdmission.typedCapability)
            }
            return supportsDuckDBStructure(scope) && duckDBReviewedWritesSupported && reviewedWrites && !expectsAgentIdentity &&
                reply.capabilities?.count == expected.count && capabilities == expected &&
                reply.transactionStatus == .idle && reply.explainSupport == nil
        }
        if connection?.sessionPurpose == DuckDBValueSearchAdmission.purpose {
            let offersReopen = capabilities.contains(DuckDBValueSearchAdmission.reopenCapability)
            let offersScalars = capabilities.contains(DuckDBValueSearchAdmission.scalarCapability)
            return duckDBValueSearchSupported && duckDBReadOnlySupported && nativeResultValuesSupported &&
                !reviewedWrites && !expectsAgentIdentity && connection?.policy.readOnly == true &&
                (!offersReopen || supportsDuckDBSearchMatchOpen() && connection?.duckdbSearchMatches == true) &&
                (!capabilities.contains(DuckDBSearchPredicates.capability) ||
                    supportsDuckDBSearchPredicates() && connection?.duckdbSearchPredicates == true) &&
                (!capabilities.contains(DuckDBSearchPreview.capability) ||
                    supportsDuckDBSearchPreview() && connection?.duckdbSearchPreview == true) &&
                (!capabilities.contains(DuckDBValueSearchAdmission.relationCapability) ||
                    supportsDuckDBSearchRelations() && connection?.duckdbSearchRelations == true) &&
                (!offersScalars || supportsDuckDBSearchScalarMatches() && connection?.duckdbSearchScalarMatches == true) &&
                DuckDBValueSearchAdmission.validOwner(reply.capabilities ?? []) && reply.transactionStatus == .idle &&
                reply.explainSupport == nil && DuckDBCatalogAdmission.capabilities.isSubset(of: duckDBCatalogCapabilities)
        }
        if connection?.sessionPurpose == DuckDBSchemaWatchAdmission.purpose {
            return supportsDuckDBSchemaWatch() && !reviewedWrites && !expectsAgentIdentity &&
                connection?.policy.readOnly == true && reply.capabilities?.count == DuckDBSchemaWatchAdmission.ownerCapabilities.count &&
                capabilities == DuckDBSchemaWatchAdmission.ownerCapabilities && reply.transactionStatus == .idle && reply.explainSupport == nil
        }
        let boundQueries = capabilities.contains(DuckDBQueryParameters.queryCapability)
        if capabilities.contains(DuckDBQueryParameters.exactCapability), !duckDBExactParametersSupported || !boundQueries { return false }
        let boundPlans = capabilities.contains(DuckDBQueryParameters.explainCapability)
        let ordinaryReadOnly = !reviewedWrites && !expectsAgentIdentity && connection?.sessionPurpose == nil &&
            connection?.policy.readOnly == true && reply.transactionStatus == .idle
        if connection?.duckdbScalarParameters != nil || capabilities.contains(DuckDBQueryParameters.scalarCapability) {
            guard supportsDuckDBScalarParameters(), ordinaryReadOnly, connection?.duckdbScalarParameters == true,
                  connection?.duckdbLinkOwner == nil, connection?.duckdbSearchMatchOpen == nil,
                  boundQueries, capabilities.contains(DuckDBQueryParameters.exactCapability),
                  capabilities.contains(DuckDBQueryParameters.scalarCapability) else { return false }
        }
        if capabilities.contains(DuckDBCatalogAdmission.viewFilterCapability) {
            guard ordinaryReadOnly, duckDBCatalogCapabilities.contains(DuckDBCatalogAdmission.viewFilterCapability),
                  DuckDBCatalogAdmission.supportsViewFilters(capabilities) else { return false }
        }
        if capabilities.contains(DuckDBIncomingRelationsAdmission.exactCapability) {
            guard ordinaryReadOnly, duckDBCatalogCapabilities.contains(DuckDBIncomingRelationsAdmission.exactCapability),
                  DuckDBIncomingRelationsAdmission.supportsExact(capabilities) else { return false }
        }
        if capabilities.contains(DuckDBCatalogAdmission.completionCapability),
           !ordinaryReadOnly || !capabilities.contains(DuckDBCatalogAdmission.catalogCapability) { return false }
        if capabilities.contains(DuckDBProfileRepresentations.capability) {
            guard ordinaryReadOnly, DuckDBCatalogAdmission.supportsExact(capabilities),
                  duckDBCatalogCapabilities.contains(DuckDBProfileRepresentations.capability) else { return false }
        }
        if capabilities.contains(DuckDBCatalogAdmission.exactCapability) || capabilities.contains(DuckDBCatalogAdmission.cursorCapability) {
            guard ordinaryReadOnly, DuckDBCatalogAdmission.supportsExact(capabilities),
                  duckDBCatalogCapabilities.contains(DuckDBCatalogAdmission.exactCapability),
                  !capabilities.contains(DuckDBCatalogAdmission.cursorCapability) ||
                    duckDBCatalogCapabilities.contains(DuckDBCatalogAdmission.cursorCapability) else { return false }
        }
        let workingCopy = capabilities.contains(DuckDBExplainAdmission.workingCopyCapability)
        let rawExplain = capabilities.contains(DuckDBExplainAdmission.rawFormatsCapability)
        let workingCopyCTE = capabilities.contains(DuckDBExplainAdmission.workingCopyCTECapability)
        if capabilities.contains(DuckDBExplainAdmission.workingCopyDMLCapability),
           !workingCopyCTE || !boundPlans || !duckDBWorkingCopyDMLSupported { return false }
        let pagedCatalog = capabilities.contains(DuckDBCatalogAdmission.metadataCapability)
        if capabilities.contains(DuckDBCatalogAdmission.discoveryCapability), !pagedCatalog || !ordinaryReadOnly { return false }
        if capabilities.contains(DuckDBCatalogAdmission.keyMetadataCapability),
           !pagedCatalog || !ordinaryReadOnly || !duckDBCatalogCapabilities.contains(DuckDBCatalogAdmission.keyMetadataCapability) { return false }
        if capabilities.contains(DuckDBCatalogAdmission.relationMetadataCapability),
           !pagedCatalog || !ordinaryReadOnly || !capabilities.contains(DuckDBCatalogAdmission.indexCapability) ||
            !duckDBCatalogCapabilities.contains(DuckDBCatalogAdmission.relationMetadataCapability) { return false }
        if capabilities.contains(DuckDBSchemaWatchAdmission.readOnlySourceCapability) {
            guard ordinaryReadOnly, supportsDuckDBSchemaWatch(),
                  duckDBCatalogCapabilities.contains(DuckDBSchemaWatchAdmission.readOnlySourceCapability),
                  DuckDBSchemaWatchAdmission.allowsReadOnlySource(capabilities) else { return false }
        }
        let ordinaryManaged = reviewedWrites && !expectsAgentIdentity &&
            connection?.sessionPurpose == nil && connection?.policy.readOnly == false && reply.transactionStatus == .idle
        if capabilities.contains(DuckDBCheckpoint.capability),
           !duckDBCheckpointSupported || !ordinaryManaged || !capabilities.contains(DuckDBReviewedWriteAdmission.capability) { return false }
        if capabilities.contains(DuckDBSearchPredicates.capability) {
            guard ordinaryReadOnly, connection?.duckdbSearchMatchOpen != nil,
                  supportsDuckDBSearchPredicates(), DuckDBCatalogAdmission.supportsFilters(capabilities) else { return false }
        }
        if capabilities.contains(LogicalRelationship.duckDBLinkCapability) || connection?.duckdbLinkOwner != nil {
            guard ordinaryReadOnly, duckDBLogicalLinkSupported,
                  capabilities.contains(LogicalRelationship.duckDBLinkCapability),
                  DuckDBCatalogAdmission.supportsFilters(capabilities) else { return false }
            if let origin = connection?.duckdbLinkOwner, reply.sessionId == origin { return false }
        }
        if capabilities.contains(DuckDBLocalMonitor.capability) {
            guard sessionMonitorSupported, duckDBLocalMonitorSupported, ordinaryReadOnly || ordinaryManaged,
                  capabilities.contains(DuckDBCatalogAdmission.catalogCapability) else { return false }
        }
        if capabilities.contains(DuckDBAtomicCreateMigrationAdmission.createAppendGroupCapability),
           !duckDBAtomicCreateAppendGroupSupported || !ordinaryManaged || !atomicCreateGroup || !atomicCreateAppend { return false }
        if capabilities.contains(DuckDBAtomicCreateMigrationAdmission.afterCapability),
           !duckDBAtomicMigrationAfterSupported || !ordinaryManaged || !atomicCreate || !atomicCreateGroup { return false }
        if capabilities.contains(DuckDBAtomicCreateMigrationAdmission.columnsCapability),
           !duckDBAtomicMigrationColumnsSupported || !ordinaryManaged ||
            !capabilities.contains(DuckDBAtomicCreateMigrationAdmission.createAppendGroupCapability) { return false }
        if capabilities.contains(DuckDBExplainAdmission.additionalRawFormatsCapability),
           !rawExplain || !duckDBAdditionalRawExplainFormatsSupported { return false }
        if capabilities.contains(DuckDBSequenceCreate.capability),
           !duckDBSequenceCreateSupported || !ordinaryManaged || !capabilities.contains(DuckDBColumnDefinition.capability) ||
           !capabilities.contains(DuckDBStructureCreateAdmission.typedCapability) { return false }
        if capabilities.contains(DuckDBEnumCreate.capability),
           !duckDBEnumCreateSupported || !ordinaryManaged || !capabilities.contains(DuckDBColumnDefinition.capability) ||
           !capabilities.contains(DuckDBStructureCreateAdmission.typedCapability) { return false }
        if capabilities.contains(DuckDBTableActions.capability),
           !duckDBTableActionsSupported || !ordinaryManaged || !capabilities.contains(DuckDBReconstructionAdmission.metadataCapability) ||
           !capabilities.contains(DuckDBARTIndexAdmission.expressionCapability) { return false }
        if capabilities.contains(DuckDBReconstructionAdmission.viewsCapability),
           !duckDBReconstructionViewsSupported || !ordinaryManaged ||
           !capabilities.contains(DuckDBReconstructionAdmission.metadataCapability) { return false }
        if capabilities.contains(DuckDBReconstructionAdmission.checksCapability),
           !duckDBReconstructionChecksSupported || !ordinaryManaged ||
           !capabilities.contains(DuckDBReconstructionAdmission.metadataCapability) { return false }
        if capabilities.contains(DuckDBReconstructionAdmission.metadataCapability),
           !duckDBReconstructionMetadataSupported || !ordinaryManaged ||
           !capabilities.contains(DuckDBReconstructionAdmission.capability) ||
           !capabilities.contains(DuckDBColumnDefinition.capability) { return false }
        if capabilities.contains(DuckDBReconstructionAdmission.capability),
           !duckDBReconstructionSupported || !ordinaryManaged { return false }
        if capabilities.contains(DuckDBReviewedWriteAdmission.foreignKeyCapability) {
            guard duckDBReviewedForeignKeySupported, ordinaryManaged,
                  DuckDBReviewedWriteAdmission.supportsForeignKeyPicker(capabilities) else { return false }
        }
        if capabilities.contains(DuckDBReviewedWriteAdmission.tableRowsCapability) {
            guard duckDBReviewedTableRowsSupported, ordinaryManaged,
                  DuckDBReviewedWriteAdmission.supportsTableRows(capabilities) else { return false }
        }
        if capabilities.contains(DuckDBReviewedWriteAdmission.scalarRowsCapability) {
            guard duckDBReviewedScalarRowsSupported, ordinaryManaged,
                  DuckDBReviewedWriteAdmission.supportsScalarRows(capabilities) else { return false }
        }
        if capabilities.contains(DuckDBReviewedWriteAdmission.typedRowsCapability) {
            guard duckDBReviewedTypedRowsSupported, ordinaryManaged,
                  DuckDBReviewedWriteAdmission.supportsTypedRows(capabilities) else { return false }
        }
        return !capabilities.contains(DuckDBSchemaWatchAdmission.capability) &&
            !capabilities.contains(DuckDBValueSearchAdmission.capability) && !capabilities.contains(DuckDBValueSearchAdmission.reopenCapability) &&
            !capabilities.contains(DuckDBValueSearchAdmission.scalarCapability) &&
            !capabilities.contains(DuckDBValueSearchAdmission.relationCapability) && !capabilities.contains(DuckDBSearchPreview.capability) &&
            (!boundQueries || queryParametersSupported && ordinaryReadOnly) &&
            (!boundPlans || boundQueries && explains && explainParametersSupported) &&
            (!workingCopy || ordinaryReadOnly && explains && duckDBWorkingCopyExplainSupported) &&
            (!rawExplain || ordinaryReadOnly && explains && duckDBRawExplainFormatsSupported) &&
            (!workingCopyCTE || workingCopy && duckDBWorkingCopyExplainCTESupported) &&
            (!capabilities.contains(DuckDBTuningTrial.capability) || duckDBTuningTrialSupported && capabilities.contains(TuningInspectRequest.duckDBCapability)) &&
            (!capabilities.contains(TuningInspectRequest.duckDBCapability) || ordinaryReadOnly && explains && tuningSupported && duckDBTuningInspectSupported) &&
            (!capabilities.contains(DuckDBCatalogAdmission.sortCapability) ||
                ordinaryReadOnly && DuckDBCatalogAdmission.supportsSorting(capabilities)) &&
            pagedCatalog == capabilities.contains("catalogMetadataV1") &&
            (!pagedCatalog || duckDBCatalogMetadataSupported && ordinaryReadOnly &&
                capabilities.contains(DuckDBCatalogAdmission.catalogCapability)) &&
            (!capabilities.contains(DuckDBCatalogAdmission.indexCapability) || !expectsAgentIdentity &&
                connection?.sessionPurpose == nil && capabilities.contains(DuckDBCatalogAdmission.catalogCapability)) &&
            (!capabilities.contains(DuckDBStorageInfoAdmission.managedCapability) || ordinaryManaged &&
                duckDBCatalogCapabilities.contains(DuckDBStorageInfoAdmission.managedCapability) &&
                DuckDBStorageInfoAdmission.supports(capabilities)) &&
            (!capabilities.contains(DuckDBStorageInfoAdmission.capability) || ordinaryReadOnly &&
                duckDBCatalogCapabilities.contains(DuckDBStorageInfoAdmission.capability) &&
                DuckDBStorageInfoAdmission.supports(capabilities)) &&
            (!capabilities.contains(DuckDBIncomingRelationsAdmission.capability) || ordinaryReadOnly &&
                DuckDBIncomingRelationsAdmission.ownerCapabilities.isSubset(of: capabilities)) &&
            (!capabilities.contains(DuckDBCatalogAdmission.sampleCapability) || !expectsAgentIdentity &&
                connection?.sessionPurpose == nil && reply.transactionStatus == .idle && nativeResultValuesSupported &&
                DuckDBCatalogAdmission.sampleCapabilities.isSubset(of: capabilities)) &&
            (!creates || duckDBStructureCreateSupported && reviewedWrites && !expectsAgentIdentity) &&
            (!capabilities.contains(DuckDBStructureCreateAdmission.typedCapability) ||
                duckDBTypedStructureCreateSupported && ordinaryManaged && creates) &&
            (!capabilities.contains(DuckDBColumnDefinition.capability) ||
                duckDBColumnDefinitionsSupported && ordinaryManaged && capabilities.contains(DuckDBStructureCreateAdmission.typedCapability)) &&
            (!indexCreate || duckDBARTIndexSupported && ordinaryManaged) &&
            (!indexDrop || duckDBARTIndexDropSupported && ordinaryManaged) &&
            (!capabilities.contains(DuckDBARTIndexAdmission.expressionCapability) ||
                duckDBARTExpressionSupported && ordinaryManaged && indexCreate && indexDrop) &&
            (!payloadWiden || duckDBPayloadWidenSupported && ordinaryManaged) &&
            (!atomicCreate || duckDBAtomicCreateMigrationSupported && ordinaryManaged) &&
            (!atomicCreateGroup || duckDBAtomicCreateGroupSupported && ordinaryManaged && atomicCreate) &&
            (!atomicCreateAppend || duckDBAtomicCreateAppendSupported && ordinaryManaged && atomicCreate && columnAppend) &&
            (!columnAppend || duckDBColumnAppendSupported && ordinaryManaged) &&
            (!columnRename || duckDBColumnRenameSupported && ordinaryManaged) &&
            capabilities.contains(DuckDBReviewedWriteAdmission.capability) == reviewedWrites &&
            capabilities.contains(duckDBReadOnlyCapability) == !reviewedWrites &&
            (!reviewedWrites || duckDBReviewedWritesSupported) &&
            (!capabilities.contains(DuckDBReviewedWriteAdmission.rowsCapability) || (reviewedWrites && duckDBReviewedRowsSupported)) &&
            capabilities.contains(DuckDBAgentFileIdentity.capability) == expectsAgentIdentity &&
            (!capabilities.contains(DuckDBCatalogAdmission.filterCapability) ||
                (DuckDBCatalogAdmission.supportsFilters(capabilities) && !expectsAgentIdentity)) &&
            (!capabilities.contains(DuckDBBackupRequest.capability) || (duckDBBackupSupported && !expectsAgentIdentity && !reviewedWrites)) &&
            (!capabilities.contains(DuckDBBackupKind.logical.capability) ||
                (duckDBLogicalBackupSupported && !expectsAgentIdentity && !reviewedWrites &&
                 connection?.sessionPurpose == nil && connection?.policy.readOnly == true && reply.transactionStatus == .idle)) &&
            (!capabilities.contains(DuckDBRunToFileAdmission.capability) ||
                (supportsDuckDBRunToFile() && !expectsAgentIdentity && !reviewedWrites && capabilities.contains(NativeValue.capability) &&
                 connection?.sessionPurpose == nil && connection?.policy.readOnly == true && reply.transactionStatus == .idle)) &&
            (!capabilities.contains(DuckDBRunToFileAdmission.parquetCapability) ||
                (duckDBParquetRunToFileSupported && capabilities.contains(DuckDBRunToFileAdmission.capability))) &&
            explains == capabilities.contains("visualExplainV1") &&
            explains == (reply.explainSupport != nil) &&
            (!explains || (duckDBExplainSupported && !reviewedWrites && !expectsAgentIdentity &&
                connection?.sessionPurpose == nil && connection?.policy.readOnly == true && reply.transactionStatus == .idle &&
                reply.explainSupport?.engine == .duckdb && reply.explainSupport?.valid == true)) &&
            capabilities.intersection(DuckDBCatalogAdmission.negotiatedCapabilities).isSubset(of: duckDBCatalogCapabilities)
    }

    @inline(never)
    private func validateDuckDBReviewedWriteCommand(_ command: BackendCommand, capabilities: Set<String>) throws {
        if command.type == "changes.preview" || command.type == "changes.apply" {
            guard duckDBReviewedWritesSupported, capabilities.contains(DuckDBReviewedWriteAdmission.capability),
                  let changes = command.changes, DuckDBReviewedWriteAdmission.admits(changes,
                    supportsTypedRows: DuckDBReviewedWriteAdmission.supportsTypedRows(capabilities),
                    supportsScalarRows: DuckDBReviewedWriteAdmission.supportsScalarRows(capabilities),
                    supportsTableRows: DuckDBReviewedWriteAdmission.supportsTableRows(capabilities)),
                  !DuckDBReviewedWriteAdmission.needsRowsCapability(changes) || capabilities.contains(DuckDBReviewedWriteAdmission.rowsCapability),
                  let session = command.sessionId, let query = command.queryId, BackendMessage.validID(query) else {
                throw BackendRequestError.invalidCommand
            }
            var expected = BackendCommand(type: command.type, requestId: command.requestId, sessionId: session, queryId: query, changes: changes)
            if command.type == "changes.apply", let authorization = command.authorization, BackendMessage.validID(authorization) {
                expected.authorization = authorization
            }
            guard command == expected, command.type == "changes.preview" || expected.authorization != nil else {
                throw BackendRequestError.invalidCommand
            }
        }
        if command.type == "operation.assess", let operations = command.operations,
           operations.contains(where: { $0.type == "changes.apply" }) {
            guard duckDBReviewedWritesSupported, capabilities.contains(DuckDBReviewedWriteAdmission.capability),
                  operations.count == 1, let changes = operations[0].changes, DuckDBReviewedWriteAdmission.admits(changes,
                    supportsTypedRows: DuckDBReviewedWriteAdmission.supportsTypedRows(capabilities),
                    supportsScalarRows: DuckDBReviewedWriteAdmission.supportsScalarRows(capabilities),
                    supportsTableRows: DuckDBReviewedWriteAdmission.supportsTableRows(capabilities)),
                  !DuckDBReviewedWriteAdmission.needsRowsCapability(changes) || capabilities.contains(DuckDBReviewedWriteAdmission.rowsCapability),
                  let session = command.sessionId, let query = command.queryId, BackendMessage.validID(query),
                  command == BackendCommand(type: "operation.assess", requestId: command.requestId, sessionId: session,
                      queryId: query, operations: [OperationRequest(type: "changes.apply", changes: changes)]) else {
                throw BackendRequestError.invalidCommand
            }
        }
    }

    @inline(never)
    private func validateDuckDBBrowseSource(_ reply: BackendMessage, command: BackendCommand, capabilities: Set<String>) throws {
        if let cursor = reply.nextCursor {
            guard command.catalog?.kind == "browse", command.catalog?.objectKind == "table",
                  capabilities.contains(DuckDBCatalogAdmission.cursorCapability), DuckDBCatalogAdmission.validCursor(cursor),
                  cursor != command.catalog?.cursor, reply.type == "query.result", reply.connected != false,
                  reply.transactionStatus == .idle, reply.truncated != true,
                  reply.rowCount == 200, reply.displayedRowCount == 200, reply.nativeValues?.count == 200,
                  reply.source == nil else { throw BackendTransportError(.invalidMessage) }
        }
        let sources = [reply.source].compactMap { $0 } + (reply.resultSets ?? []).compactMap(\.source)
        guard !sources.isEmpty else { return }
        guard duckDBReviewedWritesSupported, capabilities.contains(DuckDBReviewedWriteAdmission.capability),
              command.type == "catalog", let request = command.catalog, request.kind == "browse", request.objectKind == "table",
              let schema = request.schema, let table = request.object, reply.connected != false, reply.transactionStatus == .idle,
              sources.allSatisfy({ source in
                  DuckDBReviewedWriteAdmission.sourceMatches(source, schema: schema, table: table) &&
                      (!source.columns.contains(where: \.generated) || DuckDBReviewedWriteAdmission.supportsTableRows(capabilities)) &&
                      (!DuckDBReviewedWriteAdmission.needsScalarRows(source.columns.map(\.nativeType)) ||
                          DuckDBReviewedWriteAdmission.supportsScalarRows(capabilities)) &&
                      (!DuckDBReviewedWriteAdmission.needsTypedRows(source.columns.map(\.nativeType),
                          keyPositions: source.columns.map(\.primaryKey)) ||
                          DuckDBReviewedWriteAdmission.supportsTypedRows(capabilities))
              }) else {
            throw BackendTransportError(.invalidMessage)
        }
    }

    private func receive(_ reply: BackendMessage) {
        guard failure == nil else { return }
        guard var request = pending[reply.requestId] else {
            fail(BackendTransportError(.invalidMessage))
            return
        }
        let command = request.command
        guard (command.sessionId == nil || command.sessionId == reply.sessionId),
              (command.queryId == nil || command.queryId == reply.queryId) else {
            fail(BackendTransportError(.invalidMessage))
            return
        }
        if command.type == "connect", reply.type == "connect.result", reply.engine != command.connection?.engine {
            fail(BackendTransportError(.invalidMessage))
            return
        }
        if command.type == "connect", reply.type == "connect.result", reply.engine == .duckdb,
           !validateDuckDBConnect(reply, connection: command.connection) ||
            !DuckDBOperationSupport.accepts(reply, for: command, advertised: supportsDuckDBOperations()) {
            fail(BackendTransportError(.invalidMessage))
            return
        }
        if reply.type == "query.started", (["execute", "command.execute", "explain.run", "monitor.snapshot", "monitor.schema", "catalog", "catalog.page", "catalog.batch", "catalog.close", "changes.preview", "changes.apply"].contains(command.type) || command.isCheckpointCommand || DuckDBBackupKind(rawValue: command.type) != nil || command.type.hasPrefix("structure.") || command.type.hasPrefix("import.") || command.type.hasPrefix("tuning.")), !request.started {
            request.started = true
            pending[reply.requestId] = request
            request.onEvent?(reply)
            return
        }
        if reply.type == "query.progress" {
            guard command.export != nil, request.started, let sequence = reply.sequence, sequence == request.streamSequence + 1 else { fail(BackendTransportError(.invalidMessage)); return }
            request.streamSequence = sequence
            pending[reply.requestId] = request
            do { try acknowledgeChunk(reply) } catch { fail(BackendTransportError(.invalidMessage)); return }
            request.onEvent?(reply)
            return
        }
        if reply.type == "query.chunk" {
            do {
                guard command.stream == true, request.started else { throw BackendTransportError(.invalidMessage) }
                try appendChunk(reply, request: &request)
                pending[reply.requestId] = request
                try acknowledgeChunk(reply)
            } catch { fail(BackendTransportError(.invalidMessage)) }
            return
        }
        guard reply.type == command.terminalType || reply.type == "error" else {
            fail(BackendTransportError(.invalidMessage))
            return
        }
        if command.type == "duckdb.create", reply.type == "error", !reply.validDuckDBCreationTerminal {
            fail(BackendTransportError(.invalidMessage))
            return
        }
        // Match structure terminals against the original owner before a disconnect retires it.
        do {
            let structureReceipt = try validateStructureReply(reply, command: command, started: request.started)
            let terminal = try hydrate(reply, request: request)
            try completeTerminal(terminal, request: request, structureReceipt: structureReceipt)
        } catch let error as BackendTransportError {
            fail(error)
        } catch {
            fail(BackendTransportError(.invalidMessage))
        }
    }

    // Keep stream hydration, capability updates, and receipt storage in
    // separate stack frames on the helper reader's cooperative worker.
    private func completeTerminal(_ reply: BackendMessage, request: Pending, structureReceipt: StructureReceiptAdmission) throws {
        if request.command.hasCheckpointIntent {
            try duckDBCheckpoints.receive(reply, for: request.command, started: request.started)
        }
        try validateTerminalTuningAndExplain(reply, request: request)
        try validateDuckDBRunToFilePayload(reply, request: request)
        try validateDuckDBLogicalRestoreTerminal(reply, command: request.command)
        try validateDuckDBStructureTerminal(reply, request: request)
        try updateTerminalSession(reply, command: request.command)
        try validateOwnedTerminalPayload(reply, request: request)
        retainTerminalStructureReceipts(reply, command: request.command, admission: structureReceipt)
        pending.removeValue(forKey: reply.requestId)
        if reply.type == "error" {
            request.continuation.resume(throwing: BackendRemoteError(reply: reply))
        } else {
            request.continuation.resume(returning: reply)
        }
    }

    @inline(never)
    private func validateDuckDBLogicalRestoreTerminal(_ reply: BackendMessage, command: BackendCommand) throws {
        if command.type == "hello" {
            if isDuckDBLogicalRestoreWorker {
                guard reply == BackendMessage(type: "hello.ack", requestId: command.requestId, protocolVersion: BackendProtocol.version,
                    capabilities: [DuckDBLogicalRestoreProtocol.capability]) else { throw BackendTransportError(.invalidMessage) }
                duckDBLogicalRestorePhase = .ready
            } else if reply.capabilities?.contains(DuckDBLogicalRestoreProtocol.capability) == true {
                throw BackendTransportError(.invalidMessage)
            }
        }
        if isDuckDBLogicalRestoreWorker, DuckDBLogicalRestoreProtocol.isRestoreCommand(command.type) {
            guard duckDBLogicalRestorePhase != nil else { throw BackendTransportError(.invalidMessage) }
            try duckDBLogicalRestorePhase?.receive(reply, command: command)
        }
    }

    @inline(never)
    private func validateDuckDBStructureTerminal(_ reply: BackendMessage, request: Pending) throws {
        guard let session = request.command.sessionId else { return }
        if let inspection = request.command.structure?.migration?.duckDBInspection {
            guard reply.type != "error" else { return }
            guard request.started, reply.connected == true, reply.transactionStatus == .idle,
                  reply.structure?.migration?.duckDBInspection?.matches(inspection) == true else {
                throw BackendTransportError(.invalidMessage)
            }
            return
        }
        if var owner = duckDBAtomicCreateMigrationOwners[session] {
            try owner.receive(reply, command: request.command, started: request.started)
            if reply.type == "disconnect.ack" || reply.type == "structure.migration.close.result" {
                duckDBAtomicCreateMigrationOwners.removeValue(forKey: session)
            } else {
                duckDBAtomicCreateMigrationOwners[session] = owner
            }
        } else if let owner = duckDBStructureCreateOwners[session] {
            var updated = owner
            try updated.receive(reply, command: request.command, started: request.started)
            if reply.type == "disconnect.ack" || reply.type == "structure.close.result" {
                duckDBStructureCreateOwners.removeValue(forKey: session)
            } else {
                duckDBStructureCreateOwners[session] = updated
            }
        } else if reply.structure?.baseline?.engine == "duckdb" || reply.structure?.outcome?.observed?.engine == "duckdb" {
            throw BackendTransportError(.invalidMessage)
        }
    }

    @inline(never)
    private func validateTerminalTuningAndExplain(_ reply: BackendMessage, request: Pending) throws {
        let command = request.command
        if command.type.hasPrefix("tuning."), reply.type != "error" {
            guard request.started, let session = command.sessionId, let owner = sessionTuningSupport[session] else { throw BackendTransportError(.invalidMessage) }
            try TuningTransportAdmission.validateReply(reply, command: command, owner: owner)
        }
        if command.type == "operation.assess", reply.type != "error", let operation = command.operations?.first,
           operation.tuningValidation != nil || operation.tuningSetting != nil {
            guard let assessment = reply.assessment, assessment.operations.count == 1, assessment.operations[0].explain == nil,
                  ["confirm", "deny"].contains(assessment.decision), let session = command.sessionId else { throw BackendTransportError(.invalidMessage) }
            if operation.tuningValidation?.duckDBTrial != nil {
                guard assessment.policy.readOnly, assessment.operations[0].kind == "read" else { throw BackendTransportError(.invalidMessage) }
            }
            if let setting = operation.tuningSetting {
                guard assessment.decision == "deny" || assessment.operations[0].tuningSetting?.sql == TuningTransportAdmission.settingSQL(setting.valueKiB) &&
                    assessment.operations[0].tuningSetting?.restoreSQL == TuningTransportAdmission.settingSQL(setting.expectedValueKiB) else { throw BackendTransportError(.invalidMessage) }
            } else if assessment.operations[0].tuningSetting != nil { throw BackendTransportError(.invalidMessage) }
            if let authorization = assessment.authorization { tuningGrants.record(authorization, session: session, operation: operation, assessedGeneration: tuningAssessmentGenerations[command.requestId]) }
        }
        // Validate against the live physical owner before a terminal frame can
        // retire its capabilities or disconnect the tab.
        // A frame cannot choose its validation policy by reporting another engine.
        if let result = reply.explain {
            guard let session = command.sessionId, let engine = sessionEngines[session] else { throw BackendTransportError(.invalidMessage) }
            if engine == .mariadb || result.support.dml != nil || result.support.engine == .mariadb {
                guard let owner = sessionExplainDMLSupport[session], result.support == owner,
                      ExplainDMLAdmission.validOwner(support: owner, engine: engine,
                        capabilities: sessionCapabilities[session] ?? [], helperSupports: explainDMLSupported) else {
                    throw BackendTransportError(.invalidMessage)
                }
            }
        }
        // A correlated refusal before execution has no collected DML facts.
        // Keep it a normal remote error without failing other physical owners.
        let refusedDML = command.type == "explain.run" && command.explain?.writeIntent != nil &&
            explainDMLExecutionTargets[command.requestId] != nil && reply.type == "error" &&
            reply.sqlNotExecuted == true && reply.sqlCompleted != true && reply.outcomeUnknown != true &&
            reply.explainDML == nil && reply.explain == nil
        if !refusedDML && (reply.explainDML != nil || reply.explain?.dml != nil || command.explain?.writeIntent != nil) {
            guard command.type == "explain.run", let requested = command.explain, let session = command.sessionId,
                  let owner = sessionExplainDMLSupport[session],
                  ExplainDMLAdmission.validOwner(support: owner, engine: owner.engine,
                    capabilities: sessionCapabilities[session] ?? [], helperSupports: explainDMLSupported),
                  let outcome = reply.explain?.dml ?? reply.explainDML,
                  reply.explain == nil || reply.explain?.support == owner,
                  requested.writeIntent == nil || explainDMLExecutionTargets[command.requestId] == outcome.target,
                  ExplainDMLAdmission.accepts(outcome, request: requested, support: owner,
                    transactionStatus: reply.transactionStatus, connected: reply.connected, sqlCompleted: reply.sqlCompleted,
                    outcomeUnknown: reply.outcomeUnknown, sqlNotExecuted: reply.sqlNotExecuted),
                  outcome.execution == "notExecuted" || request.started else { throw BackendTransportError(.invalidMessage) }
        }
        if command.type == "explain.run", reply.type == "explain.result" {
            guard request.started, let result = reply.explain, result.mode == command.explain?.mode else {
                throw BackendTransportError(.invalidMessage)
            }
            if command.sessionId.flatMap({ sessionEngines[$0] }) == .duckdb || result.support.engine == .duckdb {
                guard let session = command.sessionId, let request = command.explain,
                      supportsDuckDBExplain(sessionId: session), DuckDBExplainAdmission.accepts(request, sessionID: session),
                      request.parameters == nil || supportsDuckDBExplainParameters(sessionId: session, parameters: request.parameters),
                      sessionDuckDBExplainSupport[session] == result.support, reply.transactionStatus == .idle,
                      reply.connected == true, result.format == (request.duckDBFormat?.rawValue ?? "json"), result.options == nil, result.dml == nil,
                      request.duckDBFormat.map({ supportsDuckDBRawExplain(sessionId: session, format: $0) &&
                          reply.sqlCompleted == true && reply.outcomeUnknown != true }) ?? true,
                      result.duckDBWorkingCopy == request.workingCopyStatement,
                      request.duckDBWorkingCopy == nil || supportsDuckDBWorkingCopyExplain(sessionId: session,
                          statement: request.workingCopyStatement, parameters: request.parameters) &&
                        reply.sqlCompleted == true && reply.outcomeUnknown != true else {
                    throw BackendTransportError(.invalidMessage)
                }
            } else if command.explain?.options != nil || result.options != nil || (result.format != nil && result.support.engine != .mariadb) || result.support.notices != nil {
                guard let session = command.sessionId, let owner = sessionExplainOptionSupport[session], result.support == owner,
                      ExplainOptionsAdmission.validOwner(support: owner, engine: result.support.engine,
                        capabilities: sessionCapabilities[session] ?? [], helperSupports: explainOptionsSupported),
                      result.options == command.explain?.options else {
                    throw BackendTransportError(.invalidMessage)
                }
            }
            if result.advancedMetrics != nil || result.nodes.contains(where: { $0.advancedMetrics != nil }) {
                guard let session = command.sessionId, let owner = sessionExplainMetricsSupport[session], result.support == owner,
                      ExplainMetricsAdmission.validOwner(support: owner, engine: result.support.engine,
                        capabilities: sessionCapabilities[session] ?? [], helperSupports: explainMetricsSupported) else {
                    throw BackendTransportError(.invalidMessage)
                }
            }
            let owner = command.sessionId.flatMap { sessionDiagnosticSupport[$0] }
            if owner != nil || result.engineDiagnostic != nil {
                guard engineDiagnosticsSupported, let session = command.sessionId,
                      sessionCapabilities[session]?.contains("engineDiagnosticsV1") == true,
                      let owner, owner.engine == result.support.engine,
                      owner.diagnosticModel == result.engineDiagnostic?.kind,
                      reply.transactionStatus == .unsupported else { throw BackendTransportError(.invalidMessage) }
            }
        }
        if command.type == "operation.assess", let operations = command.operations, let assessment = reply.assessment {
            guard zip(operations, assessment.operations).allSatisfy({ $0.0.tuningSetting != nil || $0.1.tuningSetting == nil }) else { throw BackendTransportError(.invalidMessage) }
            if let session = command.sessionId, sessionEngines[session] == .duckdb,
               let request = operations.first?.explain {
                guard operations.count == 1, supportsDuckDBExplain(sessionId: session),
                      request.parameters == nil || supportsDuckDBExplainParameters(sessionId: session, parameters: request.parameters),
                      request.duckDBFormat.map({ supportsDuckDBRawExplain(sessionId: session, format: $0) }) ?? true,
                      request.duckDBWorkingCopy == nil || supportsDuckDBWorkingCopyExplain(sessionId: session,
                          statement: request.workingCopyStatement, parameters: request.parameters),
                      let owner = sessionDuckDBExplainSupport[session], DuckDBExplainAdmission.accepts(assessment, request: request, owner: owner) else {
                    throw BackendTransportError(.invalidMessage)
                }
            }
            for (operation, assessed) in zip(operations, assessment.operations) {
                guard let requested = operation.explain, let preview = assessed.explain else { continue }
                guard let session = command.sessionId, let engine = sessionEngines[session] else { throw BackendTransportError(.invalidMessage) }
                if engine == .duckdb { continue }
                if preview.support.engine == .duckdb { throw BackendTransportError(.invalidMessage) }
                if engine == .mariadb || requested.writeIntent != nil || preview.dml != nil || preview.support.dml != nil || preview.support.engine == .mariadb {
                    guard let owner = sessionExplainDMLSupport[session], preview.support == owner,
                          ExplainDMLAdmission.validOwner(support: owner, engine: engine,
                            capabilities: sessionCapabilities[session] ?? [], helperSupports: explainDMLSupported),
                          requested.writeIntent == nil || preview.dml != nil else { throw BackendTransportError(.invalidMessage) }
                }
                if requested.options != nil || preview.options != nil || (preview.format != nil && preview.support.engine != .mariadb) || preview.support.notices != nil {
                    guard let session = command.sessionId, let owner = sessionExplainOptionSupport[session], preview.support == owner,
                          ExplainOptionsAdmission.validOwner(support: owner, engine: preview.support.engine,
                            capabilities: sessionCapabilities[session] ?? [], helperSupports: explainOptionsSupported),
                          preview.options == requested.options else {
                        throw BackendTransportError(.invalidMessage)
                    }
                }
            }
        }
        if command.type == "operation.assess", let session = command.sessionId, let operations = command.operations,
           let assessment = reply.assessment {
            explainDMLGrants = explainDMLGrants.filter { $0.value.session != session }
            if let authorization = assessment.authorization, operations.count == 1,
               let requested = operations[0].explain, let target = assessment.operations.first?.explain?.dml,
               let binding = requested.exactBindingData {
                explainDMLGrants[authorization] = ExplainDMLGrant(session: session, request: binding, target: target)
            }
        }
    }

    @inline(never)
    private func updateTerminalSession(_ reply: BackendMessage, command: BackendCommand) throws {
        // The original frame has already validated optional product metadata.
        // Native SwiftUI helpers remain compatible without GPUI product pairing.
        if reply.type == "hello.ack" {
            duckDBCreateSupported = reply.capabilities?.contains(duckDBCreateCapability) == true
            duckDBCheckpointSupported = reply.capabilities?.contains(DuckDBCheckpoint.capability) == true
            duckDBBackupSupported = reply.capabilities?.contains(DuckDBBackupRequest.capability) == true
            duckDBLogicalBackupSupported = reply.capabilities?.contains(DuckDBBackupKind.logical.capability) == true
            duckDBReadOnlySupported = reply.capabilities?.contains(duckDBReadOnlyCapability) == true
            duckDBOperationSupportEnabled = reply.capabilities?.contains(DuckDBOperationSupport.capability) == true
            duckDBValueSearchSupported = reply.capabilities?.contains(DuckDBValueSearchAdmission.capability) == true
            duckDBSearchMatchOpenSupported = reply.capabilities?.contains(DuckDBValueSearchAdmission.reopenCapability) == true
            duckDBSearchPredicatesSupported = reply.capabilities?.contains(DuckDBSearchPredicates.capability) == true
            duckDBSearchRelationsSupported = reply.capabilities?.contains(DuckDBValueSearchAdmission.relationCapability) == true
            duckDBSearchPreviewSupported = reply.capabilities?.contains(DuckDBSearchPreview.capability) == true
            duckDBSearchScalarMatchesSupported = reply.capabilities?.contains(DuckDBValueSearchAdmission.scalarCapability) == true
            duckDBReviewedWritesSupported = reply.capabilities?.contains(DuckDBReviewedWriteAdmission.capability) == true
            duckDBStructureCreateSupported = reply.capabilities?.contains(DuckDBStructureCreateAdmission.capability) == true
            duckDBTypedStructureCreateSupported = reply.capabilities?.contains(DuckDBStructureCreateAdmission.typedCapability) == true
            duckDBColumnDefinitionsSupported = duckDBTypedStructureCreateSupported &&
                reply.capabilities?.contains(DuckDBColumnDefinition.capability) == true
            duckDBARTIndexSupported = reply.capabilities?.contains(DuckDBARTIndexAdmission.capability) == true
            duckDBARTIndexDropSupported = reply.capabilities?.contains(DuckDBARTIndexAdmission.dropCapability) == true
            duckDBARTExpressionSupported = duckDBARTIndexSupported && duckDBARTIndexDropSupported &&
                reply.capabilities?.contains(DuckDBARTIndexAdmission.expressionCapability) == true
            duckDBPayloadWidenSupported = reply.capabilities?.contains(DuckDBPayloadWidenAdmission.capability) == true
            duckDBStructureInspectionSupported = reply.capabilities?.contains(DuckDBInspection.capability) == true
            duckDBAtomicCreateMigrationSupported = reply.capabilities?.contains(DuckDBAtomicCreateMigrationAdmission.capability) == true
            duckDBAtomicCreateGroupSupported = duckDBAtomicCreateMigrationSupported &&
                reply.capabilities?.contains(DuckDBAtomicCreateMigrationAdmission.groupCapability) == true
            duckDBAtomicCreateAppendSupported = duckDBAtomicCreateMigrationSupported &&
                reply.capabilities?.contains(DuckDBColumnAppendAdmission.capability) == true &&
                reply.capabilities?.contains(DuckDBAtomicCreateMigrationAdmission.createAppendCapability) == true
            duckDBAtomicCreateAppendGroupSupported = duckDBAtomicCreateGroupSupported && duckDBAtomicCreateAppendSupported &&
                reply.capabilities?.contains(DuckDBAtomicCreateMigrationAdmission.createAppendGroupCapability) == true
            duckDBAtomicMigrationAfterSupported = duckDBAtomicCreateGroupSupported &&
                reply.capabilities?.contains(DuckDBAtomicCreateMigrationAdmission.afterCapability) == true
            duckDBAtomicMigrationColumnsSupported = duckDBAtomicCreateAppendGroupSupported &&
                reply.capabilities?.contains(DuckDBAtomicCreateMigrationAdmission.columnsCapability) == true
            duckDBColumnAppendSupported = reply.capabilities?.contains(DuckDBColumnAppendAdmission.capability) == true
            duckDBColumnRenameSupported = reply.capabilities?.contains(DuckDBColumnRenameAdmission.capability) == true
            duckDBReconstructionSupported = reply.capabilities?.contains(DuckDBReconstructionAdmission.capability) == true
            duckDBReconstructionMetadataSupported = duckDBReconstructionSupported && duckDBColumnDefinitionsSupported &&
                reply.capabilities?.contains(DuckDBReconstructionAdmission.metadataCapability) == true
            duckDBReconstructionViewsSupported = duckDBReconstructionMetadataSupported &&
                reply.capabilities?.contains(DuckDBReconstructionAdmission.viewsCapability) == true
            duckDBStructureInspectionViewsSupported = duckDBStructureInspectionSupported && duckDBReconstructionViewsSupported &&
                reply.capabilities?.contains(DuckDBInspection.viewsCapability) == true
            duckDBReconstructionChecksSupported = duckDBReconstructionMetadataSupported &&
                reply.capabilities?.contains(DuckDBReconstructionAdmission.checksCapability) == true
            duckDBSequenceCreateSupported = duckDBTypedStructureCreateSupported && duckDBColumnDefinitionsSupported &&
                reply.capabilities?.contains(DuckDBSequenceCreate.capability) == true
            duckDBEnumCreateSupported = duckDBTypedStructureCreateSupported && duckDBColumnDefinitionsSupported &&
                reply.capabilities?.contains(DuckDBEnumCreate.capability) == true
            duckDBTableActionsSupported = duckDBReconstructionMetadataSupported && duckDBARTExpressionSupported &&
                reply.capabilities?.contains(DuckDBTableActions.capability) == true
            duckDBReviewedRowsSupported = reply.capabilities?.contains(DuckDBReviewedWriteAdmission.rowsCapability) == true
            duckDBReviewedTypedRowsSupported = duckDBReviewedWritesSupported && duckDBReviewedRowsSupported &&
                reply.capabilities?.contains(DuckDBReviewedWriteAdmission.typedRowsCapability) == true
            duckDBReviewedScalarRowsSupported = duckDBReviewedTypedRowsSupported &&
                reply.capabilities?.contains(DuckDBReviewedWriteAdmission.scalarRowsCapability) == true
            duckDBReviewedTableRowsSupported = duckDBReviewedScalarRowsSupported && duckDBColumnDefinitionsSupported &&
                reply.capabilities?.contains(DuckDBReviewedWriteAdmission.tableRowsCapability) == true
            duckDBForeignKeyLabelsSupported = duckDBReviewedTableRowsSupported &&
                reply.capabilities?.contains(DuckDBForeignKeyPickerAdmission.labelCapability) == true
            duckDBReviewedForeignKeySupported = duckDBReviewedWritesSupported &&
                reply.capabilities?.contains(DuckDBReviewedWriteAdmission.foreignKeyCapability) == true
            duckDBAgentFileIdentitySupported = reply.capabilities?.contains(DuckDBAgentFileIdentity.capability) == true
            duckDBCatalogCapabilities = Set(reply.capabilities ?? []).intersection(DuckDBCatalogAdmission.negotiatedCapabilities)
            duckDBCatalogMetadataSupported = reply.capabilities?.contains(DuckDBCatalogAdmission.metadataCapability) == true
            duckDBExplainSupported = reply.capabilities?.contains(DuckDBExplainAdmission.capability) == true
            duckDBRawExplainFormatsSupported = duckDBExplainSupported &&
                reply.capabilities?.contains(DuckDBExplainAdmission.rawFormatsCapability) == true
            duckDBAdditionalRawExplainFormatsSupported = duckDBRawExplainFormatsSupported &&
                reply.capabilities?.contains(DuckDBExplainAdmission.additionalRawFormatsCapability) == true
            duckDBWorkingCopyExplainSupported = reply.capabilities?.contains(DuckDBExplainAdmission.workingCopyCapability) == true
            duckDBWorkingCopyExplainCTESupported = duckDBWorkingCopyExplainSupported &&
                reply.capabilities?.contains(DuckDBExplainAdmission.workingCopyCTECapability) == true
            duckDBWorkingCopyDMLSupported = duckDBWorkingCopyExplainCTESupported &&
                reply.capabilities?.contains(DuckDBExplainAdmission.workingCopyDMLCapability) == true
            duckDBRunToFileSupported = reply.capabilities?.contains(DuckDBRunToFileAdmission.capability) == true
            duckDBParquetRunToFileSupported = reply.capabilities?.contains(DuckDBRunToFileAdmission.parquetCapability) == true
            capturedExportSupported = reply.capabilities?.contains("capturedExportV1") == true
            sshTunnelsSupported = reply.capabilities?.contains("sshTunnelsV1") == true
            sshConfigurationSupported = reply.capabilities?.contains("sshConfigV1") == true
            passwordCommandSupported = reply.capabilities?.contains("passwordCommandV1") == true
            insertFormattingSupported = reply.capabilities?.contains("formatInsertsV1") == true
            resultComparisonSupported = reply.capabilities?.contains("resultComparisonV1") == true
            schemaComparisonSupported = reply.capabilities?.contains("schemaComparisonV1") == true
            duckDBSchemaComparisonSupported = reply.capabilities?.contains(DuckDBSchemaComparisonAdmission.capability) == true
            duckDBSchemaCreatePlanSupported = reply.capabilities?.contains(DuckDBSchemaComparisonAdmission.planCapability) == true
            duckDBSchemaObjectsSupported = reply.capabilities?.contains(DuckDBSchemaComparisonAdmission.objectsCapability) == true
            duckDBSchemaEditedBundleSupported = duckDBSchemaObjectsSupported &&
                reply.capabilities?.contains(DuckDBSchemaComparisonAdmission.editedBundleCapability) == true
            duckDBSchemaBundleSupported = reply.capabilities?.contains(DuckDBSchemaComparisonAdmission.bundleCapability) == true
            schemaBundleSupported = reply.capabilities?.contains("schemaBundleV1") == true
            mariaDBDatabaseOptionsSupported = reply.capabilities?.contains("schemaMariaDBDatabaseOptionsV1") == true
            schemaBundleSourceSupported = reply.capabilities?.contains("schemaBundleSourceV1") == true
            dataComparisonSupported = reply.capabilities?.contains("dataComparisonV1") == true
            duckDBDataComparisonSupported = reply.capabilities?.contains(DuckDBDataComparisonAdmission.capability) == true
            duckDBDataComparisonScalarKeysSupported = duckDBDataComparisonSupported &&
                reply.capabilities?.contains(DuckDBDataComparisonAdmission.scalarKeysCapability) == true
            duckDBDataComparisonExtendedSupported = duckDBDataComparisonScalarKeysSupported &&
                reply.capabilities?.contains(DuckDBDataComparisonAdmission.extendedCapability) == true
            duckDBDataSyncSupported = duckDBDataComparisonExtendedSupported &&
                Set(reply.capabilities ?? []).isSuperset(of: [
                    DuckDBReviewedWriteAdmission.capability, DuckDBReviewedWriteAdmission.rowsCapability,
                    DuckDBReviewedWriteAdmission.typedRowsCapability, DuckDBReviewedWriteAdmission.scalarRowsCapability,
                    NativeValue.capability
                ])
            duckDBDataComparisonJobs.removeAll()
            synchronizationPlanSupported = reply.capabilities?.contains("synchronizationPlanV1") == true
            tuningSupported = reply.capabilities?.contains(TuningInspectRequest.capability) == true
            duckDBTuningTrialSupported = reply.capabilities?.contains(DuckDBTuningTrial.capability) == true
            duckDBTuningInspectSupported = reply.capabilities?.contains(TuningInspectRequest.duckDBCapability) == true
            explainDMLSupported = reply.capabilities?.contains(ExplainDMLSupport.capability) == true
            explainMetricsSupported = reply.capabilities?.contains(ExplainNodeMetrics.capability) == true
            explainOptionsSupported = reply.capabilities?.contains("explainOptionsV1") == true
            explainParametersSupported = reply.capabilities?.contains("explainParametersV1") == true
            engineDiagnosticsSupported = reply.capabilities?.contains("engineDiagnosticsV1") == true
            queryParametersSupported = reply.capabilities?.contains("queryParametersV1") == true
            tableImportSupported = reply.capabilities?.contains("tableImportV1") == true
            sessionMonitorSupported = reply.capabilities?.contains("sessionMonitorV1") == true
            duckDBLogicalLinkSupported = reply.capabilities?.contains(LogicalRelationship.duckDBLinkCapability) == true
            duckDBLocalMonitorSupported = reply.capabilities?.contains(DuckDBLocalMonitor.capability) == true
            duckDBExactParametersSupported = reply.capabilities?.contains(DuckDBQueryParameters.exactCapability) == true
            duckDBScalarParametersSupported = reply.capabilities?.contains(DuckDBQueryParameters.scalarCapability) == true
            schemaObservationSupported = reply.capabilities?.contains("schemaObservationV1") == true
            duckDBSchemaWatchSupported = reply.capabilities?.contains(DuckDBSchemaWatchAdmission.capability) == true
            databaseToolsSupported = reply.capabilities?.contains("databaseToolsV1") == true
            dataTransferSupported = reply.capabilities?.contains("dataTransferV1") == true
            duckDBTransferSourceSupported = reply.capabilities?.contains(DuckDBTransferSourceAdmission.capability) == true
            duckDBTransferTargetSupported = reply.capabilities?.contains(DuckDBTransferTargetAdmission.capability) == true
            duckDBTransferBooleanTargetSupported = duckDBTransferTargetSupported &&
                reply.capabilities?.contains(DuckDBTransferTargetAdmission.booleanCapability) == true
            duckDBTransferAppendSupported = duckDBTransferTargetSupported &&
                reply.capabilities?.contains(DuckDBTransferTargetAdmission.appendCapability) == true
            duckDBTransferParquetSupported = duckDBTransferTargetSupported &&
                reply.capabilities?.contains(DuckDBTransferTargetAdmission.parquetCapability) == true
            duckDBTransferScalarsSupported = (duckDBTransferTargetSupported || duckDBTransferSourceSupported) &&
                reply.capabilities?.contains(DuckDBTransferScalars.capability) == true
            duckDBTransferFilePairSupported = duckDBTransferSourceSupported && duckDBTransferTargetSupported &&
                duckDBTransferScalarsSupported && reply.capabilities?.contains(DuckDBTransferScalars.filePairCapability) == true
            nativeCommandsSupported = reply.capabilities?.contains(NativeCommand.capability) == true
            nativeResultValuesSupported = reply.capabilities?.contains(NativeValue.capability) == true
            destructiveStructureSupported = reply.capabilities?.contains("tableStructureDestructiveV1") == true
            advancedKindsSupported = reply.capabilities?.contains("tableStructureAdvancedKindsV1") == true
            mariaDBRangeAppendSupported = reply.capabilities?.contains(structureMariaDBRangeAppendCapability) == true
            mariaDBSignednessSupported = reply.capabilities?.contains(structureMariaDBSignednessCapability) == true
            mariaDBDropTableSupported = reply.capabilities?.contains(structureMariaDBDropTableCapability) == true
            mariaDBVirtualExpressionSupported = reply.capabilities?.contains(structureMariaDBVirtualExpressionCapability) == true
            mariaDBAutoIncrementRemovalSupported = reply.capabilities?.contains(structureMariaDBAutoIncrementRemovalCapability) == true
            mariaDBAutoIncrementEnableSupported = reply.capabilities?.contains(structureMariaDBAutoIncrementEnableCapability) == true
            mariaDBCollationSupported = reply.capabilities?.contains(structureMariaDBCollationCapability) == true
            mariaDBIntegerNarrowingSupported = reply.capabilities?.contains(structureMariaDBIntegerNarrowingCapability) == true
            mariaDBCharsetSupported = reply.capabilities?.contains(structureMariaDBCharsetCapability) == true
            mariaDBVarcharWidenSupported = reply.capabilities?.contains(structureMariaDBVarcharWidenCapability) == true
            mariaDBDecimalNarrowingSupported = reply.capabilities?.contains(structureMariaDBDecimalNarrowingCapability) == true
            mariaDBVarcharNarrowingSupported = reply.capabilities?.contains(structureMariaDBVarcharNarrowingCapability) == true
            mariaDBNativeStorageAppendSupported = reply.capabilities?.contains(structureMariaDBNativeStorageAppendCapability) == true
            mariaDBExplicitCreateSupported = reply.capabilities?.contains(structureMariaDBExplicitCreateEngineCapability) == true
            mariaDBStoredAppendSupported = reply.capabilities?.contains(structureMariaDBStoredAppendCapability) == true
            mariaDBTimestampHistoryAppendSupported = reply.capabilities?.contains(structureMariaDBTimestampHistoryAppendCapability) == true
            mariaDBTimestampHistorySupported = reply.capabilities?.contains(structureMariaDBTimestampHistoryCapability) == true
            indexAuthoringSupported = reply.capabilities?.contains("tableStructureIndexAuthoringV1") == true
            reconstructionSupported = reply.capabilities?.contains("tableStructureReconstructionV1") == true
            mariaDBNumericReorderSupported = reply.capabilities?.contains(structureMariaDBNumericReorderCapability) == true
            mariaDBNumericRebuildSupported = reply.capabilities?.contains(structureMariaDBNumericRebuildCapability) == true
            mariaDBMixedRebuildSupported = reply.capabilities?.contains(structureMariaDBMixedRebuildCapability) == true
            mariaDBMixedReorderSupported = reply.capabilities?.contains(structureMariaDBMixedReorderCapability) == true
            migrationsSupported = reply.capabilities?.contains(structureMigrationsCapability) == true
            mariaDBMigrationCreateSupported = reply.capabilities?.contains(structureMariaDBMigrationCreateCapability) == true
            mariaDBOrdinaryMigrationSupported = reply.capabilities?.contains(structureMariaDBOrdinaryMigrationCapability) == true
            mariaDBSupportingIndexMigrationSupported = reply.capabilities?.contains(structureMariaDBSupportingIndexMigrationCapability) == true
            physicalStructureSupported = reply.capabilities?.contains(structurePhysicalCapability) == true
            mariaDBRangeTailSupported = reply.capabilities?.contains(structureMariaDBRangeTailCapability) == true
            mariaDBRangeTailDropSupported = reply.capabilities?.contains(structureMariaDBRangeTailDropCapability) == true
            mariaDBRangeTailSplitSupported = reply.capabilities?.contains(structureMariaDBRangeTailSplitCapability) == true
            mariaDBStorageConversionSupported = reply.capabilities?.contains(structureMariaDBStorageConversionCapability) == true
            mariaDBFiniteRangeCreateSupported = reply.capabilities?.contains(structureMariaDBFiniteRangeCreateCapability) == true
            mariaDBFiniteRangeRemoveSupported = reply.capabilities?.contains(structureMariaDBFiniteRangeRemoveCapability) == true
            mariaDBRangeTruncateSupported = reply.capabilities?.contains(structureMariaDBRangeTruncateCapability) == true
            mariaDBRangeExchangeSupported = reply.capabilities?.contains(structureMariaDBRangeExchangeCapability) == true
            mariaDBRangeInteriorDropSupported = reply.capabilities?.contains(structureMariaDBRangeInteriorDropCapability) == true
            mariaDBHashResizeSupported = reply.capabilities?.contains(structureMariaDBHashResizeCapability) == true
            mariaDBHashCreateSupported = reply.capabilities?.contains(structureMariaDBHashCreateCapability) == true
            mariaDBListSupported = reply.capabilities?.contains(structureMariaDBListCapability) == true
            mariaDBKeyCreateSupported = reply.capabilities?.contains(structureMariaDBKeyCreateCapability) == true
            mariaDBKeyResizeSupported = reply.capabilities?.contains(structureMariaDBKeyResizeCapability) == true
        }
        if reply.type == "connect.result", let session = reply.sessionId {
            let connection = command.connection
            registerConnectedSession(reply, session: session, requestedEngine: connection?.engine, purpose: connection?.sessionPurpose)
        }
        if reply.type == "disconnect.ack", let session = reply.sessionId {
            retireMariaDBStorageConversion(session)
            retireMariaDBNativeStorageAppend(session)
            mariaDBStructureBaselines.removeValue(forKey: session)
            mariaDBSignednessPlans.removeValue(forKey: session)
            mariaDBDropTablePlans.removeValue(forKey: session)
            mariaDBDropTableExecutions.removeValue(forKey: session)
            mariaDBAutoIncrementRemovalPlans.removeValue(forKey: session)
            mariaDBAutoIncrementRemovalExecutions.removeValue(forKey: session)
            mariaDBAutoIncrementEnablePlans.removeValue(forKey: session)
            mariaDBAutoIncrementEnableExecutions.removeValue(forKey: session)
            mariaDBNumericRebuildPlans.removeValue(forKey: session)
            mariaDBNumericRebuildExecutions.removeValue(forKey: session)
            mariaDBMixedRebuildPlans.removeValue(forKey: session)
            mariaDBMixedRebuildExecutions.removeValue(forKey: session)
            retireMariaDBColumnConversion(session)
            mariaDBVarcharWidenPlans.removeValue(forKey: session)
            mariaDBVarcharWidenExecutions.removeValue(forKey: session)
            mariaDBExplicitCreates.removeValue(forKey: session)
            mariaDBTimestampHistoryPlans.removeValue(forKey: session)
            mariaDBTimestampHistoryExecutions.removeValue(forKey: session)
            mariaDBTimestampHistoryAppendPlans.removeValue(forKey: session)
            mariaDBTimestampHistoryAppendExecutions.removeValue(forKey: session)
            retainedStructureCapabilities.removeValue(forKey: session)
            mariaDBFiniteRangeLeases.removeValue(forKey: session)
            reconstructionSessions.removeValue(forKey: session)
        }
        if let session = reply.sessionId, let transaction = reply.transactionStatus { sessionTuningTransaction[session] = transaction }
        if reply.type == "disconnect.ack" || reply.connected == false, let session = reply.sessionId {
            sessionTuningSupport.removeValue(forKey: session)
            sessionTuningTransaction.removeValue(forKey: session)
            currentAssessmentRequests.removeValue(forKey: session)
            duckDBCheckpoints.retire(session)
            tuningGrants.retire(session)
            sessionEngines.removeValue(forKey: session)
            sessionCapabilities.removeValue(forKey: session)
            sessionDuckDBExplainSupport.removeValue(forKey: session)
            sessionExplainDMLSupport.removeValue(forKey: session)
            explainDMLGrants = explainDMLGrants.filter { $0.value.session != session }
            sessionExplainOptionSupport.removeValue(forKey: session)
            sessionExplainMetricsSupport.removeValue(forKey: session)
            sessionDiagnosticSupport.removeValue(forKey: session)
        }
        if let session = reply.sessionId, let transaction = reply.transactionStatus, transaction != .unsupported {
            sessionDiagnosticSupport.removeValue(forKey: session)
        }
        if reply.type == "hello.ack", reply.protocolVersion != BackendProtocol.version {
            throw BackendTransportError(.incompatibleVersion(reply.protocolVersion ?? -1))
        }
    }

    @inline(never)
    private func registerConnectedSession(_ reply: BackendMessage, session: String,
                                          requestedEngine: DatabaseEngine?, purpose: String?) {
        let capabilities = Set(reply.capabilities ?? [])
        retireMariaDBStorageConversion(session)
        retireMariaDBNativeStorageAppend(session)
        mariaDBDropTablePlans.removeValue(forKey: session)
        mariaDBDropTableExecutions.removeValue(forKey: session)
        mariaDBAutoIncrementRemovalPlans.removeValue(forKey: session)
        mariaDBAutoIncrementRemovalExecutions.removeValue(forKey: session)
        mariaDBAutoIncrementEnablePlans.removeValue(forKey: session)
        mariaDBAutoIncrementEnableExecutions.removeValue(forKey: session)
        mariaDBNumericRebuildPlans.removeValue(forKey: session)
        mariaDBNumericRebuildExecutions.removeValue(forKey: session)
        mariaDBMixedRebuildPlans.removeValue(forKey: session)
        mariaDBMixedRebuildExecutions.removeValue(forKey: session)
        retireMariaDBColumnConversion(session)
        mariaDBVarcharWidenPlans.removeValue(forKey: session)
        mariaDBVarcharWidenExecutions.removeValue(forKey: session)
        sessionEngines[session] = requestedEngine
        sessionCapabilities[session] = capabilities
        if reply.engine == .duckdb && capabilities.contains(DuckDBExplainAdmission.capability) {
            sessionDuckDBExplainSupport[session] = reply.explainSupport
        } else { sessionDuckDBExplainSupport.removeValue(forKey: session) }
        if purpose == nil,
           TuningTransportAdmission.validOwner(support: reply.explainSupport, engine: reply.engine,
               capabilities: capabilities, helperSupports: tuningSupported && (reply.engine != .duckdb || duckDBTuningInspectSupported)) {
            sessionTuningSupport[session] = reply.explainSupport
        } else { sessionTuningSupport.removeValue(forKey: session) }
        reconstructionSessions[session] = false
        if let support = reply.explainSupport,
           ExplainDMLAdmission.validOwner(support: support, engine: reply.engine,
             capabilities: capabilities, helperSupports: explainDMLSupported) {
            sessionExplainDMLSupport[session] = support
        } else { sessionExplainDMLSupport.removeValue(forKey: session) }
        if let support = reply.explainSupport,
           ExplainMetricsAdmission.validOwner(support: support, engine: reply.engine,
             capabilities: capabilities, helperSupports: explainMetricsSupported) {
            sessionExplainMetricsSupport[session] = support
        } else { sessionExplainMetricsSupport.removeValue(forKey: session) }
        if let support = reply.explainSupport,
           ExplainOptionsAdmission.validOwner(support: support, engine: reply.engine,
             capabilities: capabilities, helperSupports: explainOptionsSupported) {
            sessionExplainOptionSupport[session] = support
        } else { sessionExplainOptionSupport.removeValue(forKey: session) }
        if reply.engine == .duckdb, purpose == DuckDBAtomicCreateMigrationAdmission.purpose {
            duckDBAtomicCreateMigrationOwners[session] = DuckDBAtomicCreateMigrationOwner(
                supportsTypedCreate: capabilities.contains(DuckDBStructureCreateAdmission.typedCapability),
                supportsGroup: capabilities.contains(DuckDBAtomicCreateMigrationAdmission.groupCapability),
                supportsCreateAppend: capabilities.contains(DuckDBAtomicCreateMigrationAdmission.createAppendCapability),
                supportsCreateAppendGroup: duckDBAtomicCreateAppendGroupSupported,
                supportsAfter: duckDBAtomicMigrationAfterSupported && capabilities.contains(DuckDBAtomicCreateMigrationAdmission.groupCapability),
                supportsColumns: duckDBAtomicMigrationColumnsSupported)
        } else if reply.engine == .duckdb, let purpose, let scope = DuckDBStructureScope(rawValue: purpose) {
            duckDBStructureCreateOwners[session] = DuckDBStructureCreateOwner(scope: scope,
                supportsTypedCreate: capabilities.contains(DuckDBStructureCreateAdmission.typedCapability))
        }
        var structureCapabilities = capabilities.intersection(["tableStructureAdvancedKindsV1", "tableStructureIndexAuthoringV1", "tableStructureDestructiveV1", "tableStructureReconstructionV1", structureMigrationsCapability, structurePhysicalCapability])
        if mariaDBStoredAppendSupported && reply.engine == .mariadb && purpose == "structure" &&
            capabilities.contains(structureMariaDBStoredAppendCapability) {
            structureCapabilities.insert(structureMariaDBStoredAppendCapability)
        }
        if mariaDBMigrationCreateSupported && reply.engine == .mariadb && purpose == "structure" &&
            capabilities.contains(structureMariaDBMigrationCreateCapability) {
            structureCapabilities.insert(structureMariaDBMigrationCreateCapability)
        }
        if mariaDBOrdinaryMigrationSupported && reply.engine == .mariadb && purpose == "structure" &&
            capabilities.contains(structureMariaDBOrdinaryMigrationCapability) {
            structureCapabilities.insert(structureMariaDBOrdinaryMigrationCapability)
        }
        if mariaDBSupportingIndexMigrationSupported && reply.engine == .mariadb && purpose == "structure" &&
            capabilities.contains(structureMariaDBSupportingIndexMigrationCapability) {
            structureCapabilities.insert(structureMariaDBSupportingIndexMigrationCapability)
        }
        if reply.engine == .mariadb && purpose == "structure" && capabilities.contains(structurePhysicalCapability) {
            mariaDBPhysicalOwners.insert(session)
            if mariaDBStorageConversionSupported && capabilities.contains(structureMariaDBStorageConversionCapability) {
                structureCapabilities.insert(structureMariaDBStorageConversionCapability)
            }
        }
        if reply.engine == .mariadb {
            structureCapabilities.formUnion(capabilities.intersection([structureMariaDBRequiredBackfillCapability, structureMariaDBRangeTailCapability, structureMariaDBRangeTailDropCapability, structureMariaDBRangeTailSplitCapability, structureMariaDBExplicitCreateEngineCapability]))
        }
        if mariaDBNumericReorderSupported && reply.engine == .mariadb && capabilities.contains(structureMariaDBNumericReorderCapability) {
            structureCapabilities.insert(structureMariaDBNumericReorderCapability)
        }
        if mariaDBIntegerNarrowingSupported && reply.engine == .mariadb && purpose == "structure" &&
            capabilities.contains(structureMariaDBIntegerNarrowingCapability) {
            structureCapabilities.insert(structureMariaDBIntegerNarrowingCapability)
        }
        if mariaDBDecimalNarrowingSupported && reply.engine == .mariadb && purpose == "structure" &&
            capabilities.contains(structureMariaDBDecimalNarrowingCapability) {
            structureCapabilities.insert(structureMariaDBDecimalNarrowingCapability)
        }
        if mariaDBVarcharNarrowingSupported && reply.engine == .mariadb && purpose == "structure" &&
            capabilities.contains(structureMariaDBVarcharNarrowingCapability) {
            structureCapabilities.insert(structureMariaDBVarcharNarrowingCapability)
        }
        if mariaDBVarcharWidenSupported && reply.engine == .mariadb && purpose == "structure" &&
            capabilities.contains(structureMariaDBVarcharWidenCapability) {
            structureCapabilities.insert(structureMariaDBVarcharWidenCapability)
        }
        if mariaDBCharsetSupported && reply.engine == .mariadb && purpose == "structure" &&
            capabilities.contains(structureMariaDBCharsetCapability) {
            structureCapabilities.insert(structureMariaDBCharsetCapability)
        }
        if mariaDBMixedRebuildSupported && reply.engine == .mariadb && purpose == "structure" &&
            capabilities.contains(structureMariaDBMixedRebuildCapability) {
            structureCapabilities.insert(structureMariaDBMixedRebuildCapability)
        }
        if mariaDBNumericRebuildSupported && reply.engine == .mariadb && capabilities.contains(structureMariaDBNumericRebuildCapability) {
            structureCapabilities.insert(structureMariaDBNumericRebuildCapability)
        }
        if mariaDBSignednessSupported && reply.engine == .mariadb && capabilities.contains(structureMariaDBSignednessCapability) {
            structureCapabilities.insert(structureMariaDBSignednessCapability)
        }
        if mariaDBDropTableSupported && reply.engine == .mariadb && capabilities.contains(structureMariaDBDropTableCapability) {
            structureCapabilities.insert(structureMariaDBDropTableCapability)
        }
        if mariaDBAutoIncrementRemovalSupported && reply.engine == .mariadb && capabilities.contains(structureMariaDBAutoIncrementRemovalCapability) {
            structureCapabilities.insert(structureMariaDBAutoIncrementRemovalCapability)
        }
        if mariaDBAutoIncrementEnableSupported && reply.engine == .mariadb && purpose == "structure" &&
            capabilities.contains(structureMariaDBAutoIncrementEnableCapability) {
            structureCapabilities.insert(structureMariaDBAutoIncrementEnableCapability)
        }
        if mariaDBNativeStorageAppendSupported && reply.engine == .mariadb && purpose == "structure" &&
            capabilities.contains(structureMariaDBNativeStorageAppendCapability) {
            structureCapabilities.insert(structureMariaDBNativeStorageAppendCapability)
        }
        if mariaDBTimestampHistoryAppendSupported && reply.engine == .mariadb && purpose == "structure" &&
           capabilities.contains(structureMariaDBTimestampHistoryAppendCapability) {
            structureCapabilities.insert(structureMariaDBTimestampHistoryAppendCapability)
        }
        if mariaDBTimestampHistorySupported && reply.engine == .mariadb && purpose == "structure" &&
           capabilities.contains(structureMariaDBTimestampHistoryCapability) {
            structureCapabilities.insert(structureMariaDBTimestampHistoryCapability)
        }
        if mariaDBFiniteRangeCreateSupported && reply.engine == .mariadb && purpose == "structure" &&
           capabilities.contains(structureMariaDBFiniteRangeCreateCapability) {
            structureCapabilities.insert(structureMariaDBFiniteRangeCreateCapability)
        }
        if mariaDBFiniteRangeRemoveSupported && reply.engine == .mariadb && purpose == "structure" &&
           capabilities.contains(structureMariaDBFiniteRangeRemoveCapability) {
            structureCapabilities.insert(structureMariaDBFiniteRangeRemoveCapability)
        }
        if mariaDBRangeTruncateSupported && reply.engine == .mariadb && purpose == "structure" &&
           capabilities.contains(structureMariaDBRangeTruncateCapability) {
            structureCapabilities.insert(structureMariaDBRangeTruncateCapability)
        }
        if mariaDBRangeExchangeSupported && reply.engine == .mariadb && purpose == "structure" &&
           capabilities.contains(structureMariaDBRangeExchangeCapability) {
            structureCapabilities.insert(structureMariaDBRangeExchangeCapability)
        }
        if mariaDBRangeInteriorDropSupported && reply.engine == .mariadb && purpose == "structure" &&
           capabilities.contains(structureMariaDBRangeInteriorDropCapability) {
            structureCapabilities.insert(structureMariaDBRangeInteriorDropCapability)
        }
        if mariaDBListSupported && reply.engine == .mariadb && purpose == "structure" &&
            capabilities.contains(structureMariaDBListCapability) {
            structureCapabilities.insert(structureMariaDBListCapability)
        }
        if mariaDBKeyCreateSupported && reply.engine == .mariadb && purpose == "structure" &&
            capabilities.contains(structureMariaDBKeyCreateCapability) {
            structureCapabilities.insert(structureMariaDBKeyCreateCapability)
        }
        if mariaDBKeyResizeSupported && reply.engine == .mariadb && purpose == "structure" &&
            capabilities.contains(structureMariaDBKeyResizeCapability) {
            structureCapabilities.insert(structureMariaDBKeyResizeCapability)
        }
        if mariaDBHashResizeSupported && reply.engine == .mariadb && purpose == "structure" &&
           capabilities.contains(structureMariaDBHashResizeCapability) {
            structureCapabilities.insert(structureMariaDBHashResizeCapability)
        }
        if mariaDBHashCreateSupported && reply.engine == .mariadb && purpose == "structure" &&
           capabilities.contains(structureMariaDBHashCreateCapability) {
            structureCapabilities.insert(structureMariaDBHashCreateCapability)
        }
        if !structureCapabilities.isEmpty { retainedStructureCapabilities[session] = structureCapabilities }
        else { retainedStructureCapabilities.removeValue(forKey: session) }
        if reply.transactionStatus == .unsupported, let support = reply.explainSupport, support.engine.hasEngineDiagnostics {
            sessionDiagnosticSupport[session] = support
        } else { sessionDiagnosticSupport.removeValue(forKey: session) }
    }

    @inline(never)
    private func validateDuckDBStorageInfoCommand(_ command: BackendCommand, catalog: CatalogRequest) throws {
        guard duckDBCatalogCapabilities.contains(DuckDBStorageInfoAdmission.capability),
              let session = command.sessionId, let query = command.queryId, BackendMessage.validID(query),
              sessionEngines[session] == .duckdb, sessionTuningTransaction[session] == .idle,
              DuckDBStorageInfoAdmission.admits(catalog),
              DuckDBStorageInfoAdmission.supports(sessionCapabilities[session] ?? []),
              command == BackendCommand(type: "catalog", requestId: command.requestId, sessionId: session,
                                        queryId: query, catalog: catalog) else {
            throw BackendRequestError.invalidCommand
        }
    }

    @inline(never)
    private func validateDuckDBIncomingCommand(_ command: BackendCommand, catalog: CatalogRequest) throws {
        guard duckDBCatalogCapabilities.contains(DuckDBIncomingRelationsAdmission.capability),
              let session = command.sessionId, let query = command.queryId, BackendMessage.validID(query),
              sessionEngines[session] == .duckdb, sessionTuningTransaction[session] == .idle,
              catalog.duckDBIncomingSourceQueryId != query, DuckDBIncomingRelationsAdmission.admits(catalog),
              DuckDBCatalogAdmission.admits(catalog, capabilities: sessionCapabilities[session] ?? []),
              DuckDBIncomingRelationsAdmission.ownerCapabilities.isSubset(of: sessionCapabilities[session] ?? []),
              command == BackendCommand(type: "catalog", requestId: command.requestId, sessionId: session,
                                        queryId: query, catalog: catalog) else {
            throw BackendRequestError.invalidCommand
        }
    }

    @inline(never)
    private func validateDuckDBForeignKeyPickerCommand(_ command: BackendCommand, catalog: CatalogRequest) throws {
        guard duckDBReviewedForeignKeySupported, let session = command.sessionId, let query = command.queryId,
              BackendMessage.validID(query), catalog.duckDBForeignKeyPickerSourceQueryId != query,
              sessionEngines[session] == .duckdb, sessionTuningTransaction[session] == .idle,
              DuckDBReviewedWriteAdmission.supportsForeignKeyPicker(sessionCapabilities[session] ?? []),
              catalog.duckDBForeignKeyPickerType == nil ||
                (duckDBReviewedTableRowsSupported && DuckDBReviewedWriteAdmission.supportsTableRows(sessionCapabilities[session] ?? [])),
              catalog.duckDBForeignKeyPickerLabel == nil ||
                (duckDBForeignKeyLabelsSupported && sessionCapabilities[session]?.contains(DuckDBForeignKeyPickerAdmission.labelCapability) == true),
              DuckDBForeignKeyPickerAdmission.admits(catalog),
              command == BackendCommand(type: "catalog", requestId: command.requestId, sessionId: session,
                  queryId: query, catalog: catalog, resultValues: NativeValue.format) else { throw BackendRequestError.invalidCommand }
    }

    @inline(never)
    private func validateOwnedTerminalPayload(_ reply: BackendMessage, request: Pending) throws {
        let command = request.command
        if command.catalog?.kind == DuckDBForeignKeyPickerAdmission.kind, reply.type != "error" {
            guard request.started, reply.type == "query.result", reply.sessionId == command.sessionId,
                  reply.queryId == command.queryId, reply.connected != false, reply.transactionStatus == .idle,
                  reply.source == nil, reply.storageTokens == nil, reply.sqliteValues == nil, reply.streamed != true else {
                throw BackendTransportError(.invalidMessage)
            }
        }
        if command.catalog?.kind == DuckDBStorageInfoAdmission.kind, reply.type != "error" {
            guard request.started, reply.sessionId == command.sessionId, reply.queryId == command.queryId,
                  DuckDBStorageInfoAdmission.validReply(reply) else {
                throw BackendTransportError(.invalidMessage)
            }
        }
        if let catalog = command.catalog, catalog.kind == DuckDBSearchPreview.kind, reply.type != "error" {
            guard request.started, reply.sessionId == command.sessionId, reply.queryId == command.queryId,
                  DuckDBSearchPreview(reply, request: catalog) != nil else { throw BackendTransportError(.invalidMessage) }
        }
        if let catalog = command.catalog, DuckDBIncomingRelationsAdmission.includes(catalog.kind), reply.type != "error" {
            guard request.started, DuckDBIncomingRelationsAdmission.validReply(reply, request: catalog) else {
                throw BackendTransportError(.invalidMessage)
            }
        }
        if let sample = command.catalog?.duckDBProfileSample, reply.type != "error" {
            let sampleCapabilities = command.sessionId.flatMap { sessionCapabilities[$0] } ?? []
            guard request.started, reply.type == "query.result", reply.connected != false, reply.transactionStatus == .idle,
                  reply.commandTag == "SELECT", reply.streamed != true, reply.sqliteValues == nil, reply.storageTokens == nil,
                  let columns = reply.columns, columns.count == 1, let column = columns.first,
                  column.index == 0, column.name.utf8.elementsEqual(sample.column.utf8),
                  let valueKind = DuckDBProfileRepresentations.sampleKind(column, capabilities: sampleCapabilities),
                  let rows = reply.rows, rows.count <= sample.rowLimit, reply.displayedRowCount == rows.count,
                  let count = reply.rowCount, (Int64(rows.count)...Int64(sample.rowLimit + 1)).contains(count),
                  (reply.truncated == true) == (count > Int64(rows.count)),
                  let values = reply.nativeValues, values.count == rows.count,
                  values.allSatisfy({ $0.count == 1 && DuckDBProfileRepresentations.valid($0[0], column: column, kind: valueKind) }),
                  reply.resultSets == nil, reply.source == nil, reply.nextCursor == nil, reply.sql == nil else {
                throw BackendTransportError(.invalidMessage)
            }
        }
        if reply.duckdbSearchMatch != nil {
            guard request.started, let session = command.sessionId,
                  let capabilities = sessionCapabilities[session], capabilities.contains(DuckDBValueSearchAdmission.reopenCapability),
                  let request = command.catalog, request.kind == "browse",
                  DuckDBValueSearchAdmission.authorizesMatch(reply, request: request,
                      scalarKeys: capabilities.contains(DuckDBValueSearchAdmission.scalarCapability),
                      extended: capabilities.contains(DuckDBSearchPredicates.capability)) else {
                throw BackendTransportError(.invalidMessage)
            }
        }
        if command.type == DuckDBBackupKind.logical.rawValue, reply.type != "error", !request.started {
            throw BackendTransportError(.invalidMessage)
        }
        if let session = command.sessionId, sessionEngines[session] == .duckdb {
            try validateDuckDBBrowseSource(reply, command: command, capabilities: sessionCapabilities[session] ?? [])
        }
        if command.type == "monitor.schema", reply.type == "monitor.schema.result", !request.started {
            throw BackendTransportError(.invalidMessage)
        }
        if command.type == "monitor.snapshot", reply.type == "monitor.result" {
            guard request.started else { throw BackendTransportError(.invalidMessage) }
            if let session = command.sessionId, sessionEngines[session] == .duckdb || reply.monitor?.engine == .duckdb {
                guard sessionEngines[session] == .duckdb,
                      let capabilities = sessionCapabilities[session], capabilities.contains(DuckDBLocalMonitor.capability),
                      let metrics = reply.monitor?.duckdb,
                      metrics.reviewedWrites == capabilities.contains(DuckDBReviewedWriteAdmission.capability),
                      reply == BackendMessage(type: reply.type, requestId: command.requestId, sessionId: session,
                                              queryId: command.queryId, transactionStatus: .idle, connected: true,
                                              monitor: reply.monitor) else { throw BackendTransportError(.invalidMessage) }
            }
        }
        if reply.type != "error", command.type.hasPrefix("dbtools.") {
            guard let request = command.databaseTools, let response = reply.databaseTools,
                  request.jobId == nil || request.jobId == response.jobId,
                  request.planId == nil || response.planId == nil || request.planId == response.planId else {
                throw BackendTransportError(.invalidMessage)
            }
        }
        if reply.type != "error", command.type.hasPrefix("transfer.") {
            guard let request = command.transfer, let response = reply.transfer,
                  request.jobId == nil || request.jobId == response.jobId else {
                throw BackendTransportError(.invalidMessage)
            }
        }
        if let metadata = reply.catalogMetadata {
            guard request.started, let selectors = command.catalogMetadata?.selectors else { throw BackendTransportError(.invalidMessage) }
            if command.type != "catalog.close" {
                guard metadata.collections.count == selectors.count,
                      zip(metadata.collections, selectors).allSatisfy({ $0.selector.matchesMetadataSelector($1) }) else {
                    throw BackendTransportError(.invalidMessage)
                }
            }
        }
        if let imported = reply.tableImport {
            guard command.type.hasPrefix("import."), request.started,
                  reply.sessionId == command.sessionId, reply.queryId == command.queryId else { throw BackendTransportError(.invalidMessage) }
            if reply.type == "import.preview.result" {
                guard imported.fingerprint == command.tableImport?.fingerprint,
                      imported.rowCount == command.tableImport?.rows?.count else { throw BackendTransportError(.invalidMessage) }
            }
            if reply.type == "import.apply.result", imported.rowCount != command.tableImport?.rows?.count { throw BackendTransportError(.invalidMessage) }
            if let row = imported.row, row > (command.tableImport?.rows?.count ?? 0) { throw BackendTransportError(.invalidMessage) }
        }
        try validateDataComparison(reply, command: command)
        try validateSchemaComparison(reply, command: command)
        try validateComparison(reply, command: command)
    }

    @inline(never)
    private func validateDuckDBRunToFilePayload(_ reply: BackendMessage, request: Pending) throws {
        let command = request.command
        guard let session = command.sessionId, sessionEngines[session] == .duckdb else { return }
        guard let export = command.export else {
            guard reply.exportPath == nil, reply.exportFormat == nil, reply.exportRowCount == nil, reply.exportPublication == nil else {
                throw BackendTransportError(.invalidMessage)
            }
            return
        }
        let started = request.started
        if reply.type == "error" {
            guard reply.exportPath == nil, reply.exportFormat == nil, reply.exportRowCount == nil,
                  reply.exportPublication != "unknown" || started && reply.sqlCompleted == true else {
                throw BackendTransportError(.invalidMessage)
            }
            return
        }
        guard started, reply.connected != false, reply.transactionStatus == .idle, reply.exportPublication == nil,
              reply.exportPath.map({ $0.utf8.elementsEqual(export.path.utf8) }) == true,
              reply.exportFormat == export.format, let count = reply.exportRowCount, count >= 0 && count == reply.rowCount,
              reply.resultSets.map({ $0.count == 1 && $0.first?.rowCount == count }) ?? true else {
            throw BackendTransportError(.invalidMessage)
        }
    }

    @inline(never)
    private func retainTerminalStructureReceipts(_ reply: BackendMessage, command: BackendCommand, admission structureReceipt: StructureReceiptAdmission) {
        if reply.type == "structure.preview.result", let session = command.sessionId,
           let engine = command.structure?.draft?.mariaDBCreateEngine, let plan = reply.structure?.plan {
            mariaDBExplicitCreates[session] = (plan.id, plan.target, engine)
        }
        if reply.type == "structure.preview.result", command.structure?.draft?.requiresReconstructionAuthoring == true,
           let session = command.sessionId {
            reconstructionSessions[session] = true
        }
        if let session = command.sessionId, reply.type == "structure.load.result" || reply.type == "structure.close.result" {
            let baseline = reply.structure?.baseline
            mariaDBStructureBaselines[session] = baseline?.engine == "mariadb" ? baseline : nil
        }
        if let session = command.sessionId, ["structure.load", "structure.preview", "structure.close"].contains(command.type) {
            mariaDBSignednessPlans[session] = structureReceipt.signednessPreview ? reply.structure?.plan : nil
            mariaDBDropTablePlans[session] = structureReceipt.dropTablePreview ? reply.structure?.plan : nil
            mariaDBAutoIncrementRemovalPlans[session] = structureReceipt.autoIncrementRemovalPreview ? reply.structure?.plan : nil
            mariaDBNumericRebuildPlans[session] = structureReceipt.numericRebuildPreview ? reply.structure?.plan : nil
        }
        retainMariaDBNativeStorageAppend(command, reply: reply, admission: structureReceipt)
        retainMariaDBColumnConversion(command, reply: reply, admission: structureReceipt)
        retainMariaDBVarcharWiden(command, reply: reply, admission: structureReceipt)
        retainMariaDBMixedRebuild(command, reply: reply, admission: structureReceipt)
        retainMariaDBAutoIncrementEnable(command, reply: reply, admission: structureReceipt)
        retainMariaDBTimestampHistory(command, reply: reply, admission: structureReceipt)
        retainMariaDBTimestampHistoryAppend(command, reply: reply, admission: structureReceipt)
        retainMariaDBFiniteRangeReceipt(command, reply: reply)
        if let session = command.sessionId, command.type == "structure.apply",
           reply.type == "structure.apply.result" || (reply.outcomeUnknown == true && structureReceipt.dropTableInvocation != nil) {
            mariaDBDropTablePlans.removeValue(forKey: session)
            mariaDBDropTableExecutions[session] = structureReceipt.dropTableInvocation
        }
        if let session = command.sessionId, command.type == "structure.apply",
           reply.type == "structure.apply.result" || (reply.outcomeUnknown == true && structureReceipt.autoIncrementRemovalInvocation != nil) {
            mariaDBAutoIncrementRemovalPlans.removeValue(forKey: session)
            mariaDBAutoIncrementRemovalExecutions[session] = structureReceipt.autoIncrementRemovalInvocation
        }
        if let session = command.sessionId, command.type == "structure.apply",
           reply.type == "structure.apply.result" || (reply.outcomeUnknown == true && structureReceipt.numericRebuildInvocation != nil) {
            mariaDBNumericRebuildPlans.removeValue(forKey: session)
            mariaDBNumericRebuildExecutions[session] = structureReceipt.numericRebuildInvocation
        }
        retainMariaDBStorageConversion(command, reply: reply)
    }

    private struct StructureReceiptAdmission {
        var signednessPreview = false
        var dropTablePreview = false
        var dropTableInvocation: StructureApply? = nil
        var autoIncrementRemovalPreview = false
        var autoIncrementRemovalInvocation: (invocation: StructureApply, target: StructureTarget)? = nil
        var autoIncrementEnablePreview = false
        var autoIncrementEnableInvocation: MariaDBTableRebuildReceipt? = nil
        var mixedRebuildPreview = false
        var mixedRebuildInvocation: MariaDBMixedRebuildReceipt? = nil
        var numericRebuildPreview = false
        var numericRebuildInvocation: MariaDBTableRebuildReceipt? = nil
        var varcharWidenPreview = false
        var varcharWidenInvocation: MariaDBVarcharWidenReceipt? = nil
        var columnConversionPreview = false
        var columnConversionInvocation: MariaDBColumnConversionReceipt? = nil
        var storageAppendPreviewEngine: String? = nil
        var storageAppendInvocation: MariaDBNativeStorageAppendReceipt? = nil
        var timestampHistoryPreview = false
        var timestampHistoryInvocation: MariaDBTimestampHistoryReceipt?
        var timestampHistoryAppendPreview = false
        var timestampHistoryAppendInvocation: MariaDBTimestampHistoryAppendReceipt?
    }

    private func retireMariaDBNativeStorageAppend(_ session: String) {
        mariaDBNativeStorageAppendOwners.remove(session)
        mariaDBNativeStorageAppendPlans.removeValue(forKey: session)
        mariaDBNativeStorageAppendExecutions.removeValue(forKey: session)
    }

    private func retireMariaDBColumnConversion(_ session: String) {
        mariaDBColumnConversionPlans.removeValue(forKey: session)
        mariaDBColumnConversionExecutions.removeValue(forKey: session)
        mariaDBColumnConversionValidations.removeValue(forKey: session)
    }

    @inline(never)
    private func retainMariaDBAutoIncrementEnable(_ command: BackendCommand, reply: BackendMessage, admission: StructureReceiptAdmission) {
        guard let session = command.sessionId else { return }
        switch command.type {
        case "structure.load", "structure.preview", "structure.close":
            mariaDBAutoIncrementEnablePlans[session] = admission.autoIncrementEnablePreview ? reply.structure?.plan : nil
            if command.structure?.observeMariaDBAutoIncrementEnable == true, reply.type == "error" {
                mariaDBStructureBaselines.removeValue(forKey: session)
            }
        case "structure.apply":
            if reply.type == "structure.apply.result" || reply.outcomeUnknown == true && admission.autoIncrementEnableInvocation != nil {
                mariaDBAutoIncrementEnablePlans.removeValue(forKey: session)
                mariaDBAutoIncrementEnableExecutions[session] = admission.autoIncrementEnableInvocation
            }
        default: break
        }
    }

    @inline(never)
    private func retainMariaDBMixedRebuild(_ command: BackendCommand, reply: BackendMessage, admission: StructureReceiptAdmission) {
        guard let session = command.sessionId else { return }
        switch command.type {
        case "structure.load", "structure.close", "structure.preview":
            mariaDBMixedRebuildPlans[session] = admission.mixedRebuildPreview ? reply.structure?.plan.map { ($0, command.structure?.draft?.columnOrder) } : nil
            if command.structure?.observeMariaDBMixedRebuild == true, reply.type == "error" {
                mariaDBStructureBaselines.removeValue(forKey: session)
            }
        case "structure.apply":
            if reply.type == "structure.apply.result" || reply.outcomeUnknown == true && admission.mixedRebuildInvocation != nil {
                mariaDBMixedRebuildPlans.removeValue(forKey: session)
                mariaDBMixedRebuildExecutions[session] = admission.mixedRebuildInvocation.map { ($0, reply.structure?.outcome) }
            }
        default: break
        }
    }

    @inline(never)
    private func retainMariaDBVarcharWiden(_ command: BackendCommand, reply: BackendMessage, admission: StructureReceiptAdmission) {
        guard let session = command.sessionId else { return }
        switch command.type {
        case "structure.load", "structure.close", "structure.preview":
            mariaDBVarcharWidenPlans.removeValue(forKey: session)
            if command.structure?.observeMariaDBVarcharWiden == true, reply.type == "error" {
                mariaDBStructureBaselines.removeValue(forKey: session)
            }
            if admission.varcharWidenPreview, let plan = reply.structure?.plan,
               let change = command.structure?.draft?.mariaDBVarcharWidenChange {
                mariaDBVarcharWidenPlans[session] = (plan, change)
            }
        case "structure.apply":
            if reply.type == "structure.apply.result" || reply.outcomeUnknown == true && admission.varcharWidenInvocation != nil {
                mariaDBVarcharWidenPlans.removeValue(forKey: session)
                mariaDBVarcharWidenExecutions[session] = admission.varcharWidenInvocation.map { ($0, reply.structure?.outcome) }
            }
        default: break
        }
    }

    private func retainMariaDBColumnConversion(_ command: BackendCommand, reply: BackendMessage, admission: StructureReceiptAdmission) {
        guard let session = command.sessionId else { return }
        switch command.type {
        case "structure.load", "structure.close", "structure.preview":
            mariaDBColumnConversionPlans.removeValue(forKey: session)
            mariaDBColumnConversionValidations.removeValue(forKey: session)
            if command.structure?.observeMariaDBIntegerNarrowing == true || command.structure?.observeMariaDBCharset == true ||
                command.structure?.observeMariaDBVarcharNarrowing == true || command.structure?.observeMariaDBDecimalNarrowing == true, reply.type == "error" {
                mariaDBStructureBaselines.removeValue(forKey: session)
            }
            if admission.columnConversionPreview, let plan = reply.structure?.plan, let draft = command.structure?.draft,
               let column = (draft.mariaDBIntegerNarrowingChange ?? draft.mariaDBCharsetChange ?? draft.mariaDBVarcharNarrowingChange ?? draft.mariaDBDecimalNarrowingChange)?.name,
               let checkID = plan.validationChecks.first?.id {
                mariaDBColumnConversionPlans[session] = (plan, column, checkID, (draft.mariaDBVarcharNarrowingChange ?? draft.mariaDBDecimalNarrowingChange)?.type)
            }
        case "structure.validate":
            if let validation = reply.structure?.validation, let id = validation.checks.first?.id, isMariaDBColumnConversionCheck(id) {
                mariaDBColumnConversionValidations[session] = validation
            }
        case "structure.apply":
            if reply.type == "structure.apply.result" || reply.outcomeUnknown == true && admission.columnConversionInvocation != nil {
                mariaDBColumnConversionPlans.removeValue(forKey: session)
                mariaDBColumnConversionExecutions[session] = admission.columnConversionInvocation
            }
        default: break
        }
    }

    private func retainMariaDBNativeStorageAppend(_ command: BackendCommand, reply: BackendMessage, admission: StructureReceiptAdmission) {
        guard let session = command.sessionId else { return }
        switch command.type {
        case "structure.load", "structure.close":
            if command.structure?.observeMariaDBNativeStorageAppend == true, reply.structure?.baseline?.mariaDBNativeStorageAppendEngine != nil {
                mariaDBNativeStorageAppendOwners.insert(session)
            } else {
                mariaDBNativeStorageAppendOwners.remove(session)
            }
            mariaDBNativeStorageAppendPlans.removeValue(forKey: session)
        case "structure.preview":
            if let engine = admission.storageAppendPreviewEngine, let plan = reply.structure?.plan,
               let column = command.structure?.draft?.columns.first?.name {
                mariaDBNativeStorageAppendPlans[session] = (plan, engine, column)
            } else {
                mariaDBNativeStorageAppendPlans.removeValue(forKey: session)
            }
        case "structure.apply":
            if reply.type == "structure.apply.result" || (reply.outcomeUnknown == true && admission.storageAppendInvocation != nil) {
                mariaDBNativeStorageAppendPlans.removeValue(forKey: session)
                mariaDBNativeStorageAppendExecutions[session] = admission.storageAppendInvocation
            }
        default: break
        }
    }

    @inline(never)
    private func retainMariaDBTimestampHistoryAppend(_ command: BackendCommand, reply: BackendMessage, admission: StructureReceiptAdmission) {
        guard let session = command.sessionId else { return }
        switch command.type {
        case "structure.preview":
            if admission.timestampHistoryAppendPreview, let plan = reply.structure?.plan,
               let column = command.structure?.draft?.mariaDBTimestampHistoryAppendColumn {
                mariaDBTimestampHistoryAppendPlans[session] = (plan, column)
            } else {
                mariaDBTimestampHistoryAppendPlans.removeValue(forKey: session)
            }
        case "structure.load", "structure.close":
            mariaDBTimestampHistoryAppendPlans.removeValue(forKey: session)
        case "structure.apply", "structure.status":
            if var receipt = admission.timestampHistoryAppendInvocation, reply.type != "error" || reply.outcomeUnknown == true {
                if let outcome = reply.structure?.outcome, outcome.state != "applying" { receipt.outcome = outcome }
                mariaDBTimestampHistoryAppendExecutions[session] = receipt
                if command.type == "structure.apply" {
                    mariaDBTimestampHistoryAppendPlans.removeValue(forKey: session)
                    mariaDBStructureBaselines.removeValue(forKey: session)
                }
            } else if reply.type == "structure.apply.result" {
                mariaDBTimestampHistoryAppendExecutions.removeValue(forKey: session)
            }
        default: break
        }
    }

    @inline(never)
    private func retainMariaDBTimestampHistory(_ command: BackendCommand, reply: BackendMessage, admission: StructureReceiptAdmission) {
        guard let session = command.sessionId else { return }
        switch command.type {
        case "structure.preview":
            if admission.timestampHistoryPreview, let plan = reply.structure?.plan, let draft = command.structure?.draft {
                mariaDBTimestampHistoryPlans[session] = (plan, draft)
            } else {
                mariaDBTimestampHistoryPlans.removeValue(forKey: session)
            }
        case "structure.load", "structure.close":
            mariaDBTimestampHistoryPlans.removeValue(forKey: session)
        case "structure.apply", "structure.status":
            if let receipt = admission.timestampHistoryInvocation,
               reply.type != "error" || reply.outcomeUnknown == true {
                var latest = receipt
                if let outcome = reply.structure?.outcome, outcome.state != "applying" { latest.outcome = outcome }
                mariaDBTimestampHistoryExecutions[session] = latest
                if command.type == "structure.apply" { mariaDBTimestampHistoryPlans.removeValue(forKey: session) }
            } else if reply.type == "structure.apply.result" {
                mariaDBTimestampHistoryExecutions.removeValue(forKey: session)
            }
        default: break
        }
    }

    private func validateStructureReply(_ reply: BackendMessage, command: BackendCommand, started: Bool) throws -> StructureReceiptAdmission {
        guard command.type.hasPrefix("structure.") else { return .init() }
        if reply.type == "error" {
            return .init(dropTableInvocation: mariaDBDropTableApply(command.structure?.apply, sessionId: command.sessionId),
                         autoIncrementRemovalInvocation: mariaDBAutoIncrementRemovalApply(command.structure?.apply, sessionId: command.sessionId),
                         autoIncrementEnableInvocation: mariaDBAutoIncrementEnableApply(command.structure?.apply, sessionId: command.sessionId),
                         mixedRebuildInvocation: mariaDBMixedRebuildApply(command.structure?.apply, sessionId: command.sessionId),
                         numericRebuildInvocation: mariaDBNumericRebuildApply(command.structure?.apply, sessionId: command.sessionId),
                         varcharWidenInvocation: mariaDBVarcharWidenApply(command.structure?.apply, sessionId: command.sessionId),
                         columnConversionInvocation: mariaDBColumnConversionInvocation(command.structure?.apply, sessionId: command.sessionId),
                         storageAppendInvocation: mariaDBNativeStorageAppendApply(command.structure?.apply, sessionId: command.sessionId),
                         timestampHistoryInvocation: mariaDBTimestampHistoryApply(command.structure?.apply, sessionId: command.sessionId),
                         timestampHistoryAppendInvocation: mariaDBTimestampHistoryAppendApply(command.structure?.apply, sessionId: command.sessionId))
        }
        if command.type.hasPrefix("structure.physical.") {
            try validatePhysicalStructureReply(reply, command: command, started: started)
            return .init()
        }
        if command.type.hasPrefix("structure.migration.") {
            try validateMigrationStructureReply(reply, command: command, started: started)
            return .init()
        }
        guard started, reply.structure?.valid(for: reply.type) == true else { throw BackendTransportError(.invalidMessage) }
        let rebuild = try validateMariaDBNumericRebuildReply(reply, command: command)
        let mixed = try validateMariaDBMixedRebuildReply(reply, command: command)
        let historyAppend = try validateMariaDBTimestampHistoryAppendReply(reply, command: command)
        let timestampHistory = try validateMariaDBTimestampHistoryReply(reply, command: command, scopedAppendPreview: historyAppend.preview)
        let narrowing = try validateMariaDBColumnConversionReply(reply, command: command)
        let varcharWiden = try validateMariaDBVarcharWidenReply(reply, command: command)
        let autoIncrement = try validateMariaDBAutoIncrementEnableReply(reply, command: command)
        var receipt = try validateTableStructureReply(reply, command: command, scopedPreview: rebuild.preview || mixed.preview || narrowing.preview || varcharWiden.preview || autoIncrement.preview || timestampHistory.preview || historyAppend.preview)
        receipt.autoIncrementEnablePreview = autoIncrement.preview
        receipt.autoIncrementEnableInvocation = autoIncrement.invocation
        receipt.mixedRebuildPreview = mixed.preview
        receipt.mixedRebuildInvocation = mixed.invocation
        receipt.numericRebuildPreview = rebuild.preview
        receipt.numericRebuildInvocation = rebuild.invocation
        receipt.varcharWidenPreview = varcharWiden.preview
        receipt.varcharWidenInvocation = varcharWiden.invocation
        receipt.columnConversionPreview = narrowing.preview
        receipt.columnConversionInvocation = narrowing.invocation
        receipt.timestampHistoryPreview = timestampHistory.preview
        receipt.timestampHistoryInvocation = timestampHistory.invocation
        receipt.timestampHistoryAppendPreview = historyAppend.preview
        receipt.timestampHistoryAppendInvocation = historyAppend.invocation
        return receipt
    }

    @inline(never)
    private func validateMariaDBVarcharWidenReply(_ reply: BackendMessage, command: BackendCommand) throws -> (preview: Bool, invocation: MariaDBVarcharWidenReceipt?) {
        if let baseline = reply.structure?.baseline, baseline.hasMariaDBVarcharWidenEvidence {
            guard command.type == "structure.load", command.structure?.observeMariaDBVarcharWiden == true,
                  let target = command.structure?.target,
                  baseline.target == .init(schema: target.schema, table: target.table, create: false),
                  supportsMariaDBVarcharWiden(sessionId: command.sessionId),
                  !baseline.mariaDBVarcharWidenColumns.isEmpty else { throw BackendTransportError(.invalidMessage) }
        }
        guard reply.structure?.outcome?.observed?.hasMariaDBVarcharWidenEvidence != true else {
            throw BackendTransportError(.invalidMessage)
        }
        if let (draft, baseline) = mariaDBVarcharWidenPreview(command) {
            guard reply.structure?.plan?.matchesMariaDBVarcharWiden(draft, baseline: baseline) == true else {
                throw BackendTransportError(.invalidMessage)
            }
            return (true, nil)
        }
        let invocation = mariaDBVarcharWidenApply(command.structure?.apply, sessionId: command.sessionId)
        let retained = command.type == "structure.status" && supportsMariaDBVarcharWiden(sessionId: command.sessionId, retainedStatus: true)
            ? command.sessionId.flatMap { mariaDBVarcharWidenExecutions[$0] } : nil
        if let receipt = retained?.receipt ?? invocation {
            guard let outcome = reply.structure?.outcome, receipt.matches(outcome),
                  retained?.outcome == nil || retained?.outcome == outcome else { throw BackendTransportError(.invalidMessage) }
        }
        return (false, invocation)
    }

    @inline(never)
    private func validateMariaDBTimestampHistoryAppendReply(_ reply: BackendMessage, command: BackendCommand) throws
        -> (preview: Bool, invocation: MariaDBTimestampHistoryAppendReceipt?) {
        if let baseline = reply.structure?.baseline, baseline.mariaDBTimestampHistoryAppendAvailable != nil {
            guard command.type == "structure.load", command.structure?.observeMariaDBTimestampHistoryAppend == true,
                  command.structure?.target == baseline.target, baseline.admitsMariaDBTimestampHistoryAppend,
                  supportsMariaDBTimestampHistoryAppend(sessionId: command.sessionId) else { throw BackendTransportError(.invalidMessage) }
        }
        if let (draft, baseline) = mariaDBTimestampHistoryAppendPreview(command) {
            guard reply.structure?.plan?.matchesMariaDBTimestampHistoryAppend(draft, baseline: baseline) == true else {
                throw BackendTransportError(.invalidMessage)
            }
            return (true, nil)
        }
        var invocation = mariaDBTimestampHistoryAppendApply(command.structure?.apply, sessionId: command.sessionId)
        if command.type == "structure.status", let session = command.sessionId,
           supportsMariaDBTimestampHistoryAppend(sessionId: session, retainedStatus: true) {
            let active = pending.values.first { $0.command.sessionId == session && $0.command.type == "structure.apply" }
            invocation = mariaDBTimestampHistoryAppendExecutions[session] ??
                mariaDBTimestampHistoryAppendApply(active?.command.structure?.apply, sessionId: session)
        }
        if let invocation {
            guard let value = reply.structure?.outcome, invocation.admits(value) else { throw BackendTransportError(.invalidMessage) }
        } else if reply.structure?.outcome?.observed?.mariaDBTimestampHistoryAppendAvailable != nil {
            throw BackendTransportError(.invalidMessage)
        }
        return (false, invocation)
    }

    @inline(never)
    private func validateMariaDBTimestampHistoryReply(_ reply: BackendMessage, command: BackendCommand, scopedAppendPreview: Bool) throws -> (preview: Bool, invocation: MariaDBTimestampHistoryReceipt?) {
        let baseline = reply.structure?.baseline
        if command.structure?.reconcileMariaDBTimestampHistory == true {
            guard command.type == "structure.load", supportsMariaDBTimestampHistory(sessionId: command.sessionId),
                  let requested = command.structure?.target,
                  baseline?.observesMariaDBTimestampHistory(target: .init(schema: requested.schema, table: requested.table, create: false)) == true else {
                throw BackendTransportError(.invalidMessage)
            }
        } else if baseline?.mariaDBTimestampHistory != nil, baseline?.mariaDBTimestampHistoryAppendAvailable == nil {
            throw BackendTransportError(.invalidMessage)
        }
        if let (draft, baseline) = mariaDBTimestampHistoryPreview(command) {
            guard reply.structure?.plan?.matchesMariaDBTimestampHistory(draft, baseline: baseline) == true else {
                throw BackendTransportError(.invalidMessage)
            }
            return (true, nil)
        }
        guard scopedAppendPreview || reply.structure?.plan?.consequences.contains(where: { $0.kind == "timestampHistory" }) != true else {
            throw BackendTransportError(.invalidMessage)
        }

        var invocation = mariaDBTimestampHistoryApply(command.structure?.apply, sessionId: command.sessionId)
        if command.type == "structure.status", let session = command.sessionId,
           supportsMariaDBTimestampHistory(sessionId: session, retainedStatus: true) {
            invocation = mariaDBTimestampHistoryExecutions[session]
            if invocation == nil {
                let active = pending.values.first { $0.command.sessionId == session && $0.command.type == "structure.apply" }
                invocation = mariaDBTimestampHistoryApply(active?.command.structure?.apply, sessionId: session)
            }
        }
        let outcome = reply.structure?.outcome
        if let invocation {
            guard let outcome, invocation.admits(outcome) else { throw BackendTransportError(.invalidMessage) }
        } else if outcome?.observed?.mariaDBTimestampHistory != nil, outcome?.observed?.mariaDBTimestampHistoryAppendAvailable == nil {
            throw BackendTransportError(.invalidMessage)
        }
        return (false, invocation)
    }

    @inline(never)
    private func validateMariaDBColumnConversionReply(_ reply: BackendMessage, command: BackendCommand) throws
        -> (preview: Bool, invocation: MariaDBColumnConversionReceipt?) {
        if let baseline = reply.structure?.baseline, baseline.hasMariaDBIntegerNarrowingEvidence {
            guard command.type == "structure.load", command.structure?.observeMariaDBIntegerNarrowing == true,
                  supportsMariaDBIntegerNarrowing(sessionId: command.sessionId), !baseline.mariaDBIntegerNarrowingColumns.isEmpty else {
                throw BackendTransportError(.invalidMessage)
            }
        }
        if let baseline = reply.structure?.baseline, baseline.hasMariaDBCharsetEvidence {
            guard command.type == "structure.load", command.structure?.observeMariaDBCharset == true,
                  supportsMariaDBCharset(sessionId: command.sessionId), !baseline.mariaDBCharsetColumns.isEmpty else {
                throw BackendTransportError(.invalidMessage)
            }
        }
        if let baseline = reply.structure?.baseline, baseline.hasMariaDBDecimalNarrowingEvidence {
            guard command.type == "structure.load", command.structure?.observeMariaDBDecimalNarrowing == true,
                  supportsMariaDBDecimalNarrowing(sessionId: command.sessionId), let target = command.structure?.target,
                  baseline.target == .init(schema: target.schema, table: target.table, create: false),
                  !baseline.mariaDBDecimalNarrowingColumns.isEmpty else { throw BackendTransportError(.invalidMessage) }
        }
        if let baseline = reply.structure?.baseline, baseline.hasMariaDBVarcharNarrowingEvidence {
            guard command.type == "structure.load", command.structure?.observeMariaDBVarcharNarrowing == true,
                  supportsMariaDBVarcharNarrowing(sessionId: command.sessionId), let target = command.structure?.target,
                  baseline.target == .init(schema: target.schema, table: target.table, create: false),
                  !baseline.mariaDBVarcharNarrowingColumns.isEmpty else { throw BackendTransportError(.invalidMessage) }
        }
        guard reply.structure?.outcome?.observed?.hasMariaDBDecimalNarrowingEvidence != true,
              reply.structure?.outcome?.observed?.hasMariaDBVarcharNarrowingEvidence != true,
              reply.structure?.outcome?.observed?.hasMariaDBIntegerNarrowingEvidence != true,
              reply.structure?.outcome?.observed?.hasMariaDBCharsetEvidence != true else { throw BackendTransportError(.invalidMessage) }
        if let (draft, baseline) = mariaDBColumnConversionPreview(command) {
            let plan = reply.structure?.plan
            let matches: Bool? = if draft.mariaDBDecimalNarrowing {
                plan?.matchesMariaDBDecimalNarrowing(draft, baseline: baseline)
            } else if draft.mariaDBVarcharNarrowing {
                plan?.matchesMariaDBVarcharNarrowing(draft, baseline: baseline)
            } else if draft.mariaDBCharsetChange != nil {
                plan?.matchesMariaDBCharset(draft, baseline: baseline)
            } else {
                plan?.matchesMariaDBIntegerNarrowing(draft, baseline: baseline)
            }
            guard matches == true else {
                throw BackendTransportError(.invalidMessage)
            }
            return (true, nil)
        }
        let report = reply.structure?.validation
        guard reply.structure?.plan?.validationChecks.contains(where: { isMariaDBColumnConversionCheck($0.id) }) != true else {
            throw BackendTransportError(.invalidMessage)
        }
        let isStatus = command.type == "structure.status" && (supportsMariaDBIntegerNarrowing(sessionId: command.sessionId, retainedStatus: true) ||
            supportsMariaDBCharset(sessionId: command.sessionId, retainedStatus: true) ||
            supportsMariaDBVarcharNarrowing(sessionId: command.sessionId, retainedStatus: true) ||
            supportsMariaDBDecimalNarrowing(sessionId: command.sessionId, retainedStatus: true))
        if let validation = mariaDBColumnConversionInvocation(command.structure?.validation, sessionId: command.sessionId) {
            guard let report, report.planId.utf8.elementsEqual(validation.invocation.planId.utf8), report.digest == validation.invocation.digest,
                  report.executionId.utf8.elementsEqual(validation.invocation.executionId.utf8), report.checks.map(\.id) == [validation.checkID] else {
                throw BackendTransportError(.invalidMessage)
            }
        } else if isStatus, let previous = command.sessionId.flatMap({ mariaDBColumnConversionValidations[$0] }) {
            guard report == previous else { throw BackendTransportError(.invalidMessage) }
        } else if report?.checks.contains(where: { isMariaDBColumnConversionCheck($0.id) }) == true {
            throw BackendTransportError(.invalidMessage)
        }
        let invocation = mariaDBColumnConversionInvocation(command.structure?.apply, sessionId: command.sessionId)
        let retained = isStatus ? command.sessionId.flatMap { mariaDBColumnConversionExecutions[$0] } : invocation
        if let retained {
            guard let outcome = reply.structure?.outcome, retained.matches(outcome) else { throw BackendTransportError(.invalidMessage) }
        }
        return (false, invocation)
    }

    private func validateMariaDBAutoIncrementEnableReply(_ reply: BackendMessage, command: BackendCommand) throws
        -> (preview: Bool, invocation: MariaDBTableRebuildReceipt?) {
        if let baseline = reply.structure?.baseline, baseline.hasMariaDBAutoIncrementEnableEvidence {
            guard command.type == "structure.load", command.structure?.observeMariaDBAutoIncrementEnable == true,
                  supportsMariaDBAutoIncrementEnable(sessionId: command.sessionId), baseline.mariaDBAutoIncrementEnableColumn != nil else {
                throw BackendTransportError(.invalidMessage)
            }
        }
        guard reply.structure?.outcome?.observed?.hasMariaDBAutoIncrementEnableEvidence != true else {
            throw BackendTransportError(.invalidMessage)
        }
        if let (draft, baseline) = mariaDBAutoIncrementEnablePreview(command) {
            guard reply.structure?.plan?.matchesMariaDBAutoIncrementEnable(draft, baseline: baseline) == true else {
                throw BackendTransportError(.invalidMessage)
            }
            return (true, nil)
        }
        let invocation = mariaDBAutoIncrementEnableApply(command.structure?.apply, sessionId: command.sessionId)
        let retained = command.type == "structure.status" && supportsMariaDBAutoIncrementEnable(sessionId: command.sessionId, retainedStatus: true)
            ? command.sessionId.flatMap { mariaDBAutoIncrementEnableExecutions[$0] } : invocation
        if let retained {
            guard reply.structure?.validation == nil,
                  reply.structure?.outcome?.matchesMariaDBAutoIncrementEnable(retained.invocation, target: retained.target) == true else {
                throw BackendTransportError(.invalidMessage)
            }
        }
        return (false, invocation)
    }

    @inline(never)
    private func validateMariaDBMixedRebuildReply(_ reply: BackendMessage, command: BackendCommand) throws -> (preview: Bool, invocation: MariaDBMixedRebuildReceipt?) {
        if let baseline = reply.structure?.baseline, baseline.mariaDBMixedRebuildAvailable != nil {
            guard command.type == "structure.load", command.structure?.observeMariaDBMixedRebuild == true,
                  supportsMariaDBMixedRebuild(sessionId: command.sessionId), baseline.admitsMariaDBMixedRebuild else {
                throw BackendTransportError(.invalidMessage)
            }
        }
        guard reply.structure?.outcome?.observed?.mariaDBMixedRebuildAvailable == nil else {
            throw BackendTransportError(.invalidMessage)
        }
        if let (draft, baseline) = mariaDBMixedRebuildPreview(command) {
            guard reply.structure?.plan?.matchesMariaDBMixedRebuild(draft, baseline: baseline) == true else {
                throw BackendTransportError(.invalidMessage)
            }
            return (true, nil)
        }
        let invocation = mariaDBMixedRebuildApply(command.structure?.apply, sessionId: command.sessionId)
        let retained = command.type == "structure.status" && supportsMariaDBMixedRebuild(sessionId: command.sessionId, retainedStatus: true)
            ? command.sessionId.flatMap { mariaDBMixedRebuildExecutions[$0] } : nil
        if let receipt = retained?.receipt ?? invocation {
            guard let outcome = reply.structure?.outcome, receipt.matches(outcome),
                  retained?.outcome == nil || retained?.outcome == outcome else { throw BackendTransportError(.invalidMessage) }
        }
        return (false, invocation)
    }

    @inline(never)
    private func validateMariaDBNumericRebuildReply(_ reply: BackendMessage, command: BackendCommand) throws -> (preview: Bool, invocation: MariaDBTableRebuildReceipt?) {
        if let baseline = reply.structure?.baseline, baseline.mariaDBNumericRebuildAvailable != nil {
            guard command.type == "structure.load", command.structure?.observeMariaDBNumericRebuild == true,
                  supportsMariaDBNumericRebuild(sessionId: command.sessionId), baseline.admitsMariaDBNumericRebuild else {
                throw BackendTransportError(.invalidMessage)
            }
        }
        guard reply.structure?.outcome?.observed?.mariaDBNumericRebuildAvailable == nil else { throw BackendTransportError(.invalidMessage) }
        if let (draft, baseline) = mariaDBNumericRebuildPreview(command) {
            guard reply.structure?.plan?.matchesMariaDBNumericRebuild(draft, baseline: baseline) == true else {
                throw BackendTransportError(.invalidMessage)
            }
            return (true, nil)
        }
        let invocation = mariaDBNumericRebuildApply(command.structure?.apply, sessionId: command.sessionId)
        let retained = command.type == "structure.status" && supportsMariaDBNumericRebuild(sessionId: command.sessionId, retainedStatus: true)
            ? command.sessionId.flatMap { mariaDBNumericRebuildExecutions[$0] } : invocation
        if let retained {
            guard reply.structure?.outcome?.matchesMariaDBNumericRebuild(retained.invocation, target: retained.target) == true else {
                throw BackendTransportError(.invalidMessage)
            }
        }
        return (false, invocation)
    }

    private func validatePhysicalStructureReply(_ reply: BackendMessage, command: BackendCommand, started: Bool) throws {
        let physicalAdmitted = supportsPhysicalStructure(sessionId: command.sessionId, retainedStatus: ["structure.physical.status", "structure.physical.close"].contains(command.type))
        let rangeTailAdmitted = command.sessionId.map { supportsMariaDBRangeTail(sessionId: $0, retainedStatus: command.type == "structure.physical.status") } == true
        guard (started || command.type == "structure.physical.status"), physicalAdmitted, reply.type == command.terminalType,
              let structure = reply.structure, structure.baseline == nil, structure.plan == nil, structure.outcome == nil,
              structure.validation == nil, structure.migration == nil else { throw BackendTransportError(.invalidMessage) }
        if let physical = reply.structure?.physical,
           physical.inspection?.operations.contains(structureMariaDBRangeTailOperation) == true || physical.draft?.intent.kind == structureMariaDBRangeTailOperation {
            guard rangeTailAdmitted else { throw BackendTransportError(.invalidMessage) }
        }
        if let physical = reply.structure?.physical,
           physical.inspection?.operations.contains(structureMariaDBRangeTailDropOperation) == true || physical.draft?.intent.kind == structureMariaDBRangeTailDropOperation {
            guard let session = command.sessionId, supportsMariaDBRangeTailDrop(sessionId: session, retainedStatus: command.type == "structure.physical.status") else {
                throw BackendTransportError(.invalidMessage)
            }
        }
        if let physical = reply.structure?.physical,
           physical.inspection?.operations.contains(structureMariaDBRangeTailSplitOperation) == true || physical.draft?.intent.kind == structureMariaDBRangeTailSplitOperation {
            guard let session = command.sessionId, supportsMariaDBRangeTailSplit(sessionId: session, retainedStatus: command.type == "structure.physical.status") else {
                throw BackendTransportError(.invalidMessage)
            }
        }
        try PhysicalTransportAdmission.validate(structure.physical, command: command)
        try validateMariaDBStorageReply(structure.physical, command: command)
        try validateMariaDBFiniteRangeReply(structure.physical, command: command)
    }

    @inline(never)
    private func validateMariaDBFiniteRangeCommand(_ command: BackendCommand) throws {
        guard let session = command.sessionId, let payload = command.structure?.physical else { return }
        let lease = mariaDBFiniteRangeLeases[session]
        if payload.mariaDBFiniteRangeCreate != nil {
            guard command.type == "structure.physical.inspect", supportsMariaDBFiniteRangeCreate(sessionId: session) else {
                throw BackendRequestError.invalidCommand
            }
        }
        if payload.mariaDBFiniteRangeRemove != nil {
            guard command.type == "structure.physical.inspect", supportsMariaDBFiniteRangeRemove(sessionId: session) else {
                throw BackendRequestError.invalidCommand
            }
        }
        if payload.mariaDBRangeTruncate != nil {
            guard command.type == "structure.physical.inspect", supportsMariaDBRangeTruncate(sessionId: session) else {
                throw BackendRequestError.invalidCommand
            }
        }
        if payload.mariaDBRangeExchange != nil {
            guard command.type == "structure.physical.inspect", supportsMariaDBRangeExchange(sessionId: session) else {
                throw BackendRequestError.invalidCommand
            }
        }
        if payload.mariaDBRangeInteriorDrop != nil {
            guard command.type == "structure.physical.inspect", supportsMariaDBRangeInteriorDrop(sessionId: session) else {
                throw BackendRequestError.invalidCommand
            }
        }
        if payload.mariaDBList != nil {
            guard command.type == "structure.physical.inspect", supportsMariaDBList(sessionId: session) else { throw BackendRequestError.invalidCommand }
        }
        if payload.mariaDBKeyCreate != nil {
            guard command.type == "structure.physical.inspect", supportsMariaDBKeyCreate(sessionId: session) else { throw BackendRequestError.invalidCommand }
        }
        if payload.mariaDBKeyResize != nil {
            guard command.type == "structure.physical.inspect", supportsMariaDBKeyResize(sessionId: session) else { throw BackendRequestError.invalidCommand }
        }
        if payload.mariaDBHashResize != nil {
            guard command.type == "structure.physical.inspect", supportsMariaDBHashResize(sessionId: session) else {
                throw BackendRequestError.invalidCommand
            }
        }
        if payload.mariaDBHashCreate != nil {
            guard command.type == "structure.physical.inspect", supportsMariaDBHashCreate(sessionId: session) else {
                throw BackendRequestError.invalidCommand
            }
        }
        if let draft = payload.draft, draft.intent.usesMariaDBFiniteRangeReceipt {
            guard command.type == "structure.physical.preview", supportsMariaDBFiniteRangeScope(draft.intent, session: session),
                  let lease, lease.operations.contains(draft.intent.kind), let source = lease.source else { throw BackendRequestError.invalidCommand }
            let eligible = switch draft.intent.kind {
            case structureMariaDBRangeExchangeOperation: source.admitsMariaDBRangeExchangeDraft(draft)
            case structureMariaDBRangeTruncateOperation: source.admitsMariaDBRangeTruncateDraft(draft)
            case structureMariaDBRangeInteriorDropOperation: source.admitsMariaDBRangeInteriorDropDraft(draft)
            case structureMariaDBHashResizeOperation: source.admitsMariaDBHashResizeDraft(draft)
            case structureMariaDBHashCreateOperation: source.admitsMariaDBHashCreateDraft(draft)
            case structureMariaDBListCreateOperation, structureMariaDBListAppendOperation: source.admitsMariaDBListDraft(draft)
            case structureMariaDBKeyCreateOperation, structureMariaDBKeyResizeOperation: source.admitsMariaDBKeyDraft(draft)
            case structureMariaDBFiniteRangeRemoveOperation: source.admitsMariaDBFiniteRangeRemoveDraft(draft)
            default: source.admitsMariaDBFiniteRangeDraft(draft)
            }
            guard eligible else { throw BackendRequestError.invalidCommand }
        }
        if let apply = payload.apply, command.type == "structure.physical.apply", let lease {
            if lease.plan != nil && lease.invocation(apply) == nil { throw BackendRequestError.invalidCommand }
            if let previous = lease.receipt, apply.planId.utf8.elementsEqual(previous.plan.id.utf8) {
                throw BackendRequestError.invalidCommand
            }
        }
    }

    @inline(never)
    private func validateMariaDBFiniteRangeReply(_ reply: StructurePhysicalReply?, command: BackendCommand) throws {
        guard let reply, let session = command.sessionId else { return }
        let lease = mariaDBFiniteRangeLeases[session]
        let retained = command.type == "structure.physical.status"
        if reply.inspection?.operations.contains(structureMariaDBFiniteRangeCreateOperation) == true {
            guard supportsMariaDBFiniteRangeCreate(sessionId: session), command.structure?.physical?.mariaDBFiniteRangeCreate == true else {
                throw BackendTransportError(.invalidMessage)
            }
        }
        if reply.inspection?.operations.contains(structureMariaDBFiniteRangeRemoveOperation) == true {
            guard supportsMariaDBFiniteRangeRemove(sessionId: session), command.structure?.physical?.mariaDBFiniteRangeRemove == true else {
                throw BackendTransportError(.invalidMessage)
            }
        }
        if reply.inspection?.operations.contains(structureMariaDBRangeTruncateOperation) == true {
            guard supportsMariaDBRangeTruncate(sessionId: session), command.structure?.physical?.mariaDBRangeTruncate == true else {
                throw BackendTransportError(.invalidMessage)
            }
        }
        if reply.inspection?.operations.contains(structureMariaDBRangeExchangeOperation) == true {
            guard supportsMariaDBRangeExchange(sessionId: session), command.structure?.physical?.mariaDBRangeExchange == true else {
                throw BackendTransportError(.invalidMessage)
            }
        }
        if reply.inspection?.operations.contains(structureMariaDBRangeInteriorDropOperation) == true {
            guard supportsMariaDBRangeInteriorDrop(sessionId: session), command.structure?.physical?.mariaDBRangeInteriorDrop == true else {
                throw BackendTransportError(.invalidMessage)
            }
        }
        if reply.inspection?.operations.contains(where: { $0 == structureMariaDBListCreateOperation || $0 == structureMariaDBListAppendOperation }) == true {
            guard supportsMariaDBList(sessionId: session), command.structure?.physical?.mariaDBList == true,
                  reply.inspection?.objects.first?.target == command.structure?.physical?.target else {
                throw BackendTransportError(.invalidMessage)
            }
        }
        if reply.inspection?.operations.contains(structureMariaDBKeyCreateOperation) == true {
            guard supportsMariaDBKeyCreate(sessionId: session), command.structure?.physical?.mariaDBKeyCreate == true,
                  reply.inspection?.objects.first?.target == command.structure?.physical?.target else {
                throw BackendTransportError(.invalidMessage)
            }
        }
        if reply.inspection?.operations.contains(structureMariaDBKeyResizeOperation) == true {
            guard supportsMariaDBKeyResize(sessionId: session), command.structure?.physical?.mariaDBKeyResize == true,
                  reply.inspection?.objects.first?.target == command.structure?.physical?.target else {
                throw BackendTransportError(.invalidMessage)
            }
        }
        if reply.inspection?.operations.contains(structureMariaDBHashResizeOperation) == true {
            guard supportsMariaDBHashResize(sessionId: session), command.structure?.physical?.mariaDBHashResize == true else {
                throw BackendTransportError(.invalidMessage)
            }
        }
        if reply.inspection?.operations.contains(structureMariaDBHashCreateOperation) == true {
            guard supportsMariaDBHashCreate(sessionId: session), command.structure?.physical?.mariaDBHashCreate == true else {
                throw BackendTransportError(.invalidMessage)
            }
        }
        if let plan = reply.plan, plan.draft.intent.usesMariaDBFiniteRangeReceipt {
            guard supportsMariaDBFiniteRangeScope(plan.draft.intent, session: session, retained: retained),
                  let lease, lease.operations.contains(plan.draft.intent.kind), let source = lease.source,
                  let planned = plan.objects.first else { throw BackendTransportError(.invalidMessage) }
            // Exact SQL, effect and plan shape were verified by PhysicalTransportAdmission.
            let kind = plan.draft.intent.kind
            let sameSource = switch kind {
            case structureMariaDBFiniteRangeCreateOperation, structureMariaDBHashCreateOperation, structureMariaDBListCreateOperation, structureMariaDBKeyCreateOperation:
                planned.matchesMariaDBPartitionCreateInspection(source, kind: kind)
            case structureMariaDBListAppendOperation, structureMariaDBKeyResizeOperation:
                planned == source
            default:
                planned.matchesMariaDBFiniteRangeRemoveSource(source)
            }
            guard sameSource else { throw BackendTransportError(.invalidMessage) }
            if retained && lease.plan != plan { throw BackendTransportError(.invalidMessage) }
            return
        }
        let scopedDraft = reply.draft?.intent.usesMariaDBFiniteRangeReceipt == true
        switch command.type {
        case "structure.physical.apply", "structure.physical.status", "structure.physical.reconcile":
            let binding = command.structure?.physical?.apply ??
                pending.values.first(where: { $0.command.sessionId == session && $0.command.type == "structure.physical.apply" })?.command.structure?.physical?.apply
            let receipt = lease?.receipt ?? lease?.invocation(binding)
            if let receipt {
                guard supportsMariaDBFiniteRangeScope(receipt.plan.draft.intent, session: session, retained: retained),
                      receipt.accepts(reply, explicitObservation: command.type == "structure.physical.reconcile") else {
                    throw BackendTransportError(.invalidMessage)
                }
            } else if scopedDraft || sessionEngines[session] == .mariadb &&
                reply.outcome?.observed?.contains(where: { ["list", "key"].contains($0.partitionMethod ?? "") }) == true {
                throw BackendTransportError(.invalidMessage)
            }
        default:
            if scopedDraft { throw BackendTransportError(.invalidMessage) }
        }
    }

    @inline(never)
    private func retainMariaDBFiniteRangeReceipt(_ command: BackendCommand, reply: BackendMessage) {
        guard command.type.hasPrefix("structure.physical."), let session = command.sessionId else { return }
        var lease = mariaDBFiniteRangeLeases[session] ?? .init()
        let result = reply.structure?.physical
        switch command.type {
        case "structure.physical.inspect":
            let scoped = Set([structureMariaDBFiniteRangeCreateOperation, structureMariaDBFiniteRangeRemoveOperation,
                              structureMariaDBRangeTruncateOperation, structureMariaDBRangeExchangeOperation,
                              structureMariaDBRangeInteriorDropOperation, structureMariaDBHashResizeOperation, structureMariaDBHashCreateOperation,
                              structureMariaDBListCreateOperation, structureMariaDBListAppendOperation,
                              structureMariaDBKeyCreateOperation, structureMariaDBKeyResizeOperation])
            lease.operations = scoped.intersection(result?.inspection?.operations ?? [])
            lease.source = lease.operations.isEmpty ? nil : result?.inspection?.objects.first
        case "structure.physical.preview":
            // The complete plan was checked by validateMariaDBFiniteRangeReply.
            if let plan = result?.plan, plan.draft.intent.usesMariaDBFiniteRangeReceipt {
                lease.plan = plan
            } else {
                lease.plan = nil
            }
            if result?.plan != nil { lease.receipt = nil }
        case "structure.physical.apply":
            let binding = command.structure?.physical?.apply
            if var receipt = lease.receipt ?? lease.invocation(binding),
               let binding, receipt.binding == binding {
                if let outcome = result?.outcome {
                    receipt.acknowledged = outcome
                    lease.receipt = receipt
                    lease.plan = nil
                } else if reply.outcomeUnknown == true || reply.sqlNotExecuted != true {
                    lease.receipt = receipt
                    lease.plan = nil
                }
            } else if result?.outcome != nil {
                lease.receipt = nil
            }
        case "structure.physical.status", "structure.physical.reconcile":
            let active = pending.values.first { $0.command.sessionId == session && $0.command.type == "structure.physical.apply" }
            if var receipt = lease.receipt ?? lease.invocation(active?.command.structure?.physical?.apply),
               let outcome = result?.outcome {
                receipt.acknowledged = outcome
                lease.receipt = receipt
            }
        case "structure.physical.close":
            if result != nil { lease = .init() }
        default: break
        }
        mariaDBFiniteRangeLeases[session] = lease
    }

    @inline(never)
    private func mariaDBStoredAppendPreview(_ command: BackendCommand) -> (StructureDraft, StructureBaseline)? {
        guard command.type == "structure.preview", let session = command.sessionId, supportsMariaDBStoredAppend(sessionId: session),
              let draft = command.structure?.draft, draft.mariaDBStoredAppend,
              let baseline = mariaDBStructureBaselines[session], draft.mariaDBStoredAppendColumn(in: baseline) != nil,
              command.structure?.baselineId?.utf8.elementsEqual(baseline.id.utf8) == true else { return nil }
        return (draft, baseline)
    }

    private func validateMigrationStructureReply(_ reply: BackendMessage, command: BackendCommand, started: Bool) throws {
        let isolatedInspection = command.structure?.migration?.duckDBInspection != nil &&
            command.sessionId.flatMap { duckDBStructureCreateOwners[$0] } != nil
        let migrationAdmitted = isolatedInspection || supportsMigrations(sessionId: command.sessionId, retainedStatus: ["structure.migration.status", "structure.migration.close"].contains(command.type))
        guard started, migrationAdmitted,
              reply.structure?.valid(for: reply.type) == true, reply.type == command.terminalType else { throw BackendTransportError(.invalidMessage) }
        if let migration = reply.structure?.migration,
           migration.plan?.isDuckDBAtomicMigration == true || migration.outcome?.isDuckDBAtomicMigration == true {
            guard let session = command.sessionId, duckDBAtomicCreateMigrationOwners[session] != nil else {
                throw BackendTransportError(.invalidMessage)
            }
        }
        if let migration = reply.structure?.migration,
           ((migration.plan?.baselines ?? []) + (migration.observed ?? [])).contains(where: { $0.hasMariaDBVirtualExpressionEvidence || $0.hasMariaDBAutoIncrementRemovalEvidence || $0.hasMariaDBAutoIncrementEnableEvidence || $0.hasMariaDBCollationEvidence || $0.mariaDBNumericRebuildAvailable != nil || $0.mariaDBMixedRebuildAvailable != nil || $0.hasMariaDBIntegerNarrowingEvidence || $0.hasMariaDBCharsetEvidence || $0.hasMariaDBVarcharWidenEvidence || $0.hasMariaDBVarcharNarrowingEvidence || $0.hasMariaDBDecimalNarrowingEvidence || $0.mariaDBTimestampHistory != nil }) {
            throw BackendTransportError(.invalidMessage)
        }
        if let plan = reply.structure?.migration?.plan, plan.engine == "mariadb",
           plan.steps.contains(where: { $0.draft.mariaDBSupportingMigrationIndex != nil }),
           !supportsMariaDBSupportingIndexMigration(sessionId: command.sessionId, retainedStatus: command.type == "structure.migration.status") {
            throw BackendTransportError(.invalidMessage)
        }
        if let plan = reply.structure?.migration?.plan, plan.draft.wantsMariaDBMigrationCreate,
           plan.engine == "mariadb" || command.sessionId.flatMap({ sessionEngines[$0] }) == .mariadb {
            guard plan.mariaDBMigrationCreateTarget != nil, supportsMariaDBMigrationCreate(sessionId: command.sessionId) else {
                throw BackendTransportError(.invalidMessage)
            }
        }
        if let plan = reply.structure?.migration?.plan, plan.draft.wantsMariaDBOrdinaryMigration,
           plan.engine == "mariadb" || command.sessionId.flatMap({ sessionEngines[$0] }) == .mariadb {
            guard plan.engine == "mariadb", supportsMariaDBOrdinaryMigration(sessionId: command.sessionId),
                  plan.steps.contains(where: \.matchesMariaDBOrdinaryMigration) else { throw BackendTransportError(.invalidMessage) }
        }
        try MigrationTransportAdmission.validate(reply.structure?.migration, command: command)
    }

    private func validateTableStructureReply(_ reply: BackendMessage, command: BackendCommand, scopedPreview: Bool) throws -> StructureReceiptAdmission {
        let storageAppend = try validateMariaDBNativeStorageAppendReply(reply, command: command)
        let mariaDBDropTableRequest = mariaDBDropTablePreview(command)
        let mariaDBDropTableInvocation = mariaDBDropTableApply(command.structure?.apply, sessionId: command.sessionId)
        let mariaDBDropTableReceipt = command.type == "structure.status" && supportsMariaDBDropTable(sessionId: command.sessionId, retainedStatus: true)
            ? command.sessionId.flatMap { mariaDBDropTableExecutions[$0] } : mariaDBDropTableInvocation
        let autoIncrementRemovalRequest = mariaDBAutoIncrementRemovalPreview(command)
        let autoIncrementRemovalInvocation = mariaDBAutoIncrementRemovalApply(command.structure?.apply, sessionId: command.sessionId)
        let autoIncrementRemovalReceipt = command.type == "structure.status" && supportsMariaDBAutoIncrementRemoval(sessionId: command.sessionId, retainedStatus: true)
            ? command.sessionId.flatMap { mariaDBAutoIncrementRemovalExecutions[$0] } : autoIncrementRemovalInvocation
        let duckDBScope = command.sessionId.flatMap { duckDBStructureCreateOwners[$0]?.scope }
        let tableActionOwner = duckDBScope == .tableActions
        let checkedReconstruction = duckDBScope == .reconstruction && command.type == "structure.preview" &&
            command.structure?.duckDBReconstructionChecks == true && reply.structure?.plan?.validationChecks.isEmpty == false
        let destructiveStructureAdmitted = supportsDestructiveStructure(sessionId: command.sessionId, retainedStatus: command.type == "structure.status")
        let mariaDBSignednessAdmitted = supportsMariaDBSignedness(sessionId: command.sessionId, retainedStatus: command.type == "structure.status")
        let mariaDBSignednessRequest = mariaDBSignednessPreview(command)
        let mariaDBVirtualExpressionRequest = mariaDBVirtualExpressionPreview(command)
        let mariaDBCollationRequest = mariaDBCollationPreview(command)
        let mariaDBNumericReorderRequest = mariaDBNumericReorderPreview(command)
        let mariaDBSignednessPlan = command.sessionId.flatMap { mariaDBSignednessPlans[$0] }
        let indexAuthoringAdmitted = supportsIndexAuthoring(sessionId: command.sessionId, retainedStatus: command.type == "structure.status")
        let mariaDBExplicitCreateAdmitted = command.sessionId.map { supportsMariaDBExplicitCreate(sessionId: $0, retainedStatus: command.type == "structure.status") } == true
        let reconstructionRequired = requiresReconstruction(command)
        let reconstructionAdmitted = supportsReconstruction(command)
        guard !reconstructionRequired || reconstructionAdmitted else { throw BackendTransportError(.invalidMessage) }
        if reply.structure?.baseline?.duckDBReconstructionTableIdentity != nil || reply.structure?.outcome?.observed?.duckDBReconstructionTableIdentity != nil {
            guard tableActionOwner || command.sessionId.flatMap({ duckDBStructureCreateOwners[$0]?.scope }) == .reconstruction else {
                throw BackendTransportError(.invalidMessage)
            }
        }
        if let baseline = reply.structure?.baseline, baseline.hasMariaDBVirtualExpressionEvidence {
            guard command.type == "structure.load", command.structure?.observeMariaDBVirtualExpression == true,
                  supportsMariaDBVirtualExpression(sessionId: command.sessionId),
                  baseline.mariaDBVirtualExpressionColumn != nil else { throw BackendTransportError(.invalidMessage) }
        }
        if let baseline = reply.structure?.baseline, baseline.hasMariaDBCollationEvidence {
            guard command.type == "structure.load", command.structure?.observeMariaDBCollation == true,
                  supportsMariaDBCollation(sessionId: command.sessionId),
                  !baseline.mariaDBCollationColumns.isEmpty else { throw BackendTransportError(.invalidMessage) }
        }
        guard reply.structure?.outcome?.observed?.hasMariaDBVirtualExpressionEvidence != true,
              reply.structure?.outcome?.observed?.hasMariaDBCollationEvidence != true else {
            throw BackendTransportError(.invalidMessage)
        }
        let ownerCapabilities = command.sessionId.flatMap { session -> Set<String>? in
            if command.type == "structure.status" { return retainedStructureCapabilities[session] }
            return reply.connected == false ? nil : sessionCapabilities[session]
        } ?? []
        let explicitCreateObservation: StructureBaseline? = {
            if let storage = command.structure?.mariaDBCreateEngine, mariaDBExplicitCreateAdmitted,
               let target = command.structure?.target, let baseline = reply.structure?.baseline {
                let created = StructureTarget(schema: target.schema, table: target.table, create: false)
                return baseline.observesMariaDBExplicitCreate(engine: storage, target: created) ? baseline : nil
            }
            guard mariaDBExplicitCreateAdmitted, ["structure.apply", "structure.status"].contains(command.type),
                  let outcome = reply.structure?.outcome, let baseline = outcome.observed,
                  let receipt = command.sessionId.flatMap({ mariaDBExplicitCreates[$0] }),
                  receipt.plan == outcome.planId else { return nil }
            var target = receipt.target
            target.create = false
            return baseline.observesMariaDBExplicitCreate(engine: receipt.engine, target: target) ? baseline : nil
        }()
        for baseline in [reply.structure?.baseline, reply.structure?.outcome?.observed].compactMap({ $0 }) where baseline.advanced != nil {
            if baseline.engine == "mariadb" {
                guard baseline == storageAppend.observed || baseline == explicitCreateObservation || baseline.mariaDBTimestampHistory == true || (mariaDBRangeAppendSupported &&
                    ownerCapabilities.contains(structureMariaDBRangeAppendCapability) && baseline.admitsMariaDBRangeAppend) else {
                    throw BackendTransportError(.invalidMessage)
                }
            } else {
                guard advancedKindsSupported, ownerCapabilities.contains("tableStructureAdvancedKindsV1") else { throw BackendTransportError(.invalidMessage) }
            }
        }
        if reply.type == "structure.preview.result", let session = command.sessionId, let baseline = mariaDBStructureBaselines[session],
           baseline.admitsMariaDBRangeAppend, let draft = command.structure?.draft {
            guard reply.structure?.plan?.matchesMariaDBRangeAppend(draft, baseline: baseline) == true else { throw BackendTransportError(.invalidMessage) }
        }
        for baseline in [reply.structure?.baseline, reply.structure?.outcome?.observed].compactMap({ $0 }) where baseline.duckDBViews != nil {
            guard duckDBReconstructionViewsSupported, duckDBScope == .reconstruction else {
                throw BackendTransportError(.invalidMessage)
            }
        }
        if !duckDBReconstructionMetadataSupported {
            for baseline in [reply.structure?.baseline, reply.structure?.outcome?.observed].compactMap({ $0 }) {
                if baseline.duckDBReconstructionTableIdentity != nil, DuckDBReconstructionAdmission.needsMetadata(baseline) {
                    throw BackendTransportError(.invalidMessage)
                }
            }
        }
        if reply.structure?.baseline?.requiresIndexAuthoring == true || reply.structure?.outcome?.observed?.requiresIndexAuthoring == true {
            let scope = command.sessionId.flatMap { duckDBStructureCreateOwners[$0]?.scope }
            let computedART = duckDBARTExpressionSupported && (scope == .artIndex || scope == .artIndexDrop || scope == .reconstruction || tableActionOwner)
            guard indexAuthoringAdmitted || computedART else { throw BackendTransportError(.invalidMessage) }
        }
        if let outcome = reply.structure?.outcome, let invocation = mariaDBDropTableReceipt {
            guard outcome.matchesMariaDBDropTable(invocation) else { throw BackendTransportError(.invalidMessage) }
        } else if reply.structure?.outcome?.droppedTarget == true, !destructiveStructureAdmitted, !tableActionOwner {
            throw BackendTransportError(.invalidMessage)
        }
        if let baseline = reply.structure?.baseline, baseline.hasMariaDBAutoIncrementRemovalEvidence {
            guard command.type == "structure.load", command.structure?.observeMariaDBAutoIncrementRemoval == true,
                  supportsMariaDBAutoIncrementRemoval(sessionId: command.sessionId), baseline.mariaDBAutoIncrementRemovalColumn != nil else {
                throw BackendTransportError(.invalidMessage)
            }
        }
        if reply.structure?.outcome?.observed?.hasMariaDBAutoIncrementRemovalEvidence == true {
            throw BackendTransportError(.invalidMessage)
        }
        if let receipt = autoIncrementRemovalReceipt {
            guard reply.structure?.outcome?.matchesMariaDBAutoIncrementRemoval(receipt.invocation, target: receipt.target) == true else {
                throw BackendTransportError(.invalidMessage)
            }
        }
        if !destructiveStructureAdmitted {
            for baseline in [reply.structure?.baseline, reply.structure?.outcome?.observed].compactMap({ $0 }) where baseline.requiresDestructiveAuthoring {
                guard mariaDBSignednessAdmitted, command.structure?.observeMariaDBSignedness == true,
                      baseline.admitsMariaDBSignedness else { throw BackendTransportError(.invalidMessage) }
            }
            if let report = reply.structure?.validation, !isMariaDBColumnConversionCheck(report.checks.first?.id ?? ""),
               duckDBScope != .reconstruction {
                guard mariaDBSignednessAdmitted, let plan = mariaDBSignednessPlan,
                      report.planId.utf8.elementsEqual(plan.id.utf8), report.digest == plan.digest,
                      report.checks.map(\.id) == plan.validationChecks.map(\.id) else { throw BackendTransportError(.invalidMessage) }
            }
        }
        if command.structure?.draft?.mariaDBStoredAppend == true {
            guard let (draft, baseline) = mariaDBStoredAppendPreview(command),
                  reply.structure?.plan?.matchesMariaDBStoredAppend(draft, baseline: baseline) == true else {
                throw BackendTransportError(.invalidMessage)
            }
        } else if let (draft, baseline) = autoIncrementRemovalRequest {
            guard reply.structure?.plan?.matchesMariaDBAutoIncrementRemoval(draft, baseline: baseline) == true else { throw BackendTransportError(.invalidMessage) }
        } else if let (draft, baseline) = mariaDBDropTableRequest {
            guard reply.structure?.plan?.matchesMariaDBDropTable(draft, baseline: baseline) == true else { throw BackendTransportError(.invalidMessage) }
        } else if let (draft, baseline) = mariaDBCollationRequest {
            guard reply.structure?.plan?.matchesMariaDBCollation(draft, baseline: baseline) == true else { throw BackendTransportError(.invalidMessage) }
        } else if let (draft, baseline) = mariaDBVirtualExpressionRequest {
            guard reply.structure?.plan?.matchesMariaDBVirtualExpression(draft, baseline: baseline) == true else { throw BackendTransportError(.invalidMessage) }
        } else if let (draft, baseline) = mariaDBNumericReorderRequest {
            guard reply.structure?.plan?.matchesMariaDBNumericReorder(draft, baseline: baseline) == true else { throw BackendTransportError(.invalidMessage) }
        } else if let (draft, baseline) = mariaDBSignednessRequest {
            guard reply.structure?.plan?.matchesMariaDBSignedness(draft, baseline: baseline) == true else { throw BackendTransportError(.invalidMessage) }
        } else if let draft = command.structure?.draft, draft.mariaDBCreateEngine != nil {
            guard mariaDBExplicitCreateAdmitted, let baseline = command.sessionId.flatMap({ mariaDBStructureBaselines[$0] }),
                  reply.structure?.plan?.matchesMariaDBExplicitCreate(draft, target: baseline.target) == true else { throw BackendTransportError(.invalidMessage) }
        } else if admitsMariaDBColumnDrop(command), let draft = command.structure?.draft {
            guard reply.structure?.plan?.matchesMariaDBColumnDrop(draft) == true else { throw BackendTransportError(.invalidMessage) }
        } else if command.type == "structure.preview", let draft = command.structure?.draft, draft.hasMariaDBRequiredBackfillShape,
           supportsMariaDBBackfill(sessionId: command.sessionId) {
            guard let baseline = command.sessionId.flatMap({ mariaDBStructureBaselines[$0] }),
                  reply.structure?.plan?.isMariaDBRequiredBackfillPlan(for: draft, target: baseline.target) == true else { throw BackendTransportError(.invalidMessage) }
        } else if reply.structure?.plan?.requiresDestructiveAuthoring == true, storageAppend.previewEngine == nil, !scopedPreview, !tableActionOwner {
            // The scoped owner independently verifies the draft, exact SQL and every check.
            guard destructiveStructureAdmitted || checkedReconstruction else { throw BackendTransportError(.invalidMessage) }
        }
        if let validation = command.structure?.validation {
            guard let report = reply.structure?.validation, report.planId.utf8.elementsEqual(validation.planId.utf8), report.digest == validation.digest, report.executionId.utf8.elementsEqual(validation.executionId.utf8) else { throw BackendTransportError(.invalidMessage) }
        }
        if command.structure?.mariaDBCreateEngine != nil && reply.structure?.baseline?.target.create != true && explicitCreateObservation == nil {
            throw BackendTransportError(.invalidMessage)
        }
        if let target = command.structure?.target {
            guard let observed = reply.structure?.baseline?.target else { throw BackendTransportError(.invalidMessage) }
            if target.reconcile == true {
                guard target.create, StructureTarget.sameIdentifier(observed.schema, target.schema), StructureTarget.sameIdentifier(observed.table, target.table), observed.reconcile != true else { throw BackendTransportError(.invalidMessage) }
            } else if observed != target { throw BackendTransportError(.invalidMessage) }
        }
        if let baselineID = command.structure?.baselineId, reply.structure?.plan?.baselineId != baselineID { throw BackendTransportError(.invalidMessage) }
        if let apply = command.structure?.apply, reply.structure?.outcome?.executionId != apply.executionId || reply.structure?.outcome?.planId != apply.planId { throw BackendTransportError(.invalidMessage) }
        return .init(signednessPreview: mariaDBSignednessRequest != nil, dropTablePreview: mariaDBDropTableRequest != nil,
                     dropTableInvocation: mariaDBDropTableInvocation, autoIncrementRemovalPreview: autoIncrementRemovalRequest != nil,
                     autoIncrementRemovalInvocation: autoIncrementRemovalInvocation, storageAppendPreviewEngine: storageAppend.previewEngine,
                     storageAppendInvocation: storageAppend.invocation)
    }

    @inline(never)
    private func validateMariaDBNativeStorageAppendReply(_ reply: BackendMessage, command: BackendCommand) throws
        -> (observed: StructureBaseline?, previewEngine: String?, invocation: MariaDBNativeStorageAppendReceipt?) {
        if command.structure?.observeMariaDBNativeStorageAppend == true, supportsMariaDBNativeStorageAppend(sessionId: command.sessionId),
           let observed = reply.structure?.baseline, observed.mariaDBNativeStorageAppendEngine != nil {
            return (observed, nil, nil)
        }
        if let baseline = mariaDBNativeStorageAppendPreview(command), let draft = command.structure?.draft {
            guard reply.structure?.plan?.matchesMariaDBNativeStorageAppend(draft, baseline: baseline) == true else { throw BackendTransportError(.invalidMessage) }
            return (nil, baseline.mariaDBNativeStorageAppendEngine, nil)
        }
        let invocation = mariaDBNativeStorageAppendApply(command.structure?.apply, sessionId: command.sessionId)
        let receipt = command.type == "structure.status" && supportsMariaDBNativeStorageAppend(sessionId: command.sessionId, retainedStatus: true)
            ? command.sessionId.flatMap { mariaDBNativeStorageAppendExecutions[$0] } : invocation
        guard let receipt else { return (nil, nil, invocation) }
        guard let outcome = reply.structure?.outcome, receipt.matches(outcome) else { throw BackendTransportError(.invalidMessage) }
        return (outcome.observed, nil, invocation)
    }

    private func admitDuckDBDataReview(_ command: BackendCommand) throws {
        guard duckDBDataSyncSupported, let request = command.dataComparison, let job = request.jobId,
              let scope = duckDBDataComparisonJobs[job], scope.sync, scope.extended, !scope.consumed,
              scope.keyCount != nil, request.modelDigest == scope.modelDigest, !Task.isCancelled,
              !pending.values.contains(where: {
                  $0.command.dataComparison?.jobId == job && $0.command.type.hasPrefix("data.duckdb")
              }) else { throw BackendRequestError.invalidCommand }
        if command.type == "data.duckdbApply" {
            guard scope.reviewDigest == request.reviewDigest, scope.changeCount != nil else { throw BackendRequestError.invalidCommand }
            duckDBDataComparisonJobs[job]?.consumed = true
        } else {
            duckDBDataComparisonJobs[job]?.reviewDigest = nil
            duckDBDataComparisonJobs[job]?.changeCount = nil
        }
    }

    private func validateDataComparison(_ reply: BackendMessage, command: BackendCommand) throws {
        guard command.type.hasPrefix("data."), reply.type != "error" else { return }
        guard let request = command.dataComparison, let response = reply.dataComparison,
              request.jobId == nil || request.jobId == response.jobId else { throw BackendTransportError(.invalidMessage) }
        let opened: DuckDBDataComparisonJob? = request.usesDuckDB ?
            .init(scalarKeys: request.duckDBScalarKeys == true, keyCount: request.columns?.filter(\.key).count,
                  extended: request.duckDBExtended == true, sync: request.duckDBSync == true) : nil
        if request.jobId == nil, duckDBDataComparisonJobs[response.jobId] != nil { throw BackendTransportError(.invalidMessage) }
        let scope = opened ?? request.jobId.flatMap { duckDBDataComparisonJobs[$0] }
        if scope != nil || response.duckDBReview != nil || response.descriptors?.source.engine == .duckdb || response.summary?.source.engine == .duckdb {
            guard let scope, duckDBDataComparisonSupported, response.plan == nil,
                  !scope.scalarKeys || duckDBDataComparisonScalarKeysSupported else { throw BackendTransportError(.invalidMessage) }
            if let descriptors = response.descriptors {
                guard scope.keyCount == nil,
                      DuckDBDataComparisonAdmission.descriptor(descriptors.source, scalarKeys: scope.scalarKeys, extended: scope.extended),
                      DuckDBDataComparisonAdmission.descriptor(descriptors.target, scalarKeys: scope.scalarKeys, extended: scope.extended) else {
                    throw BackendTransportError(.invalidMessage)
                }
            }
            if let summary = response.summary {
                guard summary.source.engine == .duckdb, summary.target.engine == .duckdb,
                      summary.keyColumns == scope.keyCount,
                      scope.modelDigest == nil || scope.modelDigest == summary.modelDigest else { throw BackendTransportError(.invalidMessage) }
                if scope.sync, summary.comparison.complete, summary.source.fullOriginals, summary.target.fullOriginals,
                   summary.source.excludedColumns == 0, summary.target.excludedColumns == 0,
                   summary.comparison.ambiguousRows == 0, summary.comparison.uncertainRows == 0,
                   (1...32).contains(summary.comparison.reportRows) {
                    duckDBDataComparisonJobs[response.jobId]?.modelDigest = summary.modelDigest
                }
            }
            if let review = response.duckDBReview {
                guard scope.sync, review.modelDigest == request.modelDigest, review.modelDigest == scope.modelDigest else {
                    throw BackendTransportError(.invalidMessage)
                }
                if command.type == "data.duckdbPreview" {
                    guard !scope.consumed, let edits = review.changes else { throw BackendTransportError(.invalidMessage) }
                    duckDBDataComparisonJobs[response.jobId]?.reviewDigest = review.reviewDigest
                    duckDBDataComparisonJobs[response.jobId]?.changeCount = edits.changes.count
                } else {
                    guard command.type == "data.duckdbApply", scope.consumed, scope.reviewDigest == review.reviewDigest,
                          review.outcome != "applied" || review.appliedCount == scope.changeCount else {
                        throw BackendTransportError(.invalidMessage)
                    }
                }
            }
        }
        if let plan = response.plan {
            guard plan.modelDigest == request.modelDigest else { throw BackendTransportError(.invalidMessage) }
        }
        if response.diff != nil {
            guard response.offset == (request.offset ?? 0), response.cellOffset == (request.cellOffset ?? 0) else { throw BackendTransportError(.invalidMessage) }
        }
        if let page = response.page {
            guard page.offset == (request.offset ?? 0), page.rows.count <= (request.limit ?? 100),
                  page.rows.allSatisfy({ $0.cellOffset == (request.cellOffset ?? 0) }),
                  try JSONEncoder().encode(page).count <= (request.maxBytes ?? 262_144) else { throw BackendTransportError(.invalidMessage) }
        }
        if let value = response.value {
            guard value.valueRef == request.valueRef, value.offset == (request.offset ?? 0),
                  (value.data?.count ?? Int.max) <= (request.maxBytes ?? 65_536) else { throw BackendTransportError(.invalidMessage) }
        }
        if let opened { duckDBDataComparisonJobs[response.jobId] = opened }
        if response.state == .closed { duckDBDataComparisonJobs.removeValue(forKey: response.jobId) }
    }

    private func projectMariaDBDatabaseOptions(_ command: inout BackendCommand) throws {
        let supported = mariaDBDatabaseOptionsSupported && command.schemaComparison?.source?.engine == .mariadb &&
            (command.type == "schema.start" && schemaComparisonSupported || command.type == "schema.bundle.start" && schemaBundleSupported)
        if let requested = command.schemaComparison?.mariaDBDatabaseOptions, !requested || !supported { throw BackendRequestError.invalidCommand }
        if supported { command.schemaComparison?.mariaDBDatabaseOptions = true }
    }

    private func projectDuckDBSchemaObjects(_ command: inout BackendCommand) throws {
        guard let request = command.schemaComparison else { return }
        if request.source?.engine == .duckdb, request.source?.bundle?.allowSQLChanges == true || request.target?.bundle != nil,
           !duckDBSchemaEditedBundleSupported { throw BackendRequestError.invalidCommand }
        let supported = duckDBSchemaObjectsSupported && request.permitsDuckDBObjects(command.type)
        if request.duckDBObjects == false || !supported && (request.duckDBObjects == true ||
            request.source?.bundle?.duckDBObjects == true || request.target?.bundle?.duckDBObjects == true) {
            throw BackendRequestError.invalidCommand
        }
        if supported { command.schemaComparison?.duckDBObjects = true }
    }

    private func validateSchemaComparison(_ reply: BackendMessage, command: BackendCommand) throws {
        guard command.type.hasPrefix("schema."), reply.type != "error" else { return }
        guard let requested = command.schemaComparison, let response = reply.schemaComparison,
              requested.jobId == nil || requested.jobId == response.jobId else { throw BackendTransportError(.invalidMessage) }
        let duckDB = requested.usesDuckDB || duckDBSchemaComparisonJobs.contains(response.jobId)
        if response.importSummary?.source.databaseEngine == .duckdb, !duckDBSchemaBundleSupported {
            throw BackendTransportError(.invalidMessage)
        }
        if let source = response.importSummary?.source, source.databaseEngine == .duckdb, source.allowSQLChanges,
           !duckDBSchemaEditedBundleSupported { throw BackendTransportError(.invalidMessage) }
        if response.importSummary?.source.duckDBObjects == true, !duckDBSchemaObjectsSupported {
            throw BackendTransportError(.invalidMessage)
        }
        if duckDB || response.summary?.engine == "duckdb" || response.bundleSummary?.engine == "duckdb" || response.plan?.engine == "duckdb" {
            let bundle = command.type.hasPrefix("schema.bundle.")
            let extended = requested.duckDBObjects == true || duckDBSchemaObjectJobs.contains(response.jobId)
            guard duckDB, bundle ? duckDBSchemaBundleSupported : duckDBSchemaComparisonSupported,
                  !extended || duckDBSchemaObjectsSupported,
                  response.summary.map({ duckDBSchemaEditedBundleSupported || $0.target.origin == nil && $0.source.origin?.kind != "editedBundle" }) ?? true,
                  response.summary.map({ $0.scope.excludedObjectKinds.contains("views") != extended }) ?? true,
                  response.bundleSummary.map({ ($0.formatVersion == SchemaBundleManifest.duckDBObjectsVersion) == extended }) ?? true,
                  response.summary.map({ $0.engine == "duckdb" }) ?? true,
                  response.bundleSummary.map({ $0.engine == "duckdb" }) ?? true,
                  response.plan.map({ $0.engine == "duckdb" && supportsDuckDBSchemaPlans() &&
                      (extended || $0.steps.allSatisfy { $0.duckDBObject == nil }) &&
                      duckDBSchemaPlanDigests[response.jobId] == $0.modelDigest }) ?? true else {
                throw BackendTransportError(.invalidMessage)
            }
        }
        if response.bundleSummary?.formatVersion == SchemaBundleManifest.mariaDBDatabaseOptionsVersion, !mariaDBDatabaseOptionsSupported {
            throw BackendTransportError(.invalidMessage)
        }
        if let plan = response.plan {
            guard plan.modelDigest == requested.modelDigest else { throw BackendTransportError(.invalidMessage) }
        }
        if response.diff != nil {
            guard response.offset == (requested.offset ?? 0) else { throw BackendTransportError(.invalidMessage) }
        }
        if let page = response.page {
            guard page.collection == requested.collection, page.offset == (requested.offset ?? 0),
                  page.count <= (requested.limit ?? 100), try JSONEncoder().encode(page).count <= (requested.maxBytes ?? 262_144) else { throw BackendTransportError(.invalidMessage) }
        }
        for chunk in [response.value, response.export].compactMap({ $0 }) {
            guard chunk.offset == (requested.offset ?? 0), (chunk.data?.count ?? Int.max) <= (requested.maxBytes ?? 65_536),
                  response.value == nil && command.type != "schema.bundle.export" || chunk.valueRef == requested.valueRef else { throw BackendTransportError(.invalidMessage) }
        }
        if requested.usesDuckDB { duckDBSchemaComparisonJobs.insert(response.jobId) }
        if requested.duckDBObjects == true { duckDBSchemaObjectJobs.insert(response.jobId) }
        if duckDB, let summary = response.summary {
            duckDBSchemaPlanDigests[response.jobId] = summary.admitsDuckDBPlan ? summary.modelDigest : nil
        }
        if response.state == .closed {
            duckDBSchemaComparisonJobs.remove(response.jobId)
            duckDBSchemaObjectJobs.remove(response.jobId)
            duckDBSchemaPlanDigests.removeValue(forKey: response.jobId)
        }
    }

    private func validateComparison(_ reply: BackendMessage, command: BackendCommand) throws {
        guard command.type.hasPrefix("compare."), reply.type != "error" else { return }
        guard let requested = command.comparison, let response = reply.comparison,
              requested.jobId == nil || response.jobId == requested.jobId else { throw BackendTransportError(.invalidMessage) }
        if let page = response.page {
            guard page.offset == (requested.offset ?? 0), page.rows.count <= (requested.limit ?? 100),
                  page.rows.allSatisfy({ $0.cellOffset == (requested.cellOffset ?? 0) }),
                  try JSONEncoder().encode(page).count <= (requested.maxBytes ?? 262_144) else { throw BackendTransportError(.invalidMessage) }
        }
        if let value = response.value {
            guard value.valueRef == requested.valueRef, value.offset == (requested.offset ?? 0),
                  (value.data?.count ?? Int.max) <= (requested.maxBytes ?? 65_536) else { throw BackendTransportError(.invalidMessage) }
        }
    }

    private func appendChunk(_ reply: BackendMessage, request: inout Pending) throws {
        guard let sequence = reply.sequence, sequence == request.streamSequence + 1,
              let index = reply.resultIndex, let rows = reply.rows else { throw BackendTransportError(.invalidMessage) }
        let encoder = JSONEncoder()
        encoder.outputFormatting = [.withoutEscapingSlashes]
        if let columns = reply.columns {
            guard index == request.streamSets.count else { throw BackendTransportError(.invalidMessage) }
            request.streamBytes += try encoder.encode(columns).count + 1_024
            request.streamSets.append(QueryResultSet(columns: columns))
        }
        guard index == request.streamSets.count - 1,
              rows.allSatisfy({ $0.count == request.streamSets[index].columns.count }) else {
            throw BackendTransportError(.invalidMessage)
        }
        let wantsNative = request.command.resultValues == NativeValue.format
        guard wantsNative == (reply.nativeValues != nil),
              NativeValue.validMatrix(reply.nativeValues, rows: rows.count, columns: request.streamSets[index].columns.count) else {
            throw BackendTransportError(.invalidMessage)
        }
        if let native = reply.nativeValues {
            request.streamBytes += try encoder.encode(native).count
            if request.streamSets[index].nativeValues == nil { request.streamSets[index].nativeValues = [] }
            request.streamSets[index].nativeValues?.append(contentsOf: native)
        }
        request.streamRows += rows.count
        for row in rows { request.streamBytes += try encoder.encode(row).count + 1 }
        guard request.streamRows <= 1_000, request.streamBytes <= 8 * 1_024 * 1_024 else {
            throw BackendTransportError(.invalidMessage)
        }
        request.streamSets[index].rows.append(contentsOf: rows)
        request.streamSequence = sequence
    }

    private func acknowledgeChunk(_ reply: BackendMessage) throws {
        guard let writer else { throw BackendTransportError(.notReady) }
        let command = BackendCommand(type: "stream.ack", requestId: UUID().uuidString,
            sessionId: reply.sessionId, queryId: reply.queryId, sequence: reply.sequence)
        var frame = try JSONEncoder().encode(command)
        frame.append(0x0A)
        writer.write(frame) { [weak self] success in
            if !success { Task { await self?.fail(BackendTransportError(.writeFailed)) } }
        }
    }

    @inline(never)
    private func hydrate(_ reply: BackendMessage, request: Pending) throws -> BackendMessage {
        guard reply.streamed == true else {
            guard request.streamSequence == 0 else { throw BackendTransportError(.invalidMessage) }
            if reply.type == "query.result" {
                let wantsNative = request.command.resultValues == NativeValue.format
                guard wantsNative == (reply.nativeValues != nil),
                      reply.resultSets?.allSatisfy({ ($0.nativeValues != nil) == wantsNative }) ?? true else { throw BackendTransportError(.invalidMessage) }
            }
            try validateAggregate(reply)
            return reply
        }
        guard var sets = reply.resultSets, sets.count <= request.streamSets.count,
              reply.type == "error" || sets.count == request.streamSets.count else {
            throw BackendTransportError(.invalidMessage)
        }
        for index in sets.indices {
            guard sets[index].columns == request.streamSets[index].columns,
                  sets[index].displayedRowCount == request.streamSets[index].rows.count else {
                throw BackendTransportError(.invalidMessage)
            }
            sets[index].rows = request.streamSets[index].rows
            guard sets[index].nativeValues == nil else { throw BackendTransportError(.invalidMessage) }
            sets[index].nativeValues = request.streamSets[index].nativeValues
            // Terminal notices can be added after the last streaming summary,
            // including an explanation that SQL source exceeded a size limit.
            // Retain them when presenting any selected result set.
            sets[index].displayNotice = Self.mergingNotice(sets[index].displayNotice, reply.displayNotice)
        }
        var result = reply
        result.streamed = nil
        result.resultSets = sets
        if result.type == "query.result" {
            if let first = sets.first(where: { !$0.columns.isEmpty }) ?? sets.first {
                result.columns = first.columns; result.rows = first.rows
                result.commandTag = first.commandTag; result.rowCount = first.rowCount
                result.displayedRowCount = first.displayedRowCount
                result.truncated = first.truncated; result.displayNotice = first.displayNotice
                result.affectedRowCountKnown = first.affectedRowCountKnown; result.nextCursor = first.nextCursor
                result.sqliteValues = first.sqliteValues
                result.nativeValues = first.nativeValues
                result.storageTokens = first.storageTokens
                result.source = first.source
            } else {
                result.columns = []; result.rows = []; result.displayedRowCount = 0
                result.sqliteValues = nil
                result.nativeValues = nil
                result.storageTokens = nil
                result.source = nil
            }
        }
        try result.validate()
        try validateAggregate(result)
        return result
    }

    private static func mergingNotice(_ local: String?, _ terminal: String?) -> String? {
        guard let terminal, !terminal.isEmpty else { return local }
        guard let local, !local.isEmpty else { return terminal }
        if local.contains(terminal) { return local }
        if terminal.contains(local) { return terminal }
        return local + "\n" + terminal
    }

    private func validateAggregate(_ reply: BackendMessage) throws {
        let sets: [QueryResultSet]
        if let results = reply.resultSets { sets = results }
        else if reply.type == "query.result" {
            sets = [QueryResultSet(columns: reply.columns ?? [], rows: reply.rows ?? [],
                commandTag: reply.commandTag ?? "", rowCount: reply.rowCount ?? 0,
                displayedRowCount: reply.displayedRowCount ?? 0, truncated: reply.truncated ?? false,
                displayNotice: reply.displayNotice, sqliteValues: reply.sqliteValues, nativeValues: reply.nativeValues, storageTokens: reply.storageTokens, source: reply.source)]
        } else { return }
        let encoder = JSONEncoder()
        encoder.outputFormatting = [.withoutEscapingSlashes]
        guard sets.count <= 1_024, sets.reduce(0, { $0 + $1.rows.count }) <= 1_000,
              try encoder.encode(sets).count <= 8 * 1_024 * 1_024 else {
            throw BackendTransportError(.invalidMessage)
        }
    }

    private func handshakeExpired() {
        if !ready && !shuttingDown { fail(BackendTransportError(.handshakeTimeout)) }
    }

    private func outputEnded() {
        duckDBStructureCreateOwners.removeAll()
        duckDBAtomicCreateMigrationOwners.removeAll()
        retainedStructureCapabilities.removeAll()
        mariaDBPhysicalOwners.removeAll()
        mariaDBStorageSources.removeAll()
        mariaDBStoragePlans.removeAll()
        mariaDBStorageExecutions.removeAll()
        mariaDBFiniteRangeLeases.removeAll()
        reconstructionSessions.removeAll()
        mariaDBStructureBaselines.removeAll()
        mariaDBSignednessPlans.removeAll()
        mariaDBDropTablePlans.removeAll()
        mariaDBDropTableExecutions.removeAll()
        mariaDBAutoIncrementRemovalPlans.removeAll()
        mariaDBAutoIncrementRemovalExecutions.removeAll()
        mariaDBAutoIncrementEnablePlans.removeAll()
        mariaDBAutoIncrementEnableExecutions.removeAll()
        mariaDBNativeStorageAppendOwners.removeAll()
        mariaDBNativeStorageAppendPlans.removeAll()
        mariaDBNativeStorageAppendExecutions.removeAll()
        mariaDBNumericRebuildPlans.removeAll()
        mariaDBNumericRebuildExecutions.removeAll()
        mariaDBMixedRebuildPlans.removeAll()
        mariaDBMixedRebuildExecutions.removeAll()
        mariaDBColumnConversionPlans.removeAll()
        mariaDBColumnConversionExecutions.removeAll()
        mariaDBColumnConversionValidations.removeAll()
        mariaDBExplicitCreates.removeAll()
        mariaDBTimestampHistoryPlans.removeAll()
        mariaDBTimestampHistoryExecutions.removeAll()
        mariaDBTimestampHistoryAppendPlans.removeAll()
        mariaDBTimestampHistoryAppendExecutions.removeAll()
        sessionEngines.removeAll()
        sessionDuckDBExplainSupport.removeAll()
        sessionExplainDMLSupport.removeAll()
        explainDMLGrants.removeAll()
        if shuttingDown {
            failPending(BackendTransportError(.unexpectedEOF))
        } else if let process, !process.isRunning {
            fail(BackendTransportError(.processExited(process.terminationStatus)))
        } else {
            fail(BackendTransportError(.unexpectedEOF))
        }
    }

    private func failPending(_ error: BackendTransportError) {
        let requests = pending.values
        pending.removeAll()
        for request in requests {
            var contextualError = error
            contextualError.outcomeUnknown = [DuckDBCheckpoint.apply, "execute", "command.execute", "explain.run", "catalog", "changes.apply", "structure.apply", "structure.migration.apply", "structure.physical.apply", "import.apply", "transfer.apply", "dbtools.start", "duckdb.create"].contains(request.command.type) || DuckDBBackupKind(rawValue: request.command.type) != nil ||
                request.command.type == DuckDBLogicalRestoreProtocol.apply
            request.continuation.resume(throwing: contextualError)
        }
    }

    private func fail(_ error: BackendTransportError) {
        guard failure == nil else { return }
        failure = error
        ready = false
        duckDBStructureCreateOwners.removeAll()
        duckDBAtomicCreateMigrationOwners.removeAll()
        retainedStructureCapabilities.removeAll()
        mariaDBPhysicalOwners.removeAll()
        mariaDBStorageSources.removeAll()
        mariaDBStoragePlans.removeAll()
        mariaDBStorageExecutions.removeAll()
        mariaDBFiniteRangeLeases.removeAll()
        reconstructionSessions.removeAll()
        mariaDBStructureBaselines.removeAll()
        mariaDBSignednessPlans.removeAll()
        mariaDBDropTablePlans.removeAll()
        mariaDBDropTableExecutions.removeAll()
        mariaDBAutoIncrementRemovalPlans.removeAll()
        mariaDBAutoIncrementRemovalExecutions.removeAll()
        mariaDBAutoIncrementEnablePlans.removeAll()
        mariaDBAutoIncrementEnableExecutions.removeAll()
        mariaDBNativeStorageAppendOwners.removeAll()
        mariaDBNativeStorageAppendPlans.removeAll()
        mariaDBNativeStorageAppendExecutions.removeAll()
        mariaDBNumericRebuildPlans.removeAll()
        mariaDBNumericRebuildExecutions.removeAll()
        mariaDBMixedRebuildPlans.removeAll()
        mariaDBMixedRebuildExecutions.removeAll()
        mariaDBColumnConversionPlans.removeAll()
        mariaDBColumnConversionExecutions.removeAll()
        mariaDBColumnConversionValidations.removeAll()
        mariaDBExplicitCreates.removeAll()
        mariaDBTimestampHistoryPlans.removeAll()
        mariaDBTimestampHistoryExecutions.removeAll()
        mariaDBTimestampHistoryAppendPlans.removeAll()
        mariaDBTimestampHistoryAppendExecutions.removeAll()
        sessionEngines.removeAll()
        sessionDuckDBExplainSupport.removeAll()
        sessionExplainDMLSupport.removeAll()
        explainDMLGrants.removeAll()
        failPending(error)
        for waiter in failureWaiters { waiter.resume(returning: error) }
        failureWaiters.removeAll()
        writer?.close()
        // A helper that has lost its protocol output is unusable. Reap it even
        // if it remains alive, so the application never keeps an orphan session.
        forceExitIfNeeded()
    }

    private func forceExitIfNeeded() {
        guard exit == nil, let process, process.isRunning else { return }
        wasForced = true
        kill(process.processIdentifier, SIGKILL)
    }

    private func didExit(status: Int32) async {
        guard exit == nil else { return }
        let result = Exit(status: status)
        exit = result
        for waiter in exitWaiters { waiter.resume(returning: result) }
        exitWaiters.removeAll()
        // The final reply can be in the pipe when Process reports termination.
        await outputReader?.value
        if !shuttingDown { fail(BackendTransportError(.processExited(status))) }
    }

    private nonisolated static func readChunk(_ handle: FileHandle) throws -> Data? {
        while true {
            var buffer = Data(count: 65_536)
            let count = buffer.withUnsafeMutableBytes {
                Darwin.read(handle.fileDescriptor, $0.baseAddress, $0.count)
            }
            if count == 0 { return nil }
            if count < 0 {
                if errno == EINTR { continue }
                throw BackendTransportError(.unexpectedEOF)
            }
            buffer.count = count
            return buffer
        }
    }

    /// A single decoded frame may be in flight from the blocking reader. Never
    /// call this on the client actor or Swift's cooperative executor.
    private nonisolated static func deliver(_ consume: @escaping @Sendable () async -> Void) {
        let consumed = DispatchSemaphore(value: 0)
        Task {
            await consume()
            consumed.signal()
        }
        consumed.wait()
    }
}
