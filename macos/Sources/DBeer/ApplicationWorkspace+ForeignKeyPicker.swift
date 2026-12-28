import Foundation

struct ForeignKeyPickerMetadata {
    let id = UUID()
    let sessionID: String
    let serviceGeneration: UUID?
    let settingsRevision: UUID?
    let keys: [TableForeignKey]
}

@MainActor
private final class ForeignKeyPickerRead {
    var pending: CatalogMetadataRequest?
}

@MainActor
private struct ForeignKeyPickerAccess {
    let engine: DatabaseEngine
    let profileID: UUID
    let sessionID: String
    let serviceGeneration: UUID?
    let settingsRevision: UUID?
    let sourceColumns: [ResultColumn]
    let typedSQLiteFilters: Bool
    let current: @MainActor () -> Bool
    let read: ForeignKeyPickerModel.Read
    let cancel: @MainActor () async -> Void
    let stage: @MainActor ([Int: ChangeValue]) throws -> Void
}

extension ApplicationWorkspace {
    func cachedForeignKeyPickerKeys(_ document: SQLDocument, grid: GridDraft) -> [TableForeignKey]? {
        if document.table != nil {
            guard grid.columns.first?.engine == .duckdb else { return document.tableForeignKeys }
            guard duckDBForeignKeyPickerOwnerIsCurrent(document, grid: grid) else { return [] }
            let typed = document.runtime?.supportsDuckDBReviewedTableRows == true
            return document.tableForeignKeys.filter { key in
                guard key.target.schema == "main", !ForeignKeyPickerValues.sameTable(key.target, grid.reference),
                      (1...DuckDBReviewedWriteAdmission.maximumColumns).contains(key.columns.count),
                      let source = try? ForeignKeyPickerValues.sourceIndices(key: key, columns: grid.columns),
                      source.allSatisfy(grid.editableColumns.contains) else { return false }
                return typed || (document.tableForeignKeys.count == 1 && key.columns.count == 1 &&
                    grid.editableColumns == IndexSet(source) && grid.columns[source[0]].nativeType == "BIGINT")
            }
        }
        guard let profileID = document.profileID, let cached = grid.foreignKeyPickerMetadata,
              cached.sessionID == services[profileID]?.sessionId,
              cached.serviceGeneration == typeServiceGenerations[profileID],
              cached.settingsRevision == typeProfileRevisions[profileID] else { return nil }
        return cached.keys
    }

    /// Explicitly requested metadata for a proven editable SQL-result source.
    /// The immutable grid owns the cache, so a later execution cannot inherit it.
    func loadForeignKeyPickerKeys(_ document: SQLDocument, grid: GridDraft, rowID: UUID) async throws -> [TableForeignKey] {
        let access = try foreignKeyPickerAccess(document, grid: grid, rowID: rowID)
        let response = try await access.read(.init(kind: "foreignKeys", schema: grid.reference.schema,
            object: grid.reference.name, objectKind: "table"))
        guard access.current() else { throw ForeignKeyPickerFailure("The query result or connection changed. Open the picker again.") }
        let keys = try TableForeignKey.parse(response)
        grid.foreignKeyPickerMetadata = .init(sessionID: access.sessionID,
            serviceGeneration: access.serviceGeneration, settingsRevision: access.settingsRevision, keys: keys)
        return keys
    }

    func makeForeignKeyPicker(_ document: SQLDocument, grid: GridDraft, rowID: UUID,
                              key: TableForeignKey) throws -> ForeignKeyPickerModel {
        let access = try foreignKeyPickerAccess(document, grid: grid, rowID: rowID)
        guard let known = cachedForeignKeyPickerKeys(document, grid: grid),
              known.contains(where: { ForeignKeyPickerValues.sameKey($0, key) }) else {
            throw ForeignKeyPickerFailure("Load the source table's current foreign-key metadata before choosing a related record.")
        }
        let source = try ForeignKeyPickerValues.sourceIndices(key: key, columns: access.sourceColumns)
        guard let row = grid.rows.first(where: { $0.id == rowID }), source.allSatisfy({ grid.editableColumns.contains($0) }),
              !source.contains(where: { row.values[$0].kind == "default" && !row.isInserted }) else {
            throw ForeignKeyPickerFailure("Every source key column must be editable and have a resolved value.")
        }
        let revision = document.table == nil ? grid.foreignKeyPickerMetadata?.id : document.foreignKeysRequestID
        let current: @MainActor () -> Bool = { [weak self, weak document, weak grid] in
            guard let self, let document, let grid, access.current(),
                  let keys = self.cachedForeignKeyPickerKeys(document, grid: grid),
                  keys.contains(where: { ForeignKeyPickerValues.sameKey($0, key) }) else { return false }
            return revision == (document.table == nil ? grid.foreignKeyPickerMetadata?.id : document.foreignKeysRequestID)
        }
        let reference = grid.reference
        let originalKeys = document.tableForeignKeys
        let typedDuckDB = access.engine == .duckdb && document.runtime?.supportsDuckDBReviewedTableRows == true
        let duckDBLabels = typedDuckDB && document.runtime?.capabilities.contains(DuckDBForeignKeyPickerAdmission.labelCapability) == true
        return ForeignKeyPickerModel(key: key, engine: access.engine, sourceColumns: access.sourceColumns,
            typedSQLiteFilters: access.typedSQLiteFilters, typedDuckDBKeys: typedDuckDB,
            duckDBLabels: duckDBLabels, isCurrent: current, read: { request in
                if access.engine == .duckdb, request.kind == "columns" {
                    let reply = try await access.read(.init(kind: "foreignKeys", schema: reference.schema,
                        object: reference.name, objectKind: "table"))
                    let verified = try TableForeignKey.parse(reply)
                    guard verified.count == originalKeys.count,
                          zip(verified, originalKeys).allSatisfy({ ForeignKeyPickerValues.sameKey($0, $1) }) else {
                        throw ForeignKeyPickerFailure("The original DuckDB foreign key changed. Reload the table before choosing a related record.")
                    }
                }
                var scoped = request
                if typedDuckDB, request.kind == "browse", let filter = request.filterExpression?.condition {
                    if let part = key.columns.firstIndex(where: { $0.target.utf8.elementsEqual(filter.column.utf8) }) {
                        scoped.duckDBForeignKeyPickerType = access.sourceColumns[source[part]].nativeType
                    } else if duckDBLabels {
                        scoped.duckDBForeignKeyPickerType = "VARCHAR"
                        scoped.duckDBForeignKeyPickerLabel = true
                    } else {
                        throw ForeignKeyPickerFailure("Choose a column of the referenced key.")
                    }
                }
                return try await access.read(scoped)
            }, cancel: access.cancel,
            stage: { assignments in
                guard current() else { throw ForeignKeyPickerFailure("The source row or connection changed. Open the picker again.") }
                try access.stage(assignments)
            })
    }

    private func foreignKeyPickerAccess(_ document: SQLDocument, grid: GridDraft, rowID: UUID) throws -> ForeignKeyPickerAccess {
        grid.commitEditing?()
        guard canStartOperation(document), document.grid === grid,
              !document.isRunning, !document.isNavigatingTable, !document.hasPendingBrowseChanges,
              grid.canEdit, !grid.isPreviewing, !grid.hasInlineDraft,
              let row = grid.rows.first(where: { $0.id == rowID }), !row.isDeleted,
              let profileID = document.profileID,
              let profile = library.savedConnections.first(where: { $0.id == profileID }),
              [.postgresql, .mysql, .mariadb, .sqlite, .duckdb].contains(profile.engine),
              let service = services[profileID], service.connectionState == .connected,
              let sessionID = service.sessionId, service.activeConnectionId == profileID,
              let runtime = document.runtime, runtime.connectionState == .connected,
              let runtimeSessionID = runtime.sessionId else {
            throw ForeignKeyPickerFailure("Load the original table or editable query result on its saved connection and finish the current operation first.")
        }
        let sourceColumns = try ForeignKeyPickerValues.canonicalColumns(grid)
        let fromQuery = document.table == nil
        let isDuckDB = profile.engine == .duckdb
        if isDuckDB, !duckDBForeignKeyPickerOwnerIsCurrent(document, grid: grid) {
            throw ForeignKeyPickerFailure("Reload an eligible managed DuckDB table on its original connection before choosing a related record.")
        }
        if fromQuery {
            guard document.isSQLDocument, grid.querySource?.isEditable == true,
                  grid.querySessionID == runtimeSessionID, runtime.transactionStatus == .idle else {
                throw ForeignKeyPickerFailure("The query result must have complete editable source provenance and an idle original SQL session.")
            }
        } else {
            guard let table = document.table, ForeignKeyPickerValues.sameTable(table, grid.reference) else {
                throw ForeignKeyPickerFailure("The source table changed. Reload before choosing a related record.")
            }
        }
        let settingsRevision = typeProfileRevisions[profileID]
        let serviceGeneration = typeServiceGenerations[profileID]
        let sourceValues = row.values
        let sourceOriginal = row.original
        let sourceQueryID = document.tableResult?.queryId
        let encoder = JSONEncoder()
        encoder.outputFormatting = .sortedKeys
        let profileBytes = try encoder.encode(profile)
        guard foreignKeyConnectionMatches(service, profile: profile, bytes: profileBytes),
              foreignKeyConnectionMatches(runtime, profile: profile, bytes: profileBytes) else {
            throw ForeignKeyPickerFailure("The saved connection changed. Reconnect and reload before choosing a related record.")
        }
        let owner = ForeignKeyPickerRead()
        let current: @MainActor () -> Bool = { [weak self, weak document, weak grid, weak runtime] in
            guard let self, let document, let grid,
                  self.canStartOperation(document), document.grid === grid,
                  document.profileID == profileID, (document.table == nil) == fromQuery,
                  !document.isRunning, !document.isNavigatingTable, !document.hasPendingBrowseChanges,
                  grid.canEdit, !grid.isPreviewing, !grid.hasInlineDraft,
                  let currentRow = grid.rows.first(where: { $0.id == rowID }), !currentRow.isDeleted,
                  ForeignKeyPickerValues.sameValues(currentRow.values, sourceValues), currentRow.original == sourceOriginal,
                  self.typeProfileRevisions[profileID] == settingsRevision,
                  self.typeServiceGenerations[profileID] == serviceGeneration,
                  self.services[profileID]?.sessionId == sessionID,
                  self.services[profileID]?.connectionState == .connected,
                  document.runtime?.sessionId == runtimeSessionID,
                  document.runtime?.connectionState == .connected,
                  let saved = self.library.savedConnections.first(where: { $0.id == profileID }),
                  (try? encoder.encode(saved)) == profileBytes else { return false }
            if isDuckDB {
                return runtime != nil && document.runtime === runtime && document.tableResult?.queryId == sourceQueryID &&
                    self.duckDBForeignKeyPickerOwnerIsCurrent(document, grid: grid)
            }
            if fromQuery { return document.runtime?.transactionStatus == .idle && grid.querySessionID == runtimeSessionID }
            return document.table.map { ForeignKeyPickerValues.sameTable($0, grid.reference) } == true
        }
        let cancel: @MainActor () async -> Void = { [weak self, weak runtime] in
            guard let pending = owner.pending, !pending.finished, !pending.cancelled else { return }
            pending.cancelled = true
            pending.task?.cancel()
            if pending.submitted {
                if isDuckDB {
                    _ = try? await runtime?.sendDuckDBForeignKeyCatalog(.cancel(sessionId: runtimeSessionID, queryId: pending.queryID))
                } else {
                    _ = try? await self?.cancelPostgresTypeCatalogQuery(sessionID: sessionID, queryID: pending.queryID)
                }
            }
        }
        let read: ForeignKeyPickerModel.Read = { [weak self, weak runtime] request in
            guard let self, current(), !Task.isCancelled else { throw ForeignKeyPickerFailure("The source row or connection changed. Open the picker again.") }
            let pending = CatalogMetadataRequest()
            owner.pending = pending
            defer {
                pending.finished = true
                if owner.pending === pending { owner.pending = nil }
            }
            let response = try await withTaskCancellationHandler {
                if isDuckDB {
                    guard let runtime, let sourceQueryID else { throw CancellationError() }
                    var scoped = request
                    if scoped.kind == "browse" {
                        scoped.kind = DuckDBForeignKeyPickerAdmission.kind
                        scoped.duckDBForeignKeyPickerSourceQueryId = sourceQueryID
                    }
                    pending.submitted = true
                    return try await runtime.sendDuckDBForeignKeyCatalog(.catalog(sessionId: runtimeSessionID,
                        queryId: pending.queryID, request: scoped))
                }
                return try await self.catalog(request, profileID: profileID, connectedSessionID: sessionID, metadataRequest: pending)
            } onCancel: {
                Task { @MainActor in await cancel() }
            }
            guard current(), !pending.cancelled else { throw CancellationError() }
            return response
        }
        return .init(engine: profile.engine, profileID: profileID, sessionID: sessionID,
            serviceGeneration: serviceGeneration, settingsRevision: settingsRevision, sourceColumns: sourceColumns,
            typedSQLiteFilters: service.capabilities.contains(TableCellFilters.sqliteCapability), current: current,
            read: read, cancel: cancel, stage: { [weak grid] assignments in
                guard current(), let grid else { throw ForeignKeyPickerFailure("The source row or connection changed. Open the picker again.") }
                try grid.stageForeignKey(assignments, rowID: rowID, expectedValues: sourceValues)
            })
    }

    private func duckDBForeignKeyPickerOwnerIsCurrent(_ document: SQLDocument, grid: GridDraft) -> Bool {
        guard let table = document.table, table.kind == "table", table.schema == "main",
              ForeignKeyPickerValues.sameTable(table, grid.reference),
              document.grid === grid, !grid.resultIsStale, let identity = grid.duckDBChangeSourceID,
              let runtime = document.runtime, runtime.engine == .duckdb, runtime.activeConnectionId == document.profileID,
              runtime.connectionState == .connected, runtime.transactionStatus == .idle, !runtime.isExecuting,
              !runtime.policy.readOnly, runtime.duckdb?.reviewedWrites == true,
              DuckDBReviewedWriteAdmission.supportsForeignKeyPicker(runtime.capabilities),
              let sessionID = runtime.sessionId, grid.duckDBBrowseSessionID == sessionID,
              let result = document.tableResult, result.sessionId == sessionID, result.queryId.map(BackendMessage.validID) == true,
              result.truncated != true, result.source?.sourceServerIdentity == identity else { return false }
        return true
    }

    private func foreignKeyConnectionMatches(_ runtime: WorkspaceModel, profile: SavedConnection, bytes: Data) -> Bool {
        let settings = ConnectionSettings(host: runtime.host, port: Int(runtime.port) ?? -1, database: runtime.database,
            user: runtime.user, password: "", sslMode: runtime.sslMode,
            sslRootCert: runtime.sslRootCert.isEmpty ? nil : runtime.sslRootCert,
            engine: runtime.engine, policy: runtime.policy, contactPoints: runtime.contactPoints,
            localDatacenter: runtime.localDatacenter, consistency: runtime.consistency, ssh: runtime.ssh,
            passwordCommand: runtime.passwordCommand, mongodb: runtime.mongodb, sqlite: runtime.sqlite, duckdb: runtime.duckdb)
        let connected = SavedConnection(id: profile.id, name: profile.name, settings: settings)
        let encoder = JSONEncoder()
        encoder.outputFormatting = .sortedKeys
        return (try? encoder.encode(connected)) == bytes
    }
}
