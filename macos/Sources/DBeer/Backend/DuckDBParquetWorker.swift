import Darwin
import Foundation

struct DuckDBParquetPreview: Decodable, Sendable {
    let type: String
    let requestId: String
    let columns: [ResultColumn]
    let rows: [[String?]]
    let nativeValues: [[NativeValue]]
    let hasMore: Bool

    static func decode(_ frame: Data, requestID: String) throws -> Self {
        guard let fields = try JSONSerialization.jsonObject(with: frame) as? [String: Any] else {
            throw BackendTransportError(.invalidMessage)
        }
        if fields["type"] as? String == "error" {
            let error = try NDJSONFramer.decode(frame)
            guard error.requestId == requestID, error.sessionId == nil, error.queryId == nil,
                  error.connected == false, error.outcomeUnknown == false else {
                throw BackendTransportError(.invalidMessage)
            }
            throw BackendRemoteError(reply: error)
        }
        guard Set(fields.keys) == ["type", "requestId", "columns", "rows", "nativeValues", "hasMore"],
              let result = try? JSONDecoder().decode(Self.self, from: frame), result.type == "duckdb.parquetPreview.result",
              result.requestId == requestID, (1...32).contains(result.columns.count), result.rows.count <= 100,
              !result.hasMore || result.rows.count == 100,
              result.columns.enumerated().allSatisfy({ index, column in
                  column.index == index && column.engine == .duckdb && !column.name.isEmpty && !column.name.contains("\0") &&
                  !column.nativeType.isEmpty && !column.nativeType.contains("\0") &&
                  (column.encoding == nil || column.encoding == "base64")
              }), NativeValue.validMatrix(result.nativeValues, rows: result.rows.count, columns: result.columns.count),
              zip(result.rows, result.nativeValues).allSatisfy({ row, typed in
                  row.count == result.columns.count && zip(row, typed).allSatisfy { ($0.0 == nil) == ($0.1.kind == "null") }
              }) else { throw BackendTransportError(.invalidMessage) }
        return result
    }
}

actor DuckDBParquetWorker {
    enum Interruption: LocalizedError, Sendable, Equatable {
        case cancelled, deadline

        var errorDescription: String? {
            switch self {
            case .cancelled: "The Parquet preview was stopped."
            case .deadline: "The Parquet preview timed out."
            }
        }
    }

    private struct Request: Encodable {
        struct Selection: Encodable {
            let path: String
            let fileIdentity: DuckDBAgentFileIdentity
        }

        let type = "duckdb.parquetPreview"
        let requestId: String
        let protocolVersion = BackendProtocol.version
        let duckdbParquetPreview: Selection
    }

    private let executable: URL
    private let arguments: [String]
    private let timeout: Duration
    private var process: Process?
    private var interruption: Interruption?

    init(executable: URL = BackendClient.bundledExecutableURL(), arguments: [String] = ["--duckdb-parquet-preview-worker"],
         timeout: Duration = .seconds(15)) {
        self.executable = executable
        self.arguments = arguments
        self.timeout = timeout
    }

    func preview(path: String, identity: DuckDBAgentFileIdentity) async throws -> DuckDBParquetPreview {
        guard process == nil else { throw BackendTransportError(.alreadyStarted) }
        guard LocalDatabaseFileSettings(path: path).isValid, identity.isValid else {
            throw BackendRequestError.invalidCommand
        }
        guard FileManager.default.isExecutableFile(atPath: executable.path) else {
            throw BackendTransportError(.missingExecutable)
        }
        return try await withTaskCancellationHandler {
            try Task.checkCancellation()
            return try await run(path: path, identity: identity)
        } onCancel: {
            Task { await self.stop() }
        }
    }

    func stop(_ reason: Interruption = .cancelled) async {
        guard let child = process, child.isRunning else { return }
        if interruption == nil { interruption = reason }
        child.terminate()
        try? await Task.sleep(for: .milliseconds(350))
        if process === child, child.isRunning { _ = Darwin.kill(child.processIdentifier, SIGKILL) }
    }

    private func run(path: String, identity: DuckDBAgentFileIdentity) async throws -> DuckDBParquetPreview {
        let request = Request(requestId: UUID().uuidString, duckdbParquetPreview: .init(path: path, fileIdentity: identity))
        var encoded = try JSONEncoder().encode(request)
        encoded.append(0x0a)
        let bytes = encoded
        let directory = FileManager.default.temporaryDirectory.appendingPathComponent("dbeer-parquet-" + UUID().uuidString)
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: false, attributes: [.posixPermissions: 0o700])
        defer { try? FileManager.default.removeItem(at: directory) }
        let child = Process()
        let input = Pipe(), output = Pipe()
        child.executableURL = executable
        child.arguments = arguments
        child.environment = ProcessInfo.processInfo.environment.merging(["TMPDIR": directory.path]) { _, value in value }
        child.standardInput = input
        child.standardOutput = output
        child.standardError = FileHandle.nullDevice
        try child.run()
        try? input.fileHandleForReading.close()
        try? output.fileHandleForWriting.close()
        process = child
        interruption = nil
        let watchdog = Task { [timeout] in
            do { try await Task.sleep(for: timeout) } catch { return }
            await stop(.deadline)
        }
        defer { watchdog.cancel(); process = nil }
        do {
            let frame = try await Self.exchange(bytes, child: child, writer: input.fileHandleForWriting, reader: output.fileHandleForReading)
            if let interruption { throw interruption }
            return try DuckDBParquetPreview.decode(frame, requestID: request.requestId)
        } catch {
            if let interruption { throw interruption }
            throw error
        }
    }

    nonisolated private static func exchange(_ bytes: Data, child: Process, writer: FileHandle, reader: FileHandle) async throws -> Data {
        try await withCheckedThrowingContinuation { continuation in
            DispatchQueue(label: "dbeer.parquet.preview", qos: .userInitiated).async {
                defer { try? writer.close(); try? reader.close() }
                do {
                    _ = fcntl(writer.fileDescriptor, F_SETNOSIGPIPE, 1)
                    try writer.write(contentsOf: bytes)
                    try writer.close()
                    var framer = NDJSONFramer(maxFrameBytes: 2 * 1_024 * 1_024)
                    var response: Data?
                    while let chunk = try reader.read(upToCount: 32_768), !chunk.isEmpty {
                        for frame in try framer.append(chunk) {
                            guard response == nil else { throw BackendTransportError(.invalidMessage) }
                            response = frame
                        }
                    }
                    try framer.finish()
                    child.waitUntilExit()
                    guard child.terminationStatus == 0, let response else { throw BackendTransportError(.unexpectedEOF) }
                    continuation.resume(returning: response)
                } catch {
                    if child.isRunning { _ = Darwin.kill(child.processIdentifier, SIGKILL) }
                    child.waitUntilExit()
                    continuation.resume(throwing: error)
                }
            }
        }
    }
}
