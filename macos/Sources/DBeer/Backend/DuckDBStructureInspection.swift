import Foundation

/// A read-only catalog snapshot. Execution IDs correlate observations and
/// receipts without granting authority or attributing a change to an actor.
struct DuckDBInspection: Codable, Equatable, Sendable {
    static let capability = "duckdbStructureInspectionV1"
    static let viewsCapability = "duckdbStructureInspectionViewsV1"
    let planId: String
    let executionId: String
    let device: String
    let inode: String
    let tables: [String]
    var includeMetadata: Bool? = nil
    var includeViews: Bool? = nil
    var sequence: DuckDBSequence? = nil
    var duckDBEnum: DuckDBEnum? = nil

    var valid: Bool {
        if let includeViews, !includeViews || tables.count != 1 || includeMetadata != true { return false }
        if let duckDBEnum, duckDBEnum.dictionary == nil || sequence != nil || tables.count != 1 || includeMetadata != nil { return false }
        if let sequence, sequence.expression == nil || tables.count != 1 || includeMetadata != nil { return false }
        guard migrationID(planId), migrationID(executionId),
              let dev = UInt32(device), String(dev) == device, let ino = UInt64(inode), ino > 0, String(ino) == inode,
              (1...8).contains(tables.count), tables.allSatisfy(StructureTarget.identifier), includeMetadata != false else { return false }
        return Set(tables.map(DuckDBReconstructionAdmission.folded)).count == tables.count
    }
}
extension DuckDBInspection {
    private enum CodingKeys: String, CodingKey { case planId, executionId, device, inode, tables, includeMetadata, includeViews, sequence, duckDBEnum }
    init(from decoder: any Decoder) throws {
        let c = try migrationKeys(decoder, CodingKeys.self, allowed: ["planId", "executionId", "device", "inode", "tables", "includeMetadata", "includeViews", "sequence", "duckDBEnum"])
        planId = try c.decode(String.self, forKey: .planId)
        executionId = try c.decode(String.self, forKey: .executionId)
        device = try c.decode(String.self, forKey: .device)
        inode = try c.decode(String.self, forKey: .inode)
        tables = try c.decode([String].self, forKey: .tables)
        if c.contains(.includeMetadata) { includeMetadata = try c.decode(Bool.self, forKey: .includeMetadata) }
        if c.contains(.includeViews) { includeViews = try c.decode(Bool.self, forKey: .includeViews) }
        if c.contains(.duckDBEnum) { duckDBEnum = try c.decode(DuckDBEnum.self, forKey: .duckDBEnum) }
        if c.contains(.sequence) { sequence = try c.decode(DuckDBSequence.self, forKey: .sequence) }
        guard valid else { throw BackendTransportError(.invalidMessage) }
    }
}

struct DuckDBInspectionResult: Codable, Equatable, Sendable {
    let request: DuckDBInspection
    let objects: [DuckDBInspectedObject]

    func matches(_ expected: DuckDBInspection) -> Bool {
        guard expected.valid, StructureTarget.intentBytes(request) == StructureTarget.intentBytes(expected),
              objects.count == expected.tables.count else { return false }
        for (object, table) in zip(objects, expected.tables) {
            guard object.name.utf8.elementsEqual(table.utf8), object.valid else { return false }
            guard let definition = object.definition else { continue }
            guard definition.sequence == expected.sequence, definition.duckDBEnum == expected.duckDBEnum,
                  (definition.duckDBViews != nil) == (expected.includeViews == true),
                  expected.includeMetadata == true || !definition.needsMetadata else { return false }
        }
        return true
    }
}
extension DuckDBInspectionResult {
    private enum CodingKeys: String, CodingKey { case request, objects }
    init(from decoder: any Decoder) throws {
        let c = try migrationKeys(decoder, CodingKeys.self, allowed: ["request", "objects"])
        request = try c.decode(DuckDBInspection.self, forKey: .request)
        objects = try c.decode([DuckDBInspectedObject].self, forKey: .objects)
        guard matches(request) else { throw BackendTransportError(.invalidMessage) }
    }
}

struct DuckDBInspectedObject: Codable, Equatable, Sendable {
    let name: String
    let state: String
    let definition: DuckDBInspectedDefinition?

    var valid: Bool {
        guard StructureTarget.identifier(name) else { return false }
        if state == "table" { return definition?.valid(table: name) == true }
        return ["absent", "occupied", "unsupported"].contains(state) && definition == nil
    }
}
extension DuckDBInspectedObject {
    private enum CodingKeys: String, CodingKey { case name, state, definition }
    init(from decoder: any Decoder) throws {
        let c = try migrationKeys(decoder, CodingKeys.self, allowed: ["name", "state", "definition"])
        name = try c.decode(String.self, forKey: .name)
        state = try c.decode(String.self, forKey: .state)
        definition = try c.decodeIfPresent(DuckDBInspectedDefinition.self, forKey: .definition)
        guard valid else { throw BackendTransportError(.invalidMessage) }
    }
}

struct DuckDBInspectedDefinition: Codable, Equatable, Sendable {
    var columns: [StructureObservedColumn]
    var keys: [StructureKey]
    var indexes: [StructureIndex]
    var duckDBEnum: DuckDBEnum? = nil
    var duckDBComments: DuckDBTableComments? = nil
    var duckDBViews: [DuckDBReconstructionView]? = nil

    var needsMetadata: Bool { duckDBViews != nil || duckDBComments != nil || indexes.contains { $0.definition != nil } }
    var sequence: DuckDBSequence? { DuckDBSequenceCreate.sequence(columns) }

    func valid(table: String) -> Bool {
        if let duckDBEnum {
            return indexes.isEmpty && duckDBComments == nil && duckDBViews == nil &&
                duckDBEnum.validObservation(columns, keys: keys, table: table)
        }
        if let plain = DuckDBSequenceCreate.removingSequence(columns) {
            return indexes.isEmpty && duckDBComments == nil && duckDBViews == nil &&
                DuckDBColumnDefinition.validObservation(plain, keys: keys, table: table)
        }
        if let views = duckDBViews, !views.isEmpty,
           !DuckDBReconstructionAdmission.validViews(views, for: table, columns: columns) { return false }
        guard DuckDBColumnDefinition.validObservation(columns, keys: keys, table: table),
              duckDBComments?.valid(columnCount: columns.count) != false,
              indexes.count <= 16,
              Set(indexes.map { DuckDBReconstructionAdmission.folded($0.name) }).count == indexes.count else { return false }
        return indexes.allSatisfy { DuckDBARTIndexAdmission.validARTIndex($0, columns: columns) }
    }

    func matches(_ other: Self?) -> Bool {
        guard var other else { return false }
        var copy = self
        copy.indexes.sort { $0.name.utf8.lexicographicallyPrecedes($1.name.utf8) }
        other.indexes.sort { $0.name.utf8.lexicographicallyPrecedes($1.name.utf8) }
        return StructureTarget.intentBytes(copy) == StructureTarget.intentBytes(other)
    }
}
extension DuckDBInspectedDefinition {
    private enum CodingKeys: String, CodingKey { case columns, keys, indexes, duckDBEnum, duckDBComments, duckDBViews }
    init(from decoder: any Decoder) throws {
        let c = try migrationKeys(decoder, CodingKeys.self, allowed: ["columns", "keys", "indexes", "duckDBEnum", "duckDBComments", "duckDBViews"])
        columns = try c.decode([StructureObservedColumn].self, forKey: .columns)
        keys = try c.decode([StructureKey].self, forKey: .keys)
        indexes = try c.decode([StructureIndex].self, forKey: .indexes)
        if c.contains(.duckDBEnum) { duckDBEnum = try c.decode(DuckDBEnum.self, forKey: .duckDBEnum) }
        if c.contains(.duckDBComments) { duckDBComments = try c.decode(DuckDBTableComments.self, forKey: .duckDBComments) }
        if c.contains(.duckDBViews) { duckDBViews = try c.decode([DuckDBReconstructionView].self, forKey: .duckDBViews) }
    }
}
