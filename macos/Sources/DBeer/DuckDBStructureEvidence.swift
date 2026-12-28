import CryptoKit
import Darwin
import Foundation

/// Deliberately separate from draft freshness. A successful DDL changes the
/// file revision but must leave the selected profile and file identity intact.
struct DuckDBInspectionOwner: Equatable, Sendable {
    let digest: String
    let device: String
    let inode: String

    static func checksum<T: Encodable>(_ value: T) -> String? {
        guard let data = StructureTarget.intentBytes(value) else { return nil }
        return SHA256.hash(data: data).map { String(format: "%02x", $0) }.joined()
    }

    init?(_ profile: SavedConnection) {
        guard profile.engine == .duckdb, !profile.policy.readOnly, let settings = profile.duckdb,
              settings.reviewedWrites, settings.isValid else { return nil }
        var info = stat()
        guard settings.path.withCString({ lstat($0, &info) }) == 0,
              info.st_mode & S_IFMT == S_IFREG, info.st_nlink == 1, info.st_ino != 0 else { return nil }
        device = String(UInt32(bitPattern: info.st_dev))
        inode = String(info.st_ino)
        guard let value = Self.checksum([profile.id.uuidString, settings.path, device, inode,
            String(info.st_birthtimespec.tv_sec), String(info.st_birthtimespec.tv_nsec)]) else { return nil }
        digest = value
    }

    static var changedFile: ExecutionPolicyError {
        ExecutionPolicyError(message: "This report belongs to a different profile or database file. The original evidence is unchanged.")
    }
}

struct DuckDBInspectionComparison: Codable, Equatable, Sendable {
    let table: String
    let before: DuckDBInspectedDefinition?
    let planned: DuckDBInspectedDefinition?
    let renameTo: String?

    var needsMetadata: Bool { before?.needsMetadata == true || planned?.needsMetadata == true }
    var needsViews: Bool { before?.duckDBViews != nil || planned?.duckDBViews != nil }
    var receiptVersion: Int {
        if planned?.duckDBEnum != nil { return 4 }
        if needsViews { return 3 }
        return planned == nil || needsMetadata || planned?.sequence != nil ? 2 : 1
    }

    var valid: Bool {
        guard StructureTarget.identifier(table), before?.duckDBEnum == nil, before != nil || planned != nil,
              before?.valid(table: table) != false, planned?.valid(table: table) != false else { return false }
        if needsViews {
            guard let before, let planned, let views = before.duckDBViews, !views.isEmpty, views == planned.duckDBViews else { return false }
            for view in views where view.table.utf8.elementsEqual(table.utf8) {
                for name in view.columns {
                    guard let prior = before.columns.first(where: { $0.name.utf8.elementsEqual(name.utf8) }),
                          let next = planned.columns.first(where: { $0.name.utf8.elementsEqual(name.utf8) }),
                          StructureTarget.intentBytes(prior) == StructureTarget.intentBytes(next) else { return false }
                }
            }
        }
        guard planned == nil else { return renameTo == nil }
        guard let before, !before.keys.contains(where: { $0.kind == "foreign" }) else { return false }
        guard let renameTo else { return true }
        return before.indexes.isEmpty && StructureTarget.identifier(renameTo) && before.valid(table: renameTo) &&
            DuckDBReconstructionAdmission.folded(renameTo) != DuckDBReconstructionAdmission.folded(table)
    }

    private init(destination: String, definition: DuckDBInspectedDefinition) {
        table = destination
        before = nil
        planned = definition
        renameTo = nil
    }

    var observations: [Self] {
        guard let renameTo, let before else { return [self] }
        return [self, Self(destination: renameTo, definition: before)]
    }

    func label(for object: DuckDBInspectedObject) -> String {
        guard object.name.utf8.elementsEqual(table.utf8) else { return "Different name" }
        switch object.state {
        case "absent":
            if planned == nil { return "Absent, as planned" }
            return before == nil ? "Absent, as before review" : "Absent"
        case "occupied": return "Name occupied by another relation"
        case "table":
            if planned?.matches(object.definition) == true {
                if planned?.duckDBEnum != nil { return "Type and column dictionaries match. DuckDB does not retain the column’s type name." }
                return "Matches the planned definition"
            }
            if before?.matches(object.definition) == true { return "Matches the original definition" }
            return "Definition differs"
        default: return "Definition outside the supported scope"
        }
    }

    init?(baseline: StructureBaseline, draft: StructureDraft, scope: DuckDBStructureScope, appended: [StructureColumn] = []) {
        table = baseline.target.table
        guard baseline.duckDBViews == nil || scope == .reconstruction else { return nil }
        var expected = DuckDBInspectedDefinition(columns: baseline.columns, keys: baseline.keys ?? [], indexes: baseline.indexes ?? [],
                                                 duckDBComments: baseline.duckDBComments, duckDBViews: baseline.duckDBViews)
        before = baseline.target.create ? nil : expected
        switch scope {
        case .enumCreate:
            guard let columns = DuckDBEnumCreate.projectedColumns(draft), appended.isEmpty else { return nil }
            expected.columns = columns
            expected.keys = DuckDBStructureCreateAdmission.observedKeys(draft)
            expected.duckDBEnum = draft.duckDBEnum
        case .sequenceCreate:
            guard let columns = DuckDBSequenceCreate.projectedColumns(draft), appended.isEmpty else { return nil }
            expected.columns = columns
            expected.keys = DuckDBStructureCreateAdmission.observedKeys(draft)
        case .table, .columnAppend:
            let columns = draft.columns + appended
            let observed = columns.compactMap(DuckDBColumnDefinition.observation)
            guard columns.count == observed.count else { return nil }
            if scope == .table {
                expected.columns = observed
                expected.keys = DuckDBStructureCreateAdmission.observedKeys(draft)
            } else {
                expected.columns.append(contentsOf: observed)
            }
        case .artIndex, .artIndexDrop:
            guard let edit = draft.indexes?.first else { return nil }
            if scope == .artIndex {
                guard let index = DuckDBARTIndexAdmission.addedARTIndex(draft),
                      DuckDBARTIndexAdmission.validARTIndex(index, columns: baseline.columns) else { return nil }
                expected.indexes.append(index)
            } else {
                expected.indexes.removeAll { $0.name.utf8.elementsEqual(edit.name.utf8) }
            }
        case .columnRename, .payloadWiden:
            guard let change = draft.changes?.first,
                  let i = expected.columns.firstIndex(where: { $0.name.utf8.elementsEqual(change.name.utf8) }) else { return nil }
            if scope == .payloadWiden { expected.columns[i].nativeType = "DECIMAL(38,0)" }
            else if let name = change.renameTo { expected.columns[i].name = name }
            else { return nil }
        case .reconstruction:
            guard DuckDBReconstructionAdmission.validDraft(draft, for: baseline),
                  let metadata = DuckDBReconstructionAdmission.projectedMetadata(baseline, draft: draft),
                  let keys = DuckDBReconstructionAdmission.resultingKeys(baseline, draft) else { return nil }
            expected.columns = DuckDBReconstructionAdmission.orderedColumns(baseline, draft: draft)
            expected.keys = keys
            expected.indexes = metadata.indexes
            expected.duckDBComments = metadata.comments
        case .tableActions:
            guard scope.validDraft(draft, for: baseline) else { return nil }
            planned = nil
            renameTo = draft.renameTable
            guard valid else { return nil }
            return
        }
        renameTo = nil
        planned = expected
        guard valid else { return nil }
    }
}

extension MigrationExecutionDocument {
    var comparisons: [DuckDBInspectionComparison]? {
        guard duckDBOwner != nil, valid else { return nil }
        var values: [DuckDBInspectionComparison] = []
        for (step, baseline) in zip(plan.steps, plan.baselines) {
            guard let object = plan.draft.objects.first(where: { $0.id == step.objectId }),
                  let item = DuckDBInspectionComparison(baseline: baseline, draft: object.draft,
                      scope: object.target.create ? .table : .columnAppend, appended: object.duckDBAppendColumns ?? []) else { return nil }
            values.append(item)
        }
        return values
    }
}

/// Portable evidence contains no SQL, row values, authorization, session
/// identifier or executable draft. Opening a report never starts a session.
struct DuckDBStructureEvidence: Codable, Equatable, Sendable, Identifiable {
    static let maximumBytes = 2 * 1_024 * 1_024
    private struct Receipt: Codable, Equatable, Sendable {
        let version: Int
        let owner: String
        let operation: String
        let digest: String
        let comparison: DuckDBInspectionComparison
        let outcome: StructureOutcome
    }
    private let receipt: Receipt
    private let checksum: String

    var id: String { receipt.outcome.executionId }
    var owner: String { receipt.owner }
    var comparison: DuckDBInspectionComparison { receipt.comparison }
    var comparisons: [DuckDBInspectionComparison] { comparison.observations }
    var outcome: StructureOutcome { receipt.outcome }
    var operation: String { receipt.operation }

    init?(owner: String, operation: String, digest: String, comparison: DuckDBInspectionComparison, outcome: StructureOutcome) {
        let stripped = StructureOutcome(executionId: outcome.executionId, planId: outcome.planId, state: outcome.state,
                                        steps: outcome.steps.map { .init(state: $0.state) }, droppedTarget: outcome.droppedTarget)
        let version = comparison.receiptVersion
        receipt = Receipt(version: version, owner: owner, operation: operation, digest: digest, comparison: comparison, outcome: stripped)
        guard let value = DuckDBInspectionOwner.checksum(receipt) else { return nil }
        checksum = value
        guard valid else { return nil }
    }

    var valid: Bool {
        guard receipt.version == comparison.receiptVersion,
              StructureBaseline.digest(owner), StructureBaseline.digest(receipt.digest),
              let scope = DuckDBStructureScope(rawValue: operation), (scope == .table || scope == .sequenceCreate || scope == .enumCreate) == (comparison.before == nil),
              (scope == .sequenceCreate) == (comparison.planned?.sequence != nil),
              (scope == .enumCreate) == (comparison.planned?.duckDBEnum != nil),
              !comparison.needsViews || scope == .reconstruction,
              (scope == .tableActions) == (comparison.planned == nil),
              comparison.valid, outcome.valid, outcome.observed == nil, outcome.refreshError == nil,
              outcome.droppedTarget == (scope == .tableActions && comparison.renameTo == nil && outcome.state == "applied"),
              outcome.steps.allSatisfy({ $0.message == nil }), migrationID(id), migrationID(outcome.planId),
              ["applied", "failed", "cancelled", "outcomeUnknown"].contains(outcome.state),
              outcome.steps.count == 1 else { return false }
        return checksum == DuckDBInspectionOwner.checksum(receipt)
    }

    func replacingOutcome(_ status: StructureOutcome) -> Self? {
        guard status.executionId == id, status.planId == outcome.planId else { return nil }
        return Self(owner: owner, operation: operation, digest: receipt.digest, comparison: comparison, outcome: status)
    }

    func encoded() throws -> String {
        guard valid, let data = StructureTarget.intentBytes(self), data.count < Self.maximumBytes else {
            throw StructureDraftFileError.invalidDocument
        }
        return String(decoding: data, as: UTF8.self) + "\n"
    }

    static func decode(_ text: String) throws -> Self {
        let data = Data(text.utf8)
        try ExactJSONKeys.validate(data, maximumBytes: maximumBytes)
        let value = try JSONDecoder().decode(Self.self, from: data)
        let object = try JSONSerialization.jsonObject(with: data)
        guard value.valid, let encoded = StructureTarget.intentBytes(value),
              try JSONSerialization.data(withJSONObject: object, options: [.sortedKeys]) ==
                JSONSerialization.data(withJSONObject: JSONSerialization.jsonObject(with: encoded), options: [.sortedKeys]) else {
            throw StructureDraftFileError.invalidDocument
        }
        return value
    }
}
