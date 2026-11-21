import Foundation
import SwiftUI

@MainActor
final class DuckDBParquetPreviewModel: ObservableObject, Identifiable {
    enum State {
        case ready, loading, result(DuckDBParquetPreview), failed(String)
    }

    let id = UUID()
    let file: URL
    private let worker: DuckDBParquetWorker
    private let lease: DuckDBAgentFileLease
    @Published private(set) var state: State = .ready

    init(file: URL, lease: DuckDBAgentFileLease, worker: DuckDBParquetWorker = DuckDBParquetWorker()) {
        self.file = file
        self.lease = lease
        self.worker = worker
    }

    var isWorking: Bool {
        switch state {
        case .ready, .loading: true
        case .result, .failed: false
        }
    }

    func load() async {
        guard case .ready = state else { return }
        state = .loading
        do { state = .result(try await worker.preview(path: file.path, identity: lease.identity)) }
        catch { state = .failed(error.localizedDescription) }
    }

    func stop() async {
        if case .ready = state { state = .failed("The Parquet preview was stopped.") }
        await worker.stop()
    }
}
