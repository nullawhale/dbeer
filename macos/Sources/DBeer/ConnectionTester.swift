import Combine
import Foundation

/// A disposable helper keeps draft checks independent of workspace sessions and
/// credential persistence. Its shutdown also bounds cancellation of a stalled open.
@MainActor
final class ConnectionTester: ObservableObject {
    enum State: Equatable {
        case idle, testing, cancelling, succeeded, cancelled, failed(String), outcomeUnknown
    }

    @Published private(set) var state: State = .idle
    private(set) var isCreatingDuckDB = false
    private let helperFactory: () -> BackendClient
    private var client: BackendClient?
    private var sshProfileId: String?
    private var cancellationRequested = false

    init(helperFactory: @escaping () -> BackendClient = { BackendClient() }) {
        self.helperFactory = helperFactory
    }

    var isTesting: Bool { state == .testing || state == .cancelling }

    func reset() {
        if !isTesting { state = .idle }
    }

    func cancel() {
        guard isTesting else { return }
        cancellationRequested = true
        state = .cancelling
        if let sshProfileId { SSHConnectionReview.cancel(profileId: sshProfileId) }
        if let client { Task { _ = await client.shutdown() } }
    }

    func test(_ settings: ConnectionSettings) async {
        guard !isTesting else { return }
        isCreatingDuckDB = false
        guard settings.hasValidNativeFields else {
            state = .failed("Enter valid connection settings before testing.")
            return
        }
        var settings = settings
        // SSH reviews and tunnels must not share an identity with live profiles.
        settings.ssh?.profileId = UUID().uuidString
        sshProfileId = settings.ssh?.profileId
        cancellationRequested = false
        state = .testing
        let client = helperFactory()
        self.client = client
        var outcome: State = .succeeded
        do {
            try await client.start()
            try checkCancellation()
            try await SSHConnectionReview.prepare(settings, client: client)
            try checkCancellation()
            let reply = try await client.request(.connect(settings))
            guard let sessionId = reply.sessionId else { throw BackendTransportError(.invalidMessage) }
            // Close even a session that arrived after the user cancelled.
            _ = try await client.request(.disconnect(sessionId: sessionId))
            try checkCancellation()
        } catch is CancellationError {
            outcome = .cancelled
        } catch {
            outcome = .failed(error.localizedDescription)
        }
        _ = await client.shutdown()
        self.client = nil
        sshProfileId = nil
        state = cancellationRequested || Task.isCancelled ? .cancelled : outcome
    }

    func createDatabase(_ settings: ConnectionSettings) async {
        guard !isTesting, settings.engine == .sqlite, settings.hasValidNativeFields else { return }
        isCreatingDuckDB = false
        cancellationRequested = false
        state = .testing
        let client = helperFactory()
        self.client = client
        var outcome: State = .succeeded
        do {
            try await client.start()
            try checkCancellation()
            _ = try await client.request(.sqliteCreate(settings))
            try checkCancellation()
        } catch is CancellationError { outcome = .cancelled }
        catch { outcome = .failed(error.localizedDescription) }
        _ = await client.shutdown()
        self.client = nil
        state = cancellationRequested || Task.isCancelled ? .cancelled : outcome
    }

    /// Only an acknowledged creation can replace the editor's current selection.
    func createDuckDBDatabase(at path: String) async -> String? {
        guard !isTesting else { return nil }
        isCreatingDuckDB = true
        let settings = ConnectionSettings(host: "", port: 0, database: "", user: "", password: "",
                                          sslMode: "disable", engine: .duckdb,
                                          policy: .init(readOnly: true), duckdb: .init(path: path))
        guard settings.hasValidNativeFields else {
            state = .failed("Choose a valid local path for the new DuckDB file.")
            return nil
        }
        guard !Task.isCancelled else {
            state = .cancelled
            return nil
        }
        cancellationRequested = false
        state = .testing
        let client = helperFactory()
        self.client = client
        let outcome: State
        do {
            try await client.start()
            try checkCancellation()
            _ = try await client.request(.duckDBCreate(settings))
            outcome = .succeeded
        } catch let error as BackendRemoteError {
            if error.reply.outcomeUnknown == true { outcome = .outcomeUnknown }
            else if error.reply.category == "cancelled" { outcome = .cancelled }
            else { outcome = .failed(error.localizedDescription) }
        } catch let error as BackendTransportError where error.outcomeUnknown {
            outcome = .outcomeUnknown
        } catch {
            if error is CancellationError || (error as? BackendRequestError) == .cancelledBeforeDispatch ||
                cancellationRequested || Task.isCancelled {
                outcome = .cancelled
            } else { outcome = .failed(error.localizedDescription) }
        }
        _ = await client.shutdown()
        self.client = nil
        state = outcome
        return outcome == .succeeded ? path : nil
    }

    private func checkCancellation() throws {
        if cancellationRequested { throw CancellationError() }
        try Task.checkCancellation()
    }
}
