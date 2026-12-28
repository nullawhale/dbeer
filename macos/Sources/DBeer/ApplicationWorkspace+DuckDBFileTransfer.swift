import Foundation

extension ApplicationWorkspace {
    func availableDuckDBTransferPair(source: SavedConnection, target: SavedConnection) -> Bool {
        guard let a = source.duckdb?.path, let b = target.duckdb?.path else { return false }
        func resolved(_ path: String) -> String {
            URL(fileURLWithPath: path).resolvingSymlinksInPath().standardizedFileURL.path
        }
        let left = resolved(a)
        let right = resolved(b)
        guard DuckDBTransferScalars.distinctPaths(left, right) else { return false }
        let selected = Set([source.id, target.id])
        func occupied(_ service: WorkspaceModel, profileID: UUID?) -> Bool {
            guard service.connectionState != .disconnected else { return false }
            if let profileID, selected.contains(profileID) { return true }
            guard service.engine == .duckdb, let path = service.duckdb?.path else { return false }
            let active = resolved(path)
            return !DuckDBTransferScalars.distinctPaths(left, active) || !DuckDBTransferScalars.distinctPaths(right, active)
        }
        guard !services.contains(where: { occupied($0.value, profileID: $0.key) }) else { return false }
        return !documents.contains { document in
            guard let runtime = document.runtime else { return false }
            return occupied(runtime, profileID: document.profileID)
        }
    }
}
