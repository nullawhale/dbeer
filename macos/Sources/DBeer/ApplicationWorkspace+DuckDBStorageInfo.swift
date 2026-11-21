import Foundation

extension ApplicationWorkspace {
    func canInspectDuckDBStorage(_ node: CatalogNode) -> Bool {
        guard node.engine == .duckdb, node.kind == .object, node.objectKind == "table",
              let sessionID = node.duckDBStorageOwnerID, let service = services[node.profileID],
              service.sessionId == sessionID, service.connectionState == .connected, service.transactionStatus == .idle,
              DuckDBStorageInfoAdmission.ownerCapabilities.isSubset(of: service.capabilities),
              let profile = library.savedConnections.first(where: { $0.id == node.profileID }),
              profile.engine == .duckdb, profile.policy.readOnly, profile.duckdb?.reviewedWrites != true,
              let path = profile.duckdb?.path, service.duckdb?.path.utf8.elementsEqual(path.utf8) == true else { return false }
        return true
    }

    func inspectDuckDBStorage(_ node: CatalogNode) async {
        guard canInspectDuckDBStorage(node), let sessionID = node.duckDBStorageOwnerID else { return }
        dismissPostgresTypeInspection()
        let opened = CatalogInspection(title: "Storage · \(node.schema).\(node.name)", showsStorageInfo: true)
        inspection = opened
        defer {
            if inspection?.id == opened.id { inspection?.isLoading = false }
        }
        do {
            let request = CatalogRequest(kind: DuckDBStorageInfoAdmission.kind, schema: node.schema,
                object: node.name, objectKind: "table")
            let reply = try await catalog(request, profileID: node.profileID, connectedSessionID: sessionID)
            guard inspection?.id == opened.id else { return }
            guard !Task.isCancelled, canInspectDuckDBStorage(node), reply.sessionId == sessionID else {
                inspection?.error = "The selected DuckDB table owner changed. Reopen it from the current catalog."
                return
            }
            inspection?.structure = reply
        } catch {
            if inspection?.id == opened.id { inspection?.error = error.localizedDescription }
        }
    }
}
