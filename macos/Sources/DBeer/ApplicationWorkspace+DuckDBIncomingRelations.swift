import Foundation

@MainActor
struct LoadedDuckDBIncomingContext {
    let location: TableViewLocation
    let session: String
    let catalogSession: String
    let query: String
    let runtime: WorkspaceModel
    let grid: GridDraft
    let binding: ExplainProfileBinding

    func isCurrent(_ document: SQLDocument, in workspace: ApplicationWorkspace) -> Bool {
        keepsOwner(document, in: workspace) && document.grid === grid &&
            document.tableResult?.queryId == query && document.tableResult?.sessionId == session &&
            document.tableLoadedConfiguration == document.browseConfiguration &&
            !document.hasPendingBrowseChanges && !grid.resultIsStale && !grid.outcomeUnknown &&
            TableViewLocation(document) == location && document.table.map {
                ForeignKeyPickerValues.sameTable($0, location.reference)
            } == true
    }

    func keepsOwner(_ document: SQLDocument, in workspace: ApplicationWorkspace) -> Bool {
        workspace.relationshipServiceContextIsAvailable && workspace.ownedSQLContext(for: document) != nil &&
            binding.matches(workspace.library.savedConnections.first { $0.id == location.profileID }) &&
            binding.matchesRuntime(runtime) && document.profileID == location.profileID &&
            workspace.services[location.profileID]?.sessionId == catalogSession &&
            workspace.services[location.profileID]?.connectionState == .connected &&
            document.runtime === runtime && runtime.connectionState == .connected && runtime.transactionStatus == .idle &&
            runtime.sessionId == session && runtime.policy.readOnly && !document.stopRequested
    }
}

extension ApplicationWorkspace {
    func duckDBIncomingContext(_ document: SQLDocument) -> LoadedDuckDBIncomingContext? {
        guard let location = TableViewLocation(document), location.reference.kind == "table",
              let grid = document.grid,
              let runtime = document.runtime, runtime.engine == .duckdb, runtime.policy.readOnly,
              DuckDBIncomingRelationsAdmission.ownerCapabilities.isSubset(of: runtime.capabilities),
              DuckDBIncomingRelationsAdmission.supportsExact(runtime.capabilities) ||
                DuckDBCatalogAdmission.hasStablePageOrder(location.reference, columns: grid.metadata),
              let session = document.duckDBTableSession, let result = document.tableResult, result.sessionId == session,
              result.nativeValues != nil, result.truncated != true, let query = result.queryId,
              let catalogSession = services[location.profileID]?.sessionId,
              let profile = library.savedConnections.first(where: { $0.id == location.profileID }),
              let binding = ExplainProfileBinding(profile) else { return nil }
        let context = LoadedDuckDBIncomingContext(location: location, session: session, catalogSession: catalogSession,
                                                 query: query, runtime: runtime, grid: grid, binding: binding)
        return context.isCurrent(document, in: self) ? context : nil
    }

    func discoverDuckDBIncomingRows(_ document: SQLDocument) async {
        guard canStartOperation(document), document.canNavigateTable, document.incomingRelationships?.isBusy != true,
              let source = duckDBIncomingContext(document), !source.runtime.isExecuting else {
            document.tableNavigationError = "Load the read-only DuckDB parent table on its original session before finding incoming relations."
            return
        }
        let current: @MainActor () -> Bool = { [weak self, weak document] in
            guard let self, let document else { return false }
            return source.isCurrent(document, in: self)
        }
        let reader = CatalogDiscoveryReader(provider: { selector, pending, _ in
            guard current(), !pending.cancelled else { throw CancellationError() }
            pending.submitted = true
            defer { pending.finished = true }
            let reply = try await source.runtime.sendDuckDBIncomingCatalog(BackendCommand(type: "catalog",
                requestId: UUID().uuidString, sessionId: source.session, queryId: pending.queryID, catalog: selector))
            guard current(), !pending.cancelled, reply.sessionId == source.session, reply.queryId == pending.queryID else {
                throw CancellationError()
            }
            return reply
        }, isCurrent: current, cancel: { pending in
            guard pending.submitted else { return }
            Task { @MainActor in
                _ = try? await source.runtime.sendDuckDBIncomingCatalog(.cancel(sessionId: source.session, queryId: pending.queryID))
            }
        }, seconds: 30)
        let target = ERTableID(profileID: source.location.profileID, schema: source.location.reference.schema, name: source.location.reference.name)
        let model = IncomingRelationshipDiscoveryModel(target: target, reader: reader)
        document.incomingRelationships = model
        document.tableNavigationError = nil
        document.isNavigatingTable = true
        defer { document.isNavigatingTable = false }
        await withTaskCancellationHandler {
            await model.discover(duckDBSourceQueryId: source.query,
                                 exactDuckDBKeys: DuckDBIncomingRelationsAdmission.supportsExact(source.runtime.capabilities))
        } onCancel: {
            Task { @MainActor in model.stop() }
        }
    }

    func followDuckDBIncomingRelationship(_ relationship: DiscoveredTableRelationship, rowID: UUID, in document: SQLDocument) async {
        guard canStartOperation(document), document.canNavigateTable, let source = duckDBIncomingContext(document),
              !source.runtime.isExecuting, let discovery = document.incomingRelationships, !discovery.isBusy,
              discovery.reader.contextIsCurrent, relationship.target == discovery.resolvedTarget,
              discovery.relationships.contains(where: { $0.id == relationship.id && $0.key.sameMapping(as: relationship.key) }),
              let row = source.grid.rows.first(where: { $0.id == rowID }), !row.isDeleted, let original = row.original,
              !source.grid.hasInlineDraft, source.grid.pendingCount == 0 else { return }
        let inverse = relationship.inverseKey()
        document.isNavigatingTable = true
        let wasClosing = source.grid.isClosing
        source.grid.isClosing = true
        defer { document.isNavigatingTable = false; source.grid.isClosing = wasClosing }
        document.tableNavigationError = nil

        func current() -> Bool {
            guard !Task.isCancelled, source.isCurrent(document, in: self), document.incomingRelationships === discovery,
                  discovery.reader.contextIsCurrent, let stored = source.grid.rows.first(where: { $0.id == rowID }),
                  !stored.isDeleted, let storedOriginal = stored.original else { return false }
            return ForeignKeyPickerValues.sameValues(storedOriginal, original) &&
                ForeignKeyPickerValues.sameValues(stored.values, row.values)
        }

        do {
            let filter = try inverse.filters(sourceColumns: source.grid.columns, values: original)
            guard ForeignKeyPickerValues.sameValues(row.values, original) else {
                throw TableNavigationFailure("Reload the original parent-key values before opening related DuckDB rows.")
            }
            func read(_ request: CatalogRequest) async throws -> BackendMessage {
                guard current() else { throw CancellationError() }
                let query = UUID().uuidString
                let reply = try await withTaskCancellationHandler {
                    try await source.runtime.sendDuckDBIncomingCatalog(BackendCommand(type: "catalog",
                        requestId: UUID().uuidString, sessionId: source.session, queryId: query, catalog: request))
                } onCancel: {
                    Task { @MainActor in
                        _ = try? await source.runtime.sendDuckDBIncomingCatalog(.cancel(sessionId: source.session, queryId: query))
                    }
                }
                guard current(), reply.sessionId == source.session, reply.queryId == query else { throw CancellationError() }
                return reply
            }
            if DuckDBIncomingRelationsAdmission.supportsExact(source.runtime.capabilities) {
                guard let cells = row.nativeValues, cells.count == source.grid.columns.count,
                      inverse.columns.allSatisfy({ pair in
                          guard let i = source.grid.columns.firstIndex(where: { $0.name.utf8.elementsEqual(pair.source.utf8) }),
                                let kind = DuckDBCatalogAdmission.sampleValueKind(source.grid.columns[i], extended: true),
                                DuckDBCatalogAdmission.validSampleValue(cells[i], column: source.grid.columns[i], kind: kind),
                                let value = cells[i].value, let text = original[i].value else { return false }
                          return value.utf8.elementsEqual(text.utf8)
                      }) else { throw TableNavigationFailure("Reload the original DuckDB key values before opening related rows.") }
                let request = CatalogRequest(kind: DuckDBIncomingRelationsAdmission.exactKind,
                    schema: source.location.reference.schema, object: source.location.reference.name,
                    objectKind: "table", duckDBIncomingSourceQueryId: source.query)
                let fresh = try await read(request)
                let edges = try DuckDBIncomingRelationsAdmission.relationships(fresh, request: request, target: relationship.target)
                guard edges.contains(where: { $0.id == relationship.id && $0.key.sameMapping(as: relationship.key) }) else {
                    throw TableNavigationFailure("The declared DuckDB relationship changed. Refresh the incoming references.")
                }
            }
            let reply = try await read(.init(kind: "columns", schema: inverse.target.schema, object: inverse.target.name, objectKind: "table"))
            let columns = reply.catalogRecords
            let target = TableViewLocation(reference: inverse.target, profileID: source.location.profileID, filters: filter)
            guard reply.type == "query.result", reply.connected != false, reply.transactionStatus == .idle,
                  reply.truncated != true, (reply.displayNotice ?? "").isEmpty,
                  DuckDBCatalogAdmission.hasStablePageOrder(inverse.target, columns: columns),
                  DuckDBCatalogAdmission.filtersMatchColumns(target.filterExpression, columns: columns,
                      extended: DuckDBCatalogAdmission.supportsExact(source.runtime.capabilities)),
                  inverse.columns.allSatisfy({ pair in
                      guard let loaded = source.grid.columns.first(where: { $0.name.utf8.elementsEqual(pair.source.utf8) }) else { return false }
                      return columns.contains { ($0["name"] ?? "").utf8.elementsEqual(pair.target.utf8) && $0["nativeType"] == loaded.nativeType }
                  }) else { throw TableNavigationFailure("The current DuckDB child columns do not match the declared relationship. Refresh explicitly.") }
            await followTableLocation(document, from: source.location, to: target, columns: columns, retainedSession: source.session,
                                      retainedContext: { !Task.isCancelled && source.keepsOwner(document, in: self) })
        } catch {
            if current() { document.tableNavigationError = error.localizedDescription }
        }
    }
}
