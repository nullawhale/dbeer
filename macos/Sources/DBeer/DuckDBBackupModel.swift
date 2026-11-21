import Foundation
import SwiftUI

struct DuckDBBackupRequest: Codable, Equatable, Sendable {
    static let capability = "duckdbPhysicalBackupV1"
    let path: String

    var valid: Bool {
        path.hasPrefix("/") && !path.hasPrefix("//") && path.utf8.count <= 32_768 &&
            !path.contains("\0") && path != "/"
    }
}

@MainActor
final class DuckDBBackupModel: ObservableObject, Identifiable {
    enum Status: Equatable {
        case ready, copying, stopping, saved, failed(String)
    }

    let id = UUID()
    let source: String
    let destination: String
    @Published private(set) var status: Status = .ready
    private let runtime: WorkspaceModel
    private let sourceIsCurrent: @MainActor () -> Bool

    init(source: String, destination: String, runtime: WorkspaceModel, sourceIsCurrent: @escaping @MainActor () -> Bool) {
        self.source = source
        self.destination = destination
        self.runtime = runtime
        self.sourceIsCurrent = sourceIsCurrent
    }

    var working: Bool { status == .ready || status == .copying || status == .stopping }

    func start() async {
        guard status == .ready else { return }
        let request = DuckDBBackupRequest(path: destination)
        guard request.valid, runtime.canBackUpDuckDB, sourceIsCurrent() else {
            status = .failed("The selected DuckDB connection or destination is unavailable.")
            return
        }
        status = .copying
        let completion = await runtime.run(backup: request)
        if completion?.reply?.type == "duckdb.backup.result" {
            status = .saved
            return
        }
        let failure = completion?.failure ?? runtime.queryFailure
        if failure?.outcomeUnknown == true {
            status = .failed("Backup publication could not be verified. Inspect the destination before trying again.")
        } else {
            status = .failed(failure?.message ?? "The DuckDB backup could not be started.")
        }
    }

    func stop() async {
        guard status == .copying else { return }
        status = .stopping
        await runtime.stop()
    }
}
