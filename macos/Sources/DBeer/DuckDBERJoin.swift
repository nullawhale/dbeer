import Foundation

enum DuckDBERJoin {
    static func supports(_ type: String) -> Bool {
        DuckDBCatalogAdmission.filterOperators(for: type, extended: true).contains("eq")
    }

    static func exactTypes(_ key: TableForeignKey, source: [ERColumn], target: [ERColumn]) -> [String]? {
        guard key.isValid else { return nil }
        var types: [String] = []
        for pair in key.columns {
            let left = source.filter { $0.name.utf8.elementsEqual(pair.source.utf8) }
            let right = target.filter { $0.name.utf8.elementsEqual(pair.target.utf8) }
            guard left.count == 1, right.count == 1, let a = left.first, let b = right.first,
                  a.nativeType.utf8.elementsEqual(b.nativeType.utf8),
                  supports(a.nativeType) else { return nil }
            types.append(a.nativeType)
        }
        return types
    }

    static func sql(_ key: TableForeignKey, types: [String], sourceName: String, targetName: String, sourceFirst: Bool) throws -> String {
        guard key.isValid, types.count == key.columns.count, types.allSatisfy(supports) else {
            throw ERDiagramFailure("The ordered DuckDB JOIN key could not be verified.")
        }
        let left = sourceFirst ? (sourceName, "\"source_row\"") : (targetName, "\"target_row\"")
        let right = sourceFirst ? (targetName, "\"target_row\"") : (sourceName, "\"source_row\"")
        let predicates = zip(key.columns, types).map { pair, type in
            let collation = type == "VARCHAR" ? " COLLATE \"binary\"" : ""
            let source = "\"source_row\"." + DuckDBCatalogAdmission.quote(pair.source) + collation
            let target = "\"target_row\"." + DuckDBCatalogAdmission.quote(pair.target) + collation
            return source + " = " + target
        }.joined(separator: "\n   AND ")
        return """
        SELECT *
        FROM \(left.0) AS \(left.1)
        JOIN \(right.0) AS \(right.1)
          ON \(predicates)
        LIMIT 200;
        """
    }
}

extension ApplicationWorkspace {
    func canOpenDuckDBERJoin(_ document: SQLDocument, edge: ERRelationship) -> Bool {
        duckDBERJoinFacts(document, edge: edge) != nil
    }

    @discardableResult
    func openDuckDBERJoin(_ document: SQLDocument, edge: ERRelationship) async -> SQLDocument? {
        guard let model = document.erDiagramModel, let facts = duckDBERJoinFacts(document, edge: edge) else { return nil }
        let context = facts.context
        let generation = model.sourceState(context.profileID).generation
        let sourceFirst = model.stored.selected != edge.target || edge.source == edge.target
        let placement = capturePaneSelection(in: pane(containing: document.id))

        func current() -> Bool {
            guard !Task.isCancelled, document.erDiagramModel === model,
                  model.sourceState(context.profileID).generation == generation,
                  let latest = duckDBERJoinFacts(document, edge: edge) else { return false }
            return latest.context == context && latest.types == facts.types
        }
        do {
            let sql = try await checkedDuckDBJoin(edge, context: context, expected: facts.types, sourceFirst: sourceFirst, current: current)
            guard current() else { return nil }
            return addDocument(SQLDocument(title: "JOIN SQL", text: sql, profileID: context.profileID), context: placement)
        } catch is CancellationError {
            return nil
        } catch {
            if current() { model.notice = error.localizedDescription }
            return nil
        }
    }

    func canDraftDuckDBLink(_ link: LogicalRelationship) -> Bool {
        canManageWorkspace && link.isValid && !link.isCrossProfile && link.source.engine == .duckdb &&
            logicalRelationships.relationship(id: link.id) == link && logicalRelationshipProfilesMatch(link) &&
            canStartERSource(link.source.profileID) && logicalMetadataContext(link.source) != nil &&
            link.columns.allSatisfy { DuckDBERJoin.supports($0.sourceType) }
    }

    @discardableResult
    func draftDuckDBLink(_ link: LogicalRelationship) async throws -> SQLDocument {
        guard canDraftDuckDBLink(link), let context = logicalMetadataContext(link.source) else {
            throw LogicalRelationshipError.metadata("Connect the original DuckDB profile and validate this link before drafting a JOIN.")
        }
        let edge = ERRelationship(source: link.source.tableID, key: link.key, logicalID: link.id,
                                  targetProfileID: link.target.profileID)
        let placement = capturePaneSelection()
        func current() -> Bool {
            !Task.isCancelled && canDraftDuckDBLink(link) && logicalMetadataContext(link.source) == context
        }
        let sql = try await checkedDuckDBJoin(edge, context: context, expected: link.columns.map(\.sourceType),
                                            sourceFirst: true, current: current)
        guard current() else { throw CancellationError() }
        return addDocument(SQLDocument(title: "JOIN SQL", text: sql, profileID: context.profileID), context: placement)
    }

    private func checkedDuckDBJoin(_ edge: ERRelationship, context: ERDiagramLoadContext, expected: [String],
                                    sourceFirst: Bool, current: @MainActor () -> Bool) async throws -> String {
        guard edge.source.profileID == context.profileID, edge.target.profileID == context.profileID,
              context.engine == .duckdb, edge.isValid else { throw LogicalRelationshipError.invalid }
        func read(_ kind: String, table: ERTableID) async throws -> BackendMessage {
            guard current() else { throw CancellationError() }
            let request = CatalogMetadataRequest()
            let reply = try await catalog(.init(kind: kind, schema: table.schema, object: table.name, objectKind: "table"),
                profileID: context.profileID, connectedSessionID: context.sessionID, metadataRequest: request)
            guard current(), reply.sessionId == context.sessionID, reply.queryId == request.queryID else { throw CancellationError() }
            guard ERDiagramMetadata.notice(reply) == nil else {
                throw ERDiagramFailure("JOIN metadata is incomplete. Refresh and validate the relationship again.")
            }
            return reply
        }
        func name(_ table: ERTableID) async throws -> String {
            let reply = try await read("name", table: table)
            guard let name = DuckDBCatalogAdmission.generatedText(kind: "name", schema: table.schema, object: table.name, reply: reply) else {
                throw ERDiagramFailure("The helper did not confirm the exact DuckDB table name.")
            }
            return name
        }

        let source = try ERDiagramMetadata.columns(await read("columns", table: edge.source))
        let target = edge.source == edge.target ? source : try ERDiagramMetadata.columns(await read("columns", table: edge.target))
        guard DuckDBERJoin.exactTypes(edge.key, source: source, target: target) == expected else {
            throw ERDiagramFailure("The mapped DuckDB columns have changed. Refresh and validate the relationship again.")
        }
        if edge.kind == .declared {
            let keys = try TableForeignKey.parse(await read("foreignKeys", table: edge.source))
            guard keys.contains(where: { $0.sameMapping(as: edge.key) }) else {
                throw ERDiagramFailure("The declared DuckDB relationship has changed. Refresh and validate the relationship again.")
            }
        }
        let sourceName = try await name(edge.source)
        let targetName = edge.source == edge.target ? sourceName : try await name(edge.target)
        guard current() else { throw CancellationError() }
        return try DuckDBERJoin.sql(edge.key, types: expected, sourceName: sourceName, targetName: targetName, sourceFirst: sourceFirst)
    }

    private func duckDBERJoinFacts(_ document: SQLDocument, edge: ERRelationship) -> (context: ERDiagramLoadContext, types: [String])? {
        guard canStartOperation(document), let model = document.erDiagramModel, edge.source.profileID == edge.target.profileID,
              canStartERSource(edge.source.profileID), model.stored.tables.contains(edge.source), model.stored.tables.contains(edge.target),
              let context = model.sourceState(edge.source.profileID).context, context.engine == .duckdb,
              !model.sourceState(edge.source.profileID).loading,
              erDiagramBindingIsCurrent(document, model: model, context: context),
              let profile = library.savedConnections.first(where: { $0.id == context.profileID }),
              DuckDBSchemaComparisonAdmission.ordinary(profile.settings(password: "")),
              let source = model.metadata[edge.source], source.columnState.isAvailable,
              let target = model.metadata[edge.target], target.columnState.isAvailable,
              model.relationships.contains(where: {
                  $0.id == edge.id && $0.source == edge.source && $0.target == edge.target &&
                      $0.validationNotice == nil && $0.key.sameMapping(as: edge.key)
              }),
              let types = DuckDBERJoin.exactTypes(edge.key, source: source.columns, target: target.columns) else { return nil }
        return (context, types)
    }
}
