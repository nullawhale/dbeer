import Foundation
import SwiftUI

enum DuckDBBackupKind: String, Sendable {
    case file = "duckdb.backup"
    case logical = "duckdb.logicalBackup"

    var capability: String {
        switch self {
        case .file: DuckDBBackupRequest.capability
        case .logical: "duckdbLogicalBackupV1"
        }
    }

    var terminal: String { rawValue + ".result" }
}

struct DuckDBBackupRequest: Codable, Equatable, Sendable {
    static let capability = "duckdbPhysicalBackupV1"
    let path: String

    var valid: Bool {
        path.hasPrefix("/") && !path.hasPrefix("//") && path.utf8.count <= 32_768 &&
            !path.contains("\0") && path != "/"
    }

    func valid(for kind: DuckDBBackupKind) -> Bool {
        guard valid else { return false }
        if kind == .file { return true }
        return path.split(separator: "/", omittingEmptySubsequences: false).dropFirst().allSatisfy {
            !$0.isEmpty && $0 != "." && $0 != ".."
        }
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
    let kind: DuckDBBackupKind
    @Published private(set) var status: Status = .ready
    private let runtime: WorkspaceModel
    private let sourceIsCurrent: @MainActor () -> Bool

    init(source: String, destination: String, runtime: WorkspaceModel, kind: DuckDBBackupKind = .file,
         sourceIsCurrent: @escaping @MainActor () -> Bool) {
        self.source = source
        self.destination = destination
        self.runtime = runtime
        self.kind = kind
        self.sourceIsCurrent = sourceIsCurrent
    }

    var working: Bool { status == .ready || status == .copying || status == .stopping }

    func start() async {
        guard status == .ready else { return }
        let request = DuckDBBackupRequest(path: destination)
        guard request.valid(for: kind), runtime.canBackUpDuckDB(kind), sourceIsCurrent() else {
            status = .failed("The selected DuckDB connection or destination is unavailable.")
            return
        }
        status = .copying
        let completion = await runtime.run(backup: request, backupKind: kind)
        if completion?.reply?.type == kind.terminal {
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
