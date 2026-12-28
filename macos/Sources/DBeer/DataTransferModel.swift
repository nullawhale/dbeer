import Combine
import Foundation

enum DataTransferError: LocalizedError {
    case contextChanged, noRows, mapping
    var errorDescription: String? {
        switch self {
        case .contextChanged: "The connection changed. Review the transfer again."
        case .noRows: "Choose a valid nonempty input file."
        case .mapping: "Review valid source and destination column mappings."
        }
    }
}

protocol DataTransferBackend: Sendable {
    func begin(_ operation: String, _ request: DataTransferRequest) async throws -> DataTransferReply
    func request(_ operation: String, _ request: DataTransferRequest) async throws -> DataTransferReply
    func supportsDuckDBBooleanTarget() async -> Bool
    func supportsDuckDBScalars() async -> Bool
    func shutdown() async
}

extension DataTransferBackend {
    func supportsDuckDBBooleanTarget() async -> Bool { false }
    func supportsDuckDBScalars() async -> Bool { false }
}

actor DataTransferHelperBackend: DataTransferBackend {
    private let helper: StandaloneOperationHelper

    init(executableURL: URL = BackendClient.bundledExecutableURL(), arguments: [String] = [],
         scratchParentURL: URL = FileManager.default.temporaryDirectory) {
        helper = StandaloneOperationHelper(feature: .dataTransfer, executableURL: executableURL,
            arguments: arguments, scratchParentURL: scratchParentURL)
    }
    func begin(_ operation: String, _ request: DataTransferRequest) async throws -> DataTransferReply {
        try await helper.prepare(connections: request.transportConnections)
        var request = request
        if operation == "describe", request.usesDuckDB, await helper.supportsDuckDBTransferScalars() {
            request.duckDBScalars = true
        }
        return try await self.request(operation, request)
    }
    func request(_ operation: String, _ request: DataTransferRequest) async throws -> DataTransferReply {
        let reply = try await helper.request(.dataTransfer(operation, request))
        guard let transfer = reply.transfer, transfer.valid else {
            throw BackendTransportError(.invalidMessage, outcomeUnknown: operation == "apply")
        }
        return transfer
    }
    func supportsDuckDBBooleanTarget() async -> Bool { await helper.supportsDuckDBTransferBooleanTarget() }
    func supportsDuckDBScalars() async -> Bool { await helper.supportsDuckDBTransferScalars() }
    func shutdown() async { await helper.shutdown() }
}

@MainActor
final class DataTransferModel: ObservableObject, Identifiable {
    let id = UUID()
    let profiles: [SavedConnection]
    let presets: TransferMappingPresetStore
    @Published var mode = "csv" {
        didSet {
            if oldValue != mode && copyBetweenDuckDBFiles { copyBetweenDuckDBFiles = false }
            if oldValue != mode && mode != "parquet" { parquetSelection = nil; parquetLease = nil }
            if mode == "parquet", targetProfile == nil { targetID = targetProfiles.first?.id }
            invalidateSource()
        }
    }
    @Published var sourceID: UUID? {
        didSet {
            if sourceID != oldValue && copyBetweenDuckDBFiles { copyBetweenDuckDBFiles = false }
            if sourceID != oldValue && sourceProfile?.engine == .duckdb { sourceSchema = "main" }
            invalidateSource()
        }
    }
    @Published var copyBetweenDuckDBFiles = false {
        didSet {
            if oldValue != copyBetweenDuckDBFiles {
                targetID = nil
                appendToExisting = false
                invalidateSource()
            }
        }
    }
    @Published var targetID: UUID? {
        didSet {
            if targetID != oldValue, appendToExisting { appendToExisting = false }
            if targetID != oldValue, targetProfile?.engine == .duckdb { targetSchema = "main" }
            if copyBetweenDuckDBFiles { invalidateSource() } else { invalidate() }
        }
    }
    @Published var sourceSchema = "public" { didSet { invalidateSource() } }
    @Published var sourceTable = "" { didSet { invalidateSource() } }
    @Published var targetSchema = "public" { didSet { invalidateDestination() } }
    @Published var targetTable = "" { didSet { invalidateDestination() } }
    @Published var appendToExisting = false { didSet { invalidateSource() } }
    @Published private(set) var appendTarget: DuckDBTransferAppend?
    @Published var options = DelimitedImportOptions() { didSet { invalidateSource(); parsed = nil } }
    @Published var columns: [DataTransferColumn] = [] { didSet { invalidate() } }
    @Published private(set) var fileName: String?
    @Published private(set) var parquetSelection: DuckDBParquetSelection?
    private var parquetLease: DuckDBAgentFileLease?
    private var parquetRows: Int64?
    @Published private(set) var parsed: DelimitedImportDocument?
    @Published private(set) var reply: DataTransferReply?
    @Published private(set) var isBusy = false
    @Published private(set) var isStopping = false
    @Published private(set) var closing = false
    @Published private(set) var error: String?
    @Published private var duckDBBooleanTargetSupported = false
    @Published private var duckDBScalarsSupported = false
    private var fileData: Data?
    private var sourceHeaders: [String] = []
    private var describedColumns: [DataTransferColumn] = []
    private var sourceDigest: String?
    private var jobID: String?
    private var revision: UInt64 = 0
    private var reviewedRevision: UInt64?
    private var backend: (any DataTransferBackend)? {
        didSet {
            if backend == nil {
                duckDBBooleanTargetSupported = false
                duckDBScalarsSupported = false
            }
        }
    }
    private var task: Task<Void, Never>?
    private var applying = false
    private var uncertain = false
    private var operationID = UUID()
    private var closingTask: Task<Void, Never>?
    private var stopTask: Task<Void, Never>?
    private var activeTarget: SavedConnection?
    private var activeReview: DataTransferReply?
    private var activeDuckDBSource = false
    private let resolve: @MainActor (SavedConnection, UUID) async throws -> ConnectionSettings
    private let current: @MainActor (SavedConnection) -> Bool
    private let pairAvailable: @MainActor (SavedConnection, SavedConnection) -> Bool
    private let authorize: @MainActor (SavedConnection, DataTransferReply) async -> Bool
    private let factory: @MainActor () -> any DataTransferBackend
    private let cancelPreparation: @MainActor (SavedConnection, UUID) -> Void
    private var preparation: (UUID, [SavedConnection])?
    private let changed: @MainActor (SavedConnection) -> Void

    init(profiles: [SavedConnection], resolve: @escaping @MainActor (SavedConnection, UUID) async throws -> ConnectionSettings,
         current: @escaping @MainActor (SavedConnection) -> Bool,
         pairAvailable: @escaping @MainActor (SavedConnection, SavedConnection) -> Bool = { _, _ in true },
         authorize: @escaping @MainActor (SavedConnection, DataTransferReply) async -> Bool,
         factory: @escaping @MainActor () -> any DataTransferBackend = { DataTransferHelperBackend() },
         cancelPreparation: @escaping @MainActor (SavedConnection, UUID) -> Void = { _, _ in },
         presets: TransferMappingPresetStore? = nil, changed: @escaping @MainActor (SavedConnection) -> Void = { _ in }) {
        self.profiles = profiles.filter {
            [.postgresql, .mysql, .mariadb].contains($0.engine) || DuckDBTransferSourceAdmission.allows($0.settings(password: "")) ||
                DuckDBTransferTargetAdmission.allows($0.settings(password: ""))
        }
        self.resolve = resolve; self.current = current; self.authorize = authorize; self.factory = factory; self.changed = changed
        self.cancelPreparation = cancelPreparation
        self.pairAvailable = pairAvailable
        self.presets = presets ?? TransferMappingPresetStore()
    }
    var sourceProfiles: [SavedConnection] {
        profiles.filter { $0.engine != .duckdb || DuckDBTransferSourceAdmission.allows($0.settings(password: "")) }
    }
    var sourceProfile: SavedConnection? { sourceProfiles.first { $0.id == sourceID } }
    var targetProfiles: [SavedConnection] {
        if copyBetweenDuckDBFiles {
            guard mode == "table", let source = sourceProfile, source.engine == .duckdb,
                  let path = source.duckdb?.path else { return [] }
            return profiles.filter { candidate in
                guard candidate.id != source.id, DuckDBTransferTargetAdmission.allows(candidate.settings(password: "")),
                      let other = candidate.duckdb?.path else { return false }
                return DuckDBTransferScalars.distinctPaths(path, other)
            }
        }
        return profiles.filter {
            $0.engine != .duckdb ? mode != "parquet" : (mode != "table" || sourceProfile?.engine != .duckdb) &&
                DuckDBTransferTargetAdmission.allows($0.settings(password: ""))
        }
    }
    var hasParquetTarget: Bool {
        profiles.contains { DuckDBTransferTargetAdmission.allows($0.settings(password: "")) }
    }
    var targetProfile: SavedConnection? { targetProfiles.first { $0.id == targetID } }
    var filePairAvailable: Bool {
        guard copyBetweenDuckDBFiles else { return true }
        guard let source = sourceProfile, let target = targetProfile, current(source), current(target) else { return false }
        return pairAvailable(source, target)
    }
    private var validPairMapping: Bool {
        guard copyBetweenDuckDBFiles else { return true }
        guard filePairAvailable, duckDBScalarsSupported, DataTransferRequest.validDigest(sourceDigest),
              DuckDBTransferScalars.matchesFilePair(describedColumns, target: appendTarget) else { return false }
        return DataTransferColumn.sameDuckDBColumns(columns, appendTarget?.columns ?? describedColumns)
    }
    var targetTypes: [String] {
        guard targetProfile?.engine == .duckdb else { return DataTransferColumn.types }
        let scalarTypes = mode == "table" ? ["date", "timestamp", "timestampTZ"] : DuckDBTransferScalars.types
        return DuckDBTransferTargetAdmission.types.filter { $0 != "boolean" || duckDBBooleanTargetSupported } +
            (duckDBScalarsSupported ? scalarTypes : [])
    }
    var canEdit: Bool { !isBusy && !isStopping && !closing && !uncertain && reply?.state != "completed" }
    var canDescribe: Bool {
        guard canEdit, filePairAvailable, let target = targetProfile, current(target), !targetTable.isEmpty,
              target.engine != .duckdb || targetSchema == "main", !appendToExisting || target.engine == .duckdb else { return false }
        if mode == "parquet" { return target.engine == .duckdb && parquetSelection?.valid == true && parquetLease != nil }
        return mode == "csv" ? fileData != nil : sourceProfile.map { current($0) } == true && !sourceTable.isEmpty
    }
    var canPreview: Bool {
        canDescribe && validPairMapping && !columns.isEmpty && columns.allSatisfy(\.valid) &&
            (targetProfile?.engine == .duckdb || columns.allSatisfy { DataTransferColumn.types.contains($0.type) }) &&
            (mode != "parquet" || DataTransferRequest.validDigest(sourceDigest) && parquetRows != nil &&
                (appendToExisting ? columns.count == describedColumns.count : DataTransferColumn.sameDuckDBColumns(columns, describedColumns))) &&
            (!appendToExisting || appendTarget?.matches(columns) == true &&
                columns.allSatisfy { canMapAppendSource($0.sourceIndex, to: $0) }) &&
            (targetProfile?.engine != .duckdb || DuckDBTransferTargetAdmission.allowsColumns(columns) &&
                (duckDBScalarsSupported || !columns.contains(where: \.isDuckDBScalar)) &&
                (mode != "table" || columns.allSatisfy { !$0.isDuckDBScalar || canMapAppendSource($0.sourceIndex, to: $0) }) &&
                (duckDBBooleanTargetSupported || !columns.contains { $0.type == "boolean" }))
    }
    var canApply: Bool {
        canEdit && reply?.state == "ready" && reviewedRevision == revision && targetProfile?.policy.readOnly == false &&
            targetProfile.map { current($0) } == true && (!(appendToExisting || copyBetweenDuckDBFiles) || canPreview)
    }
    var headers: [String] { mode == "csv" ? parsed?.headers ?? [] : sourceHeaders }
    var hasUnknownOutcome: Bool { uncertain }
    private func invalidate() {
        revision &+= 1; reviewedRevision = nil
        if !isBusy && !isStopping { reply = nil }
    }
    private func invalidateSource() { invalidate(); appendTarget = nil; sourceDigest = nil; parquetRows = nil; sourceHeaders = []; describedColumns = []; columns = [] }
    private func invalidateDestination() {
        if appendToExisting || copyBetweenDuckDBFiles { invalidateSource() } else { invalidate() }
    }

    func mapAppendColumn(_ index: Int, to source: Int) {
        guard canEdit, !copyBetweenDuckDBFiles, appendToExisting, appendTarget != nil, columns.indices.contains(index),
              source == -1 || headers.indices.contains(source) else { return }
        columns[index].sourceIndex = source
    }

    func canMapAppendSource(_ index: Int, to column: DataTransferColumn) -> Bool {
        guard headers.indices.contains(index) else { return false }
        if mode == "csv" { return true }
        guard describedColumns.indices.contains(index) else { return false }
        let source = describedColumns[index]
        if copyBetweenDuckDBFiles {
            if let appendTarget, !appendTarget.nativeTypes.indices.contains(index) { return false }
            let native = appendTarget?.nativeTypes[index] ?? column.parquetNativeType
            return source.sourceIndex == index && column.sourceIndex == index && source.nullable == column.nullable &&
                source.name.utf8.elementsEqual(column.name.utf8) && source.parquetNativeType == native
        }
        if mode == "parquet" {
            guard let appendTarget, let ordinal = appendTarget.columns.firstIndex(where: { $0.name.utf8.elementsEqual(column.name.utf8) }) else { return false }
            return source.sourceIndex == index && source.parquetNativeType == appendTarget.nativeTypes[ordinal]
        }
        let boolean = sourceProfile?.engine.usesMySQLSyntax == true && source.type == "integer" && column.type == "boolean"
        return source.sourceIndex == index && source.nullable == column.nullable && (source.type == column.type || boolean) &&
            (source.precision ?? 0) == (column.precision ?? 0) && (source.scale ?? 0) == (column.scale ?? 0)
    }

    private func appendMapping(_ target: DuckDBTransferAppend) -> [DataTransferColumn] {
        target.columns.map { column in
            var mapped = column
            let matches = headers.indices.filter { headers[$0].utf8.elementsEqual(column.name.utf8) }
            mapped.sourceIndex = matches.count == 1 && canMapAppendSource(matches[0], to: column) ? matches[0] : -1
            return mapped
        }
    }

    func loadParquet(_ file: URL) {
        guard canEdit, mode == "parquet" else { return }
        invalidateSource()
        parquetSelection = nil
        parquetLease = nil
        error = "Choose one local, regular Parquet file."
        guard file.isFileURL, let lease = DuckDBAgentFileLease.open(at: file.path) else { return }
        let selection = DuckDBParquetSelection(path: file.path, fileIdentity: lease.identity)
        guard selection.valid else { return }
        parquetSelection = selection
        parquetLease = lease
        error = nil
    }

    func loadCSV(_ data: Data, name: String) async {
        guard canEdit else { return }
        invalidateSource(); fileData = data; fileName = name; parsed = nil
        await parseCSV()
    }
    func parseCSV() async {
        guard !isBusy, let fileData else { return }
        let token = revision, options = options
        isBusy = true; defer { isBusy = false }
        do {
            let document = try await Task.detached { try DelimitedTextImport.parse(data: fileData, options: options) }.value
            guard token == revision, !closing else { return }
            parsed = document; error = nil
        } catch { self.error = error.localizedDescription }
    }
    private func input(describing: Bool) async throws -> DataTransferRequest {
        guard let target = targetProfile, current(target) else { throw DataTransferError.contextChanged }
        let token = revision, attempt = UUID()
        preparation = (attempt, [target, mode == "table" ? sourceProfile : nil].compactMap { $0 })
        defer { preparation = nil }
        let destination = try await resolve(target, attempt)
        try Task.checkCancellation()
        guard current(target), token == revision, !closing else { throw CancellationError() }
        var request = DataTransferRequest(mode: mode, target: .init(connection: destination, schema: targetSchema, table: targetTable))
        if appendToExisting {
            request.duckDBAppend = true
            if !describing { request.targetDigest = appendTarget?.digest }
        }
        if mode == "parquet" {
            guard let parquetSelection, parquetLease?.identity == parquetSelection.fileIdentity else { throw DataTransferError.contextChanged }
            request.duckDBParquet = parquetSelection
        } else if mode == "table" {
            guard let source = sourceProfile, current(source) else { throw DataTransferError.contextChanged }
            let settings = try await resolve(source, attempt)
            try Task.checkCancellation()
            guard current(source), current(target), token == revision else { throw CancellationError() }
            request.source = .init(connection: settings, schema: sourceSchema, table: sourceTable)
        } else {
            guard let parsed else { throw DataTransferError.noRows }
            let binary = Set(columns.filter { $0.type == "binary" && !describing }.map(\.sourceIndex))
            request.headers = parsed.headers
            request.rows = try parsed.rows.map { row in
                try row.fields.enumerated().map { try $0.element.value(options: options, binary: binary.contains($0.offset)) }
            }
        }
        if copyBetweenDuckDBFiles {
            guard filePairAvailable else { throw DataTransferError.contextChanged }
            request.duckDBFilePair = true
            request.duckDBScalars = true
        } else if request.usesDuckDB && duckDBScalarsSupported {
            request.duckDBScalars = true
        }
        return request
    }
    func describe() async { await run("describe") }
    func preview() async { await run("preview") }
    private func run(_ operation: String) async {
        guard operation == "describe" ? canDescribe : canPreview else { return }
        if mode == "csv", parsed == nil { await parseCSV() }
        guard !isBusy else { return }
        isBusy = true; error = nil; reviewedRevision = nil
        if operation == "describe", appendToExisting || mode == "parquet" || copyBetweenDuckDBFiles { invalidateSource() }
        let token = revision, identity = UUID(); operationID = identity
        let work = Task { @MainActor [weak self] in
            guard let self else { return }
            defer { self.isBusy = false }
            do {
                if let jobID, let backend { _ = try? await backend.request("close", .init(jobId: jobID)) }
                jobID = nil
                var request = try await input(describing: operation == "describe")
                if operation == "preview" { request.columns = columns; request.sourceDigest = mode == "csv" ? nil : sourceDigest }
                guard request.valid(for: "transfer." + operation), token == revision else { throw DataTransferError.mapping }
                if backend == nil { backend = factory() }
                guard let backend else { return }
                let started = try await backend.begin(operation, request)
                let supportsBoolean = await backend.supportsDuckDBBooleanTarget()
                let supportsScalars = await backend.supportsDuckDBScalars()
                guard operationID == identity, !closing, !Task.isCancelled else {
                    _ = try? await backend.request("close", .init(jobId: started.jobId)); return
                }
                duckDBBooleanTargetSupported = supportsBoolean
                duckDBScalarsSupported = supportsScalars
                jobID = started.jobId
                let final = try await observe(started, backend: backend, identity: identity)
                guard !closing, token == revision, operationID == identity else { return }
                guard final.valid, final.jobId == started.jobId, final.duckDBAppend == nil || appendToExisting else {
                    throw BackendTransportError(.invalidMessage)
                }
                if copyBetweenDuckDBFiles && final.state == "described" {
                    guard operation == "describe", filePairAvailable, supportsScalars,
                          DataTransferRequest.validDigest(final.sourceDigest),
                          DuckDBTransferScalars.matchesFilePair(final.columns ?? [], target: final.duckDBAppend),
                          !final.outcomeUnknown, !final.tableCreated, final.rowsWritten == 0,
                          final.planDigest == nil, final.sql == nil else { throw BackendTransportError(.invalidMessage) }
                }
                if request.usesDuckDB, final.state == "ready" {
                    guard operation == "preview", final.sourceDigest == request.sourceDigest,
                          !final.outcomeUnknown, !final.tableCreated, final.rowsWritten == 0,
                          DataTransferColumn.sameDuckDBColumns(final.columns, request.columns) else {
                        throw BackendTransportError(.invalidMessage)
                    }
                }
                if let target = request.target, target.connection.engine == .duckdb {
                    if !supportsScalars, (final.duckDBAppend?.columns ?? final.columns)?.contains(where: \.isDuckDBScalar) == true {
                        throw BackendTransportError(.invalidMessage)
                    }
                    if final.state == "ready" {
                        guard final.rowsRead <= 10_000, mode != "csv" || final.rowsRead == Int64(request.rows?.count ?? 0),
                              appendToExisting || final.matchesDuckDBCreate(target: target) else {
                            throw BackendTransportError(.invalidMessage)
                        }
                    }
                }
                if mode == "parquet", final.state == "described" || final.state == "ready" {
                    guard let observed = final.columns, request.target != nil, DataTransferRequest.validDigest(final.sourceDigest),
                          DuckDBTransferTargetAdmission.allowsColumns(observed), final.rowsRead <= 10_000,
                          !final.outcomeUnknown, !final.tableCreated, final.rowsWritten == 0 else {
                        throw BackendTransportError(.invalidMessage)
                    }
                    if operation == "describe" {
                        guard final.state == "described", observed.enumerated().allSatisfy({ $0.offset == $0.element.sourceIndex }),
                              final.planDigest == nil, final.sql == nil else { throw BackendTransportError(.invalidMessage) }
                        parquetRows = final.rowsRead
                    } else {
                        guard final.state == "ready", final.sourceDigest == sourceDigest,
                              final.rowsRead == parquetRows else { throw BackendTransportError(.invalidMessage) }
                    }
                }
                if appendToExisting && (final.state == "described" || final.state == "ready") {
                    guard let destination = final.duckDBAppend, destination.table.utf8.elementsEqual(targetTable.utf8),
                          operation == "describe" ? final.state == "described" :
                            final.state == "ready" && appendTarget?.sameSnapshot(as: destination) == true &&
                                final.columns == request.columns && final.sourceDigest == request.sourceDigest &&
                                (mode != "csv" || final.rowsRead == Int64(request.rows?.count ?? 0)) else {
                        throw BackendTransportError(.invalidMessage)
                    }
                }
                reply = final
                if operation == "describe", final.state == "described" {
                    describedColumns = final.columns ?? []
                    sourceHeaders = final.columns?.map(\.name) ?? []
                    appendTarget = final.duckDBAppend
                    columns = final.duckDBAppend.map(appendMapping) ?? final.columns ?? []
                    sourceDigest = final.sourceDigest
                }
                if final.state == "ready" { reviewedRevision = revision }
                if final.state == "failed" { error = final.message ?? "The transfer could not be prepared." }
            } catch let failure {
                guard !self.closing, self.operationID == identity else { return }
                self.error = failure.localizedDescription
                if failure is BackendTransportError, let backend {
                    await backend.shutdown(); self.backend = nil; jobID = nil
                }
            }
        }
        task = work; await work.value; task = nil
    }
    private func observe(_ initial: DataTransferReply, backend: any DataTransferBackend, identity: UUID) async throws -> DataTransferReply {
        var latest = initial
        while ["pending", "running"].contains(latest.state) {
            try Task.checkCancellation()
            guard operationID == identity else { throw CancellationError() }
            reply = latest
            try await Task.sleep(for: .milliseconds(150))
            latest = try await backend.request("status", .init(jobId: latest.jobId))
            try Task.checkCancellation()
            guard operationID == identity else { throw CancellationError() }
            guard latest.valid, latest.jobId == initial.jobId else { throw BackendTransportError(.invalidMessage, outcomeUnknown: applying) }
        }
        return latest
    }
    func apply() async {
        guard canApply, let reviewed = reply, let target = targetProfile, let digest = reviewed.planDigest, let backend else { return }
        let token = revision, identity = UUID(); operationID = identity
        isBusy = true
        let work = Task { @MainActor [weak self] in
            guard let self else { return }
            await self.performApply(reviewed, target: target, digest: digest, backend: backend, token: token, identity: identity)
        }
        task = work; await work.value; task = nil
    }
    private func performApply(_ reviewed: DataTransferReply, target: SavedConnection, digest: String, backend: any DataTransferBackend, token: UInt64, identity: UUID) async {
        defer { isBusy = false; applying = false }
        guard await authorize(target, reviewed), token == revision, current(target), validPairMapping,
              !closing, operationID == identity, !Task.isCancelled else { return }
        applying = true; activeTarget = target; activeReview = reviewed; error = nil
        activeDuckDBSource = mode == "table" && sourceProfile?.engine == .duckdb
        var accepted = false
        do {
            let started = try await backend.request("apply", .init(jobId: reviewed.jobId, planDigest: digest, confirmed: true))
            accepted = true
            let final = try await observe(started, backend: backend, identity: identity)
            guard operationID == identity, !closing else { return }
            try verifyDuckDBReceipt(final, reviewed: reviewed)
            reply = final; uncertain = final.outcomeUnknown
            reviewedRevision = nil
            if final.state == "completed" || final.tableCreated || uncertain { changed(target) }
        } catch let failure {
            guard operationID == identity, !closing else { return }
            if !accepted && (failure is BackendRequestError || failure is BackendRemoteError) {
                self.error = "The transfer did not start. Review the destination and Preview again."
                reviewedRevision = nil
            } else {
                uncertain = true
                self.error = "The transfer response was lost. Inspect the destination before attempting another transfer."
                changed(target)
            }
        }
    }
    private func verifyDuckDBReceipt(_ final: DataTransferReply, reviewed: DataTransferReply) throws {
        if (activeTarget?.engine == .duckdb || activeDuckDBSource) && reviewed.duckDBAppend == nil {
            guard final.valid, final.jobId == reviewed.jobId, final.planDigest == reviewed.planDigest, final.duckDBAppend == nil,
                  final.sourceDigest == reviewed.sourceDigest, final.rowsRead == reviewed.rowsRead,
                  final.sql?.utf8.elementsEqual(reviewed.sql?.utf8 ?? "".utf8) == true,
                  DataTransferColumn.sameDuckDBColumns(final.columns, reviewed.columns),
                  ["completed", "failed", "cancelled", "outcomeUnknown"].contains(final.state),
                  final.outcomeUnknown == (final.state == "outcomeUnknown") else {
                throw BackendTransportError(.invalidMessage, outcomeUnknown: true)
            }
            if final.state == "completed" {
                guard final.tableCreated, final.rowsWritten == reviewed.rowsRead else {
                    throw BackendTransportError(.invalidMessage, outcomeUnknown: true)
                }
            } else if activeTarget?.engine == .duckdb && (final.tableCreated || final.rowsWritten != 0) {
                throw BackendTransportError(.invalidMessage, outcomeUnknown: true)
            }
        }
        guard let original = reviewed.duckDBAppend else { return }
        guard final.valid, final.jobId == reviewed.jobId, final.planDigest == reviewed.planDigest,
              final.sql?.utf8.elementsEqual(original.statement.utf8) == true, DataTransferColumn.sameDuckDBColumns(final.columns, reviewed.columns),
              final.sourceDigest == reviewed.sourceDigest, final.rowsRead == reviewed.rowsRead,
              final.duckDBAppend?.sameSnapshot(as: original) == true,
              ["completed", "failed", "cancelled", "outcomeUnknown"].contains(final.state),
              final.outcomeUnknown == (final.state == "outcomeUnknown"),
              final.rowsWritten == (final.state == "completed" ? reviewed.rowsRead : 0) else {
            throw BackendTransportError(.invalidMessage, outcomeUnknown: true)
        }
    }
    func stop() async {
        guard !closing, !uncertain else { return }
        if let stopTask { await stopTask.value; return }
        let task = Task { @MainActor in await self.performStop() }; stopTask = task; await task.value; stopTask = nil
    }
    private func performStop() async {
        isStopping = true
        defer { isStopping = false }
        let writeStarted = applying, target = activeTarget, identity = UUID()
        operationID = identity; invalidate(); task?.cancel()
        cancelCredentials()
        if let jobID, let backend {
            let deadline = Task { do { try await Task.sleep(for: .seconds(2)) } catch { return }; await backend.shutdown() }
            defer { deadline.cancel() }
            do {
                let cancelled = try await backend.request("cancel", .init(jobId: jobID))
                guard cancelled.valid, cancelled.jobId == jobID else { throw BackendTransportError(.invalidMessage) }
                let final = try await observe(cancelled, backend: backend, identity: identity)
                if writeStarted, let activeReview { try verifyDuckDBReceipt(final, reviewed: activeReview) }
                reply = final; uncertain = final.outcomeUnknown
                if writeStarted, (final.state == "completed" || final.tableCreated || uncertain), let target { changed(target) }
            } catch {
                if writeStarted {
                    uncertain = true; self.error = "Cancellation could not be confirmed. Inspect the destination before another transfer."
                    if let target { changed(target) }
                }
                else { self.error = "Preparation stopped." }
                await backend.shutdown(); self.backend = nil; self.jobID = nil
            }
        } else {
            await backend?.shutdown(); backend = nil
        }
    }
    func close() async {
        if let closingTask { await closingTask.value; return }
        let task = Task { @MainActor in await self.finishClosing() }; closingTask = task; await task.value
    }
    private func finishClosing() async {
        closing = true; reviewedRevision = nil
        if let stopTask {
            await stopTask.value
        } else if applying, activeTarget?.engine == .duckdb || activeDuckDBSource {
            // A cancellation can race with COMMIT. Resolve the same reviewed
            // job before retiring the helper, including when a sheet closes.
            await performStop()
        } else {
            operationID = UUID()
            await stopOwnedJob()
        }
        await backend?.shutdown(); backend = nil
        await task?.value
        fileData = nil; parsed = nil; parquetLease = nil; parquetSelection = nil
    }
    private func stopOwnedJob() async {
        cancelCredentials()
        if let jobID, let backend { _ = try? await backend.request("cancel", .init(jobId: jobID)) }
        task?.cancel()
    }
    private func cancelCredentials() {
        if let (attempt, profiles) = preparation {
            for profile in profiles { cancelPreparation(profile, attempt) }
        }
    }
    func saveMapping(name: String) async {
        guard canEdit, !appendToExisting, let profile = targetProfile, !columns.isEmpty else { return }
        let mapped = headers.indices.map { index -> TransferMappingPreset.Column in
            let column = columns.first { $0.sourceIndex == index }
            return .init(sourceIndex: index, targetName: column?.name, type: column?.type, nullable: column?.nullable, precision: column?.precision, scale: column?.scale)
        }
        do { try await presets.save(.init(name: name, engine: profile.engine, purpose: mode == "csv" ? "create" : "table", headers: headers, columns: mapped, fileOptions: .init(options))) }
        catch { self.error = error.localizedDescription }
    }
    func useMapping(_ preset: TransferMappingPreset) async {
        guard canEdit, !appendToExisting, preset.valid else { return }
        if mode == "csv", let readOptions = preset.fileOptions.options, readOptions != options {
            options = readOptions
            await parseCSV()
        }
        guard canEdit, let profile = targetProfile,
              preset.matches(headers: headers, engine: profile.engine, purpose: mode == "csv" ? "create" : "table") else {
            error = "The saved mapping does not match this source and destination engine."
            return
        }
        columns = preset.columns.compactMap { saved in
            guard let name = saved.targetName, let type = saved.type, let nullable = saved.nullable else { return nil }
            return .init(sourceIndex: saved.sourceIndex, name: name, type: type, nullable: nullable, precision: saved.precision, scale: saved.scale)
        }
    }
}
