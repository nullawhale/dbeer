import Foundation

extension ApplicationWorkspace {
    /// Stage the independent target tab off-screen. Both catalogs must retain
    /// their exact sessions, and the original source must still prove its file.
    func openDuckDBLinkedTable(_ link: LogicalRelationship, location: TableViewLocation,
                               sourceSession: String, sourceContext: ERDiagramLoadContext, targetContext: ERDiagramLoadContext,
                               read: LogicalRelationshipRead, selection: PaneSelectionContext,
                               current: @MainActor () -> Bool) async throws {
        guard link.isValid, link.isCrossProfile, link.source.engine == .duckdb, link.target.engine == .duckdb,
              link.target.matches(profileID: location.profileID, reference: location.reference),
              sourceContext.profileID == link.source.profileID, targetContext.profileID == link.target.profileID,
              sourceSession != targetContext.sessionID, sourceContext.sessionID != targetContext.sessionID,
              services[targetContext.profileID]?.capabilities.contains(LogicalRelationship.duckDBLinkCapability) == true else {
            throw LogicalRelationshipError.invalid
        }
        let failure = LogicalRelationshipError.metadata("A DuckDB link endpoint changed. Reconnect both profiles and validate the mapping again.")
        func requireCurrent() throws {
            try Task.checkCancellation()
            guard current(), !read.cancelled, canStartERSource(link.source.profileID), canStartERSource(link.target.profileID),
                  logicalMetadataContext(link.source) == sourceContext,
                  logicalMetadataContext(link.target) == targetContext else { throw CancellationError() }
        }
        try requireCurrent()
        let client = try await ensureHelper()
        let runtime = makeDuckDBLinkRuntime()
        read.linkedRuntime = runtime
        defer { read.linkedRuntime = nil }
        func metadata(_ endpoint: LogicalRelationshipEndpoint, session: String) async throws -> [[String: String]] {
            try requireCurrent()
            let pending = CatalogMetadataRequest()
            read.pending = (session, pending)
            defer { pending.finished = true; read.pending = nil }
            let request = CatalogRequest(kind: "columns", schema: endpoint.schema, object: endpoint.name, objectKind: "table")
            let reply: BackendMessage
            if session == sourceContext.sessionID {
                reply = try await catalog(request, profileID: endpoint.profileID, connectedSessionID: session, metadataRequest: pending)
            } else {
                pending.submitted = true
                reply = try await client.request(.catalog(sessionId: session, queryId: pending.queryID, request: request))
            }
            try requireCurrent()
            guard !pending.cancelled, reply.sessionId == session, reply.queryId == pending.queryID,
                  reply.type == "query.result", reply.transactionStatus == .idle, reply.truncated != true,
                  (reply.displayNotice ?? "").isEmpty else { throw failure }
            let records = reply.catalogRecords
            let source = endpoint.profileID == link.source.profileID
            for pair in link.columns {
                let name = source ? pair.source : pair.target
                let matches = records.filter { $0["name"]?.utf8.elementsEqual(name.utf8) == true }
                guard matches.count == 1, let column = matches.first, (column["generated"] ?? "").isEmpty,
                      column["nativeType"] == (source ? pair.sourceType : pair.targetType) else { throw failure }
            }
            return records
        }
        do {
            try requireCurrent()
            _ = try await metadata(link.source, session: sourceSession)
            await runtime.start(sharedHelper: client)
            try requireCurrent()
            await runtime.connectSavedConnection(link.target.profileID, duckDBLinkOwner: targetContext.sessionID)
            try requireCurrent()
            guard runtime.activeConnectionId == link.target.profileID, runtime.policy.readOnly, runtime.engine == .duckdb,
                  runtime.transactionStatus == .idle, let owner = runtime.sessionId, owner != sourceSession,
                  owner != targetContext.sessionID, runtime.capabilities.contains(LogicalRelationship.duckDBLinkCapability) else { throw failure }
            let columns = try await metadata(link.target, session: owner)
            guard DuckDBCatalogAdmission.filtersMatchColumns(location.filterExpression, columns: columns,
                extended: DuckDBCatalogAdmission.supportsExact(runtime.capabilities)) else { throw failure }
            let completion = await runtime.run(catalog: .init(kind: "browse", schema: link.target.schema,
                object: link.target.name, objectKind: "table", page: 0, filterExpression: location.filterExpression))
            try requireCurrent()
            guard runtime.sessionId == owner, let result = completion?.reply, result.sessionId == owner,
                  result.type == "query.result", result.transactionStatus == .idle,
                  Self.matchesDuckDBLinkedRows(result, filters: location.filters) else { throw failure }
            _ = try await metadata(link.source, session: sourceSession)
            try requireCurrent()
            guard runtime.sessionId == owner, runtime.transactionStatus == .idle else { throw failure }
            let document = SQLDocument(title: location.reference.name, text: "Table data", profileID: location.profileID)
            document.table = location.reference
            document.tableFilterExpression = location.filterExpression
            document.attach(runtime, preserveTablePage: true)
            document.tableResult = result
            document.tableColumns = columns
            document.tableLoadedConfiguration = document.browseConfiguration
            let grid = GridDraft(reference: location.reference, result: result, metadata: columns)
            grid.policyReadOnly = true
            document.attachGrid(grid)
            document.tableNeedsExplicitLoad = false
            addDocument(document, context: selection)
        } catch {
            await runtime.shutdown()
            if error is CancellationError { throw error }
            throw failure
        }
    }

    func openDuckDBLinkEndpoint(_ relationship: LogicalRelationship, target: Bool, from document: SQLDocument) async {
        let link = target ? relationship : relationship.reversed
        guard let model = document.erDiagramModel, document.logicalRelationshipRead == nil else { return }
        let source = model.sourceState(link.source.profileID)
        let destination = model.sourceState(link.target.profileID)
        guard let origin = source.context, let endpoint = destination.context else {
            model.notice = "Connect both read-only DuckDB profiles and build their tables before opening this link."
            return
        }
        let sourceGeneration = source.generation, destinationGeneration = destination.generation
        let sourceLifetime = model.sourceBindingLifetime(link.source.profileID)
        let targetLifetime = model.sourceBindingLifetime(link.target.profileID)
        let read = LogicalRelationshipRead()
        document.logicalRelationshipRead = read
        defer { if document.logicalRelationshipRead === read { document.logicalRelationshipRead = nil } }
        func current() -> Bool {
            let source = model.sourceState(link.source.profileID)
            let destination = model.sourceState(link.target.profileID)
            return canStartOperation(document) && document.logicalRelationshipRead === read &&
                source.generation == sourceGeneration && destination.generation == destinationGeneration &&
                model.sourceBindingLifetime(link.source.profileID) == sourceLifetime &&
                model.sourceBindingLifetime(link.target.profileID) == targetLifetime &&
                !source.loading && !destination.loading &&
                erDiagramBindingIsCurrent(document, model: model, context: origin) &&
                erDiagramBindingIsCurrent(document, model: model, context: endpoint) &&
                logicalRelationships.relationship(id: relationship.id) == relationship &&
                model.relationships.contains { $0.logicalID == relationship.id && $0.validationNotice == nil }
        }
        read.stopHandler = { [weak self, weak read] in
            if let pending = read?.pending, !pending.request.finished {
                pending.request.cancelled = true
                if pending.request.submitted {
                    _ = try? await self?.cancelPostgresTypeCatalogQuery(sessionID: pending.session, queryID: pending.request.queryID)
                } else { pending.request.task?.cancel() }
            }
            read?.linkedRuntime?.cancelConnection()
            await read?.linkedRuntime?.stop()
        }
        do {
            try await openDuckDBLinkedTable(link,
                location: .init(reference: link.target.reference, profileID: link.target.profileID),
                sourceSession: origin.sessionID, sourceContext: origin, targetContext: endpoint, read: read,
                selection: capturePaneSelection(in: pane(containing: document.id)), current: current)
        } catch {
            if document.erDiagramModel === model && !read.cancelled {
                model.notice = "The original DuckDB tables or link changed. Build both profiles again."
            }
        }
    }

    private static func matchesDuckDBLinkedRows(_ result: BackendMessage, filters: [CatalogFilter]) -> Bool {
        guard let columns = result.columns, let rows = result.rows, rows.count <= 200,
              result.truncated != true, result.rowCount == Int64(rows.count), result.connected != false,
              result.duckdbSearchMatch == nil else { return false }
        let typed = result.nativeValues ?? []
        guard typed.count == rows.count else { return false }
        for filter in filters {
            let indices = columns.indices.filter { columns[$0].name.utf8.elementsEqual(filter.column.utf8) }
            guard filter.operator == "eq", indices.count == 1, let index = indices.first,
                  columns[index].engine == .duckdb, columns[index].index == index else { return false }
            for (row, cells) in zip(rows, typed) {
                guard row.count == columns.count, cells.count == columns.count,
                      DuckDBValueSearchAdmission.matches(cells[index], display: row[index],
                          type: columns[index].nativeType, filter: filter) else { return false }
            }
        }
        return true
    }
}
