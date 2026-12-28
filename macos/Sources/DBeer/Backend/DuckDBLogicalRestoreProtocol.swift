import Foundation

enum DuckDBLogicalRestoreProtocol {
    static let workerArgument = "--duckdb-logical-restore-worker"
    static let capability = "duckdbLogicalRestoreV1"
    static let review = "duckdb.logicalRestore.review"
    static let apply = "duckdb.logicalRestore.apply"
    static let reviewResult = review + ".result"
    static let applyResult = apply + ".result"

    static func isRestoreCommand(_ type: String) -> Bool { type == review || type == apply }

    static func validPath(_ path: String) -> Bool {
        DuckDBBackupRequest(path: path).valid(for: .logical)
    }

    static func validDestination(_ path: String) -> Bool {
        validPath(path) && !path.contains("?") && !path.contains("#") &&
            URL(fileURLWithPath: path).pathExtension == "duckdb" &&
            URL(fileURLWithPath: path).lastPathComponent != ".duckdb"
    }

    static func validDigest(_ value: String) -> Bool {
        value.utf8.count == 64 && value.utf8.allSatisfy { (48...57).contains($0) || (97...102).contains($0) }
    }
}

struct DuckDBLogicalRestoreRequest: Codable, Equatable, Sendable {
    var packagePath: String?
    var reviewId: String?
    var destinationPath: String?

    func valid(for type: String) -> Bool {
        switch type {
        case DuckDBLogicalRestoreProtocol.review:
            return packagePath.map(DuckDBLogicalRestoreProtocol.validPath) == true && reviewId == nil && destinationPath == nil
        case DuckDBLogicalRestoreProtocol.apply:
            return packagePath == nil && reviewId.map(DuckDBLogicalRestoreProtocol.validDigest) == true &&
                destinationPath.map(DuckDBLogicalRestoreProtocol.validDestination) == true
        default:
            return false
        }
    }
}

struct DuckDBLogicalRestoreReview: Codable, Equatable, Sendable {
    struct Objects: Codable, Equatable, Sendable {
        let sequences: Int
        let enumTypes: Int
        let views: Int
        let defaults: Int
        let generated: Int

        func valid(for tables: Int) -> Bool {
            (0...16).contains(sequences) && (0...16).contains(enumTypes) && (0...16).contains(views) &&
                (0...(16 * tables)).contains(defaults) && (0...(16 * tables - defaults)).contains(generated) &&
                sequences + enumTypes + views + defaults + generated > 0
        }
    }

    struct Table: Codable, Equatable, Sendable, Identifiable {
        var id: String { name }
        let name: String
        let rowCount: Int

        var validName: Bool {
            let bytes = name.utf8
            guard let first = bytes.first, (97...122).contains(first), bytes.count <= 63 else { return false }
            return bytes.dropFirst().allSatisfy { (97...122).contains($0) || (48...57).contains($0) || $0 == 95 }
        }
    }

    let id: String
    let packageSHA256: String
    let tables: [Table]
    var objects: Objects?

    var valid: Bool {
        guard DuckDBLogicalRestoreProtocol.validDigest(id), DuckDBLogicalRestoreProtocol.validDigest(packageSHA256),
              (1...8).contains(tables.count), objects?.valid(for: tables.count) != false else { return false }
        var last = ""
        var total = 0
        for table in tables {
            guard table.validName, table.name > last, table.rowCount >= 0, table.rowCount <= 10_000 - total else { return false }
            last = table.name
            total += table.rowCount
        }
        return true
    }
}

struct DuckDBLogicalRestoreReceipt: Codable, Equatable, Sendable {
    let reviewId: String
    let packageSHA256: String
    let destinationPath: String

    var valid: Bool {
        DuckDBLogicalRestoreProtocol.validDigest(reviewId) && DuckDBLogicalRestoreProtocol.validDigest(packageSHA256) &&
            DuckDBLogicalRestoreProtocol.validDestination(destinationPath)
    }

    func matches(_ review: DuckDBLogicalRestoreReview, destination: String) -> Bool {
        reviewId == review.id && packageSHA256 == review.packageSHA256 &&
            destinationPath.utf8.elementsEqual(destination.utf8)
    }
}

/// Admission belongs to the dedicated physical process and is retired before an apply can dispatch.
enum DuckDBLogicalRestorePhase {
    case ready, reviewing, reviewed(DuckDBLogicalRestoreReview), applying(DuckDBLogicalRestoreReview), settled

    mutating func admit(_ command: BackendCommand) throws {
        guard let request = command.duckdbLogicalRestore, request.valid(for: command.type),
              command == BackendCommand(type: command.type, requestId: command.requestId, duckdbLogicalRestore: request) else {
            throw BackendRequestError.invalidCommand
        }
        switch (self, command.type) {
        case (.ready, DuckDBLogicalRestoreProtocol.review):
            self = .reviewing
        case (.reviewed(let review), DuckDBLogicalRestoreProtocol.apply) where request.reviewId == review.id:
            self = .applying(review)
        default:
            throw BackendRequestError.invalidCommand
        }
    }

    mutating func receive(_ reply: BackendMessage, command: BackendCommand) throws {
        switch (self, command.type) {
        case (.reviewing, DuckDBLogicalRestoreProtocol.review):
            if reply.type == "error" {
                guard reply.validStandaloneFileError, reply.outcomeUnknown == false else {
                    throw BackendTransportError(.invalidMessage)
                }
                self = .settled
            } else {
                guard let review = reply.duckdbLogicalRestoreReview else { throw BackendTransportError(.invalidMessage) }
                self = .reviewed(review)
            }
        case (.applying(let review), DuckDBLogicalRestoreProtocol.apply):
            if reply.type == "error" {
                guard reply.validStandaloneFileError else { throw BackendTransportError(.invalidMessage) }
            } else {
                guard let destination = command.duckdbLogicalRestore?.destinationPath,
                      reply.duckdbLogicalRestoreReceipt?.matches(review, destination: destination) == true else {
                    throw BackendTransportError(.invalidMessage)
                }
            }
            self = .settled
        default:
            throw BackendTransportError(.invalidMessage)
        }
    }
}

extension BackendMessage {
    @inline(never)
    var validDuckDBLogicalRestoreResult: Bool {
        if type == DuckDBLogicalRestoreProtocol.reviewResult {
            return duckdbLogicalRestoreReview?.valid == true &&
                self == BackendMessage(type: type, requestId: requestId, duckdbLogicalRestoreReview: duckdbLogicalRestoreReview)
        }
        return type == DuckDBLogicalRestoreProtocol.applyResult && duckdbLogicalRestoreReceipt?.valid == true &&
            self == BackendMessage(type: type, requestId: requestId, duckdbLogicalRestoreReceipt: duckdbLogicalRestoreReceipt)
    }
}
