import Foundation
import SwiftUI

@MainActor
final class DuckDBLogicalRestoreModel: ObservableObject, Identifiable {
    enum Status: Equatable {
        case ready, reviewing, reviewed(DuckDBLogicalRestoreReview), applying(String), saved(String), failed(String), unknown(String)
    }

    let id = UUID()
    let package: URL
    @Published private(set) var status: Status = .ready
    private let worker: BackendClient
    private var closed = false

    init(package: URL, executableURL: URL = BackendClient.bundledExecutableURL()) {
        self.package = package.resolvingSymlinksInPath().standardizedFileURL
        worker = BackendClient(executableURL: executableURL, arguments: [DuckDBLogicalRestoreProtocol.workerArgument])
    }

    var canApply: Bool {
        guard !closed, case .reviewed = status else { return false }
        return true
    }

    var isApplying: Bool {
        if case .applying = status { return true }
        return false
    }

    func review() async {
        guard !closed, status == .ready else { return }
        guard package.isFileURL, DuckDBLogicalRestoreProtocol.validPath(package.path) else {
            status = .failed("Choose a local DBeer DuckDB backup folder.")
            return
        }
        status = .reviewing
        do {
            try await worker.start()
            guard !closed else { return }
            let request = DuckDBLogicalRestoreRequest(packagePath: package.path)
            let reply = try await worker.request(BackendCommand(type: DuckDBLogicalRestoreProtocol.review, requestId: UUID().uuidString,
                duckdbLogicalRestore: request))
            guard !closed else { return }
            guard let review = reply.duckdbLogicalRestoreReview else { throw BackendTransportError(.invalidMessage) }
            status = .reviewed(review)
        } catch {
            if !closed {
                let message = (error as? BackendRemoteError)?.localizedDescription ??
                    "The dedicated DuckDB restore helper could not review this package."
                status = .failed(message)
            }
            await close()
        }
    }

    func apply(to selected: URL) async {
        guard canApply, case .reviewed(let review) = status else { return }
        let path = selected.deletingLastPathComponent().resolvingSymlinksInPath().standardizedFileURL
            .appendingPathComponent(selected.lastPathComponent).path
        guard selected.isFileURL, DuckDBLogicalRestoreProtocol.validDestination(path) else {
            status = .failed("Choose a new local DuckDB database file with a .duckdb extension.")
            await close()
            return
        }
        status = .applying(path)
        do {
            let request = DuckDBLogicalRestoreRequest(reviewId: review.id, destinationPath: path)
            _ = try await worker.request(BackendCommand(type: DuckDBLogicalRestoreProtocol.apply, requestId: UUID().uuidString,
                duckdbLogicalRestore: request))
            status = .saved(path)
        } catch let failure as BackendRemoteError {
            status = failure.reply.outcomeUnknown == true ? .unknown(path) : .failed(failure.localizedDescription)
        } catch let failure as BackendTransportError {
            status = failure.outcomeUnknown ? .unknown(path) : .failed(failure.localizedDescription)
        } catch {
            status = .failed(error.localizedDescription)
        }
        await close()
    }

    func close() async {
        closed = true
        _ = await worker.shutdown()
    }
}
