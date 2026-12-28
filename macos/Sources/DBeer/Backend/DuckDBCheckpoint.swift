import Foundation

struct DuckDBCheckpoint: Codable, Equatable, Sendable {
    static let capability = "duckdbCheckpointV1"
    static let preview = "duckdb.checkpoint.preview"
    static let apply = "duckdb.checkpoint.apply"
    static let previewResult = preview + ".result"
    static let applyResult = apply + ".result"

    var reviewId: String
    var catalog: String
    var fileBytes: Int64
    var walBytes: Int64
    var afterFileBytes: Int64?
    var afterWALBytes: Int64?

    func valid(for type: String) -> Bool {
        guard DataTransferRequest.validDigest(reviewId), DataTransferColumn.validName(catalog),
              fileBytes > 0, walBytes > 0 else { return false }
        if type == Self.previewResult { return afterFileBytes == nil && afterWALBytes == nil }
        return type == Self.applyResult && (afterFileBytes ?? 0) > 0 && afterWALBytes == 0
    }

    var operation: OperationRequest { OperationRequest(type: Self.apply, duckdbCheckpointReview: reviewId) }

    var confirmation: String {
        """
        CHECKPOINT;

        Write the committed changes in the write-ahead log to the entire DuckDB database “\(catalog)”.
        Database file · \(fileBytes) bytes
        Write-ahead log · \(walBytes) bytes

        This operation cannot be rolled back. Close other sessions on this file before continuing.
        """
    }

    func matches(_ preview: Self) -> Bool {
        valid(for: Self.applyResult) && preview.valid(for: Self.previewResult) &&
            reviewId == preview.reviewId && catalog.utf8.elementsEqual(preview.catalog.utf8) &&
            fileBytes == preview.fileBytes && walBytes == preview.walBytes
    }
}

enum DuckDBCheckpointAction {
    case preview
    case apply(String)

    func command(session: String, query: String, authorization: String? = nil) -> BackendCommand {
        switch self {
        case .preview:
            return BackendCommand(type: DuckDBCheckpoint.preview, requestId: UUID().uuidString, sessionId: session, queryId: query)
        case .apply(let review):
            return BackendCommand(type: DuckDBCheckpoint.apply, requestId: UUID().uuidString, sessionId: session,
                                  queryId: query, authorization: authorization, duckdbCheckpointReview: review)
        }
    }
}

extension BackendCommand {
    var isCheckpointCommand: Bool { type == DuckDBCheckpoint.preview || type == DuckDBCheckpoint.apply }
    var hasCheckpointIntent: Bool {
        isCheckpointCommand || duckdbCheckpointReview != nil ||
            operations?.contains { $0.type == DuckDBCheckpoint.apply || $0.duckdbCheckpointReview != nil } == true
    }
}

// One review per managed file owner. Consume grants before writing a command
// and retain only the original observation while awaiting its exact receipt.
struct DuckDBCheckpointLedger {
    private var reviews = [String: DuckDBCheckpoint]()
    private var grants = [String: String]()
    private var applying = [String: DuckDBCheckpoint]()

    mutating func retire(_ session: String) {
        reviews.removeValue(forKey: session)
        grants.removeValue(forKey: session)
    }

    mutating func submit(_ command: BackendCommand) throws {
        guard let session = command.sessionId, let query = command.queryId, BackendMessage.validID(query) else {
            throw BackendRequestError.invalidCommand
        }
        let expected = BackendCommand(type: command.type, requestId: command.requestId, sessionId: session, queryId: query)
        switch command.type {
        case DuckDBCheckpoint.preview:
            guard command == expected else { throw BackendRequestError.invalidCommand }
            retire(session)
        case "operation.assess":
            guard let review = reviews[session],
                  command == BackendCommand(type: command.type, requestId: command.requestId, sessionId: session,
                    queryId: query, operations: [review.operation]) else { throw BackendRequestError.invalidCommand }
            grants.removeValue(forKey: session)
        case DuckDBCheckpoint.apply:
            guard let review = reviews[session], let authorization = grants[session],
                  command == BackendCommand(type: command.type, requestId: command.requestId, sessionId: session,
                    queryId: query, authorization: authorization, duckdbCheckpointReview: review.reviewId) else {
                throw BackendRequestError.invalidCommand
            }
            applying[command.requestId] = review
            retire(session)
        default:
            throw BackendRequestError.invalidCommand
        }
    }

    mutating func receive(_ reply: BackendMessage, for command: BackendCommand, started: Bool) throws {
        guard let session = command.sessionId, reply.sessionId == session, command.queryId == reply.queryId,
              command.requestId == reply.requestId else { throw BackendTransportError(.invalidMessage) }
        let original = applying.removeValue(forKey: command.requestId)
        if reply.type == "error" {
            retire(session)
            if command.type == DuckDBCheckpoint.apply {
                guard reply.outcomeUnknown == true ? reply.connected == false && reply.sqlNotExecuted != true :
                    reply.sqlNotExecuted == true else { throw BackendTransportError(.invalidMessage, outcomeUnknown: true) }
            }
            return
        }
        guard reply.type == command.terminalType else { throw BackendTransportError(.invalidMessage) }
        switch command.type {
        case DuckDBCheckpoint.preview:
            guard started, let preview = reply.duckdbCheckpoint, preview.valid(for: reply.type) else {
                throw BackendTransportError(.invalidMessage)
            }
            reviews[session] = preview
        case "operation.assess":
            guard let review = reviews[session], command.operations == [review.operation],
                  let assessment = reply.assessment, assessment.valid, !assessment.policy.readOnly,
                  assessment.decision == "confirm", assessment.operations == [.init(kind: "write", statements: [])],
                  let grant = assessment.authorization, DataTransferRequest.validDigest(grant) else {
                throw BackendTransportError(.invalidMessage)
            }
            grants[session] = grant
        case DuckDBCheckpoint.apply:
            guard started, let original, reply.duckdbCheckpoint?.matches(original) == true else {
                throw BackendTransportError(.invalidMessage, outcomeUnknown: true)
            }
        default:
            throw BackendTransportError(.invalidMessage)
        }
    }
}
