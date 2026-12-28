import Foundation

extension ApplicationWorkspace {
    func canCheckpointDuckDB(_ profile: SavedConnection) -> Bool {
        guard canManageWorkspace, profile.engine == .duckdb, !profile.policy.readOnly,
              profile.duckdb?.reviewedWrites == true, let path = profile.duckdb?.path,
              let saved = library.savedConnections.first(where: { $0.id == profile.id }), saved == profile,
              saved.duckdb?.path.utf8.elementsEqual(path.utf8) == true,
              let service = services[profile.id], service.activeConnectionId == profile.id,
              service.canCheckpointDuckDB, service.policy == profile.policy,
              service.duckdb?.path.utf8.elementsEqual(path.utf8) == true else { return false }
        return true
    }

    @discardableResult
    func reviewDuckDBCheckpoint(_ profile: SavedConnection) async -> DuckDBCheckpoint? {
        guard canCheckpointDuckDB(profile), let owner = services[profile.id], let session = owner.sessionId else { return nil }
        func current() -> Bool {
            !Task.isCancelled && services[profile.id] === owner && owner.sessionId == session && canCheckpointDuckDB(profile)
        }
        func notify(_ message: String) {
            notifications.post(message, source: "DuckDB Storage", connection: .init(profile))
        }
        let unavailable = "Checkpoint requires the original idle connection. Close other sessions on this file and review storage again."
        let observed = await owner.run(checkpoint: .preview)
        guard let review = observed?.reply?.duckdbCheckpoint, review.valid(for: DuckDBCheckpoint.previewResult),
              observed?.reply?.sessionId == session, current() else {
            notify(observed?.failure?.message ?? unavailable)
            return nil
        }
        do {
            let client = try await ensureHelper()
            guard current() else { notify(unavailable); return nil }
            guard let authorization = try await authorizeOperations([review.operation], sessionID: session, profile: profile,
                client: client, generatedPreview: review.confirmation, forceConfirmation: true) else { return nil }
            guard current() else { notify(unavailable); return nil }
            let result = await owner.run(authorization: authorization, checkpoint: .apply(review.reviewId))
            guard let receipt = result?.reply?.duckdbCheckpoint, receipt.matches(review),
                  result?.reply?.sessionId == session, let fileBytes = receipt.afterFileBytes else {
                if result?.failure?.outcomeUnknown == true {
                    notify("Checkpoint outcome is unknown. Reconnect and inspect storage before continuing.")
                } else {
                    notify(result?.failure?.message ?? unavailable)
                }
                return nil
            }
            notify("Checkpoint complete. Database file · \(fileBytes) bytes. Write-ahead log · \(review.walBytes) → 0 bytes.")
            return receipt
        } catch {
            notify(error.localizedDescription)
            return nil
        }
    }
}
