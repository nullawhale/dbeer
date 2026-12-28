import CryptoKit
import Darwin
import Foundation

/// A local integrity check, never execution authority. No session identifier,
/// path, baseline, row, SQL plan or destructive approval goes into the file.
struct DuckDBStructureDraftBinding: Codable, Equatable, Sendable {
    private let operation: String
    let revision: String
    private let shape: String
    private let checksum: String

    private enum CodingKeys: String, CodingKey, CaseIterable { case operation, revision, shape, checksum }

    private struct Integrity: Encodable {
        let operation: String
        let revision: String
        let shape: String
        let target: StructureTarget
        let draft: StructureDraft
    }

    private static func digest<T: Encodable>(_ value: T) -> String? {
        guard let data = StructureTarget.intentBytes(value) else { return nil }
        return SHA256.hash(data: data).map { String(format: "%02x", $0) }.joined()
    }

    // Helper fingerprints and table identities include an open-instance nonce.
    // Rebind to the live helper's own identifiers only after a new explicit Load.
    private static func definition(_ baseline: StructureBaseline) -> String? {
        var stable = baseline
        stable.id = ""
        stable.fingerprint = ""
        stable.duckDBARTIndexTableIdentity = nil
        stable.duckDBARTContentDigest = nil
        stable.duckDBColumnAppendTableIdentity = nil
        stable.duckDBColumnRenameTableIdentity = nil
        stable.duckDBPayloadWidenTableIdentity = nil
        stable.duckDBReconstructionTableIdentity = nil
        return digest(stable)
    }

    static func fileRevision(_ profile: SavedConnection) -> String? {
        guard profile.engine == .duckdb, !profile.policy.readOnly, let settings = profile.duckdb,
              settings.reviewedWrites, settings.isValid else { return nil }
        return revision(of: settings.path)
    }

    static func revision(of path: String) -> String? {
        func facts(_ path: String, optional: Bool) -> [String]? {
            var info = stat()
            guard path.withCString({ lstat($0, &info) }) == 0 else {
                return optional && errno == ENOENT ? ["absent"] : nil
            }
            guard info.st_mode & S_IFMT == S_IFREG, info.st_nlink == 1, info.st_ino != 0 else { return nil }
            return [String(info.st_dev), String(info.st_ino), String(info.st_size),
                    String(info.st_birthtimespec.tv_sec), String(info.st_birthtimespec.tv_nsec),
                    String(info.st_mtimespec.tv_sec), String(info.st_mtimespec.tv_nsec),
                    String(info.st_ctimespec.tv_sec), String(info.st_ctimespec.tv_nsec)]
        }
        guard let main = facts(path, optional: false), let wal = facts(path + ".wal", optional: true) else { return nil }
        return digest([["duckdb-structure-file-v1", path], main, wal])
    }

    init?(scope: DuckDBStructureScope, revision: String, baseline: StructureBaseline, draft: StructureDraft) {
        guard let shape = Self.definition(baseline) else { return nil }
        var intent = draft
        intent.allowDestructive = nil
        let input = Integrity(operation: scope.rawValue, revision: revision, shape: shape, target: baseline.target, draft: intent)
        guard let checksum = Self.digest(input) else { return nil }
        self.operation = scope.rawValue
        self.revision = revision
        self.shape = shape
        self.checksum = checksum
    }

    init(from decoder: any Decoder) throws {
        let all = try decoder.container(keyedBy: DraftFileCodingKey.self)
        guard Set(all.allKeys.map(\.stringValue)) == Set(CodingKeys.allCases.map(\.rawValue)) else {
            throw StructureDraftFileError.invalidDocument
        }
        let values = try decoder.container(keyedBy: CodingKeys.self)
        operation = try values.decode(String.self, forKey: .operation)
        revision = try values.decode(String.self, forKey: .revision)
        shape = try values.decode(String.self, forKey: .shape)
        checksum = try values.decode(String.self, forKey: .checksum)
    }

    func admits(target: StructureTarget, draft: StructureDraft) -> Bool {
        guard let scope = DuckDBStructureScope(rawValue: operation), scope.target(target), draft.allowDestructive == nil,
              StructureBaseline.digest(revision), StructureBaseline.digest(shape),
              checksum == Self.digest(Integrity(operation: operation, revision: revision, shape: shape, target: target, draft: draft)) else {
            return false
        }
        let candidate = scope.duckDBDraftForValidation(draft)
        guard candidate.valid(for: .duckdb) else { return false }
        switch scope {
        case .table:
            return DuckDBStructureCreateAdmission.validDraft(candidate, supportsTypedCreate: true) &&
                (candidate.authoringVersion != 2 || DuckDBStructureCreateAdmission.validConstraints(candidate, table: target.table))
        case .enumCreate:
            return DuckDBEnumCreate.validIntent(candidate, table: target.table)
        case .sequenceCreate:
            return DuckDBSequenceCreate.validIntent(candidate, table: target.table)
        case .columnAppend:
            return DuckDBColumnAppendAdmission.validIntent(candidate)
        case .columnRename:
            guard let change = candidate.changes?.first, let newName = change.renameTo else { return false }
            return candidate == DuckDBColumnRenameAdmission.draft(column: change.name, newName: newName)
        case .payloadWiden:
            guard let change = candidate.changes?.first, (change.type?.scale ?? 0) == 0 else { return false }
            return candidate == DuckDBPayloadWidenAdmission.draft(column: change.name, scale: change.type?.scale)
        case .artIndex:
            return DuckDBARTIndexAdmission.addedARTIndex(candidate) != nil
        case .artIndexDrop:
            guard let name = candidate.indexes?.first?.name else { return false }
            return candidate == DuckDBARTIndexAdmission.dropDraft(name: name)
        case .tableActions:
            return DuckDBTableActions.validIntent(candidate, target: target)
        case .reconstruction:
            return DuckDBReconstructionAdmission.validDraftShape(candidate)
        }
    }

    func verify(_ scope: DuckDBStructureScope, profile: SavedConnection, document: StructureDraftDocument,
                baseline: StructureBaseline?, supportsTypedCreate: Bool) throws {
        guard operation == scope.rawValue, document.valid else { throw StructureDraftFileError.incompatibleTarget }
        guard Self.fileRevision(profile) == revision else { throw StructureDraftFileError.changedDuckDB }
        guard let baseline else { return }
        guard baseline.target == document.target, baseline.valid, scope.admitsLoad(baseline),
              shape == Self.definition(baseline),
              scope.validDraft(scope.duckDBDraftForValidation(document.draft), for: baseline,
                               supportsTypedCreate: supportsTypedCreate) else { throw StructureDraftFileError.changedDuckDB }
    }
}

private extension DuckDBStructureScope {
    // The existing validators require an opt-in to validate destructive shapes.
    // This temporary copy must never be installed in the editor or dispatched.
    func duckDBDraftForValidation(_ draft: StructureDraft) -> StructureDraft {
        var candidate = draft
        if confirmsOnAssessment { candidate.allowDestructive = true }
        return candidate
    }
}

extension TableStructureEditorModel {
    func verifyDuckDBDraftFile(_ document: StructureDraftDocument, baseline: StructureBaseline?) async throws {
        guard let scope = duckDBStructureScope, let binding = document.duckDBBinding,
              let url = draftFileURL, let expected = draftFileVersion, target == document.target else {
            throw StructureDraftFileError.incompatibleTarget
        }
        let current = try await Task.detached {
            try SQLFileBinding.version(of: url, maximumBytes: StructureDraftDocument.maximumBytes)
        }.value
        guard current == expected else { throw SQLFileBindingError.changed }
        try binding.verify(scope, profile: profile, document: document, baseline: baseline,
                           supportsTypedCreate: typedDuckDBCreateAvailable)
    }

    func duckDBDraftDocument(revision: String?) -> StructureDraftDocument? {
        guard let scope = duckDBStructureScope, let baseline, let revision, baseline.target == target,
              scope.admitsLoad(baseline), scope.validDraft(scope.duckDBDraftForValidation(draft), for: baseline,
                                                           supportsTypedCreate: typedDuckDBCreateAvailable),
              let binding = DuckDBStructureDraftBinding(scope: scope, revision: revision, baseline: baseline, draft: draft) else { return nil }
        return .init(engine: .duckdb, target: target, draft: draft, duckDBBinding: binding)
    }

    var needsDuckDBDraftReview: Bool {
        guard let scope = duckDBStructureScope, scope.confirmsOnAssessment,
              let baseline, draft.allowDestructive == nil else { return false }
        return scope.validDraft(scope.duckDBDraftForValidation(draft), for: baseline)
    }

    func reviewDuckDBDraft() {
        guard !isBusy, !closing, !invalidated, outcome == nil, needsDuckDBDraftReview else { return }
        draft.allowDestructive = true
    }
}
