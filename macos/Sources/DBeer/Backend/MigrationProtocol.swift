import Foundation

// Migration intent reuses typed table drafts; captured plans and authority are never portable.
let structureMigrationsCapability = "tableStructureMigrationsV1"

private struct MigrationCodingKey: CodingKey { var stringValue: String; var intValue: Int? { nil }; init?(stringValue: String) { self.stringValue = stringValue }; init?(intValue: Int) { return nil } }

func migrationKeys<K: CodingKey>(_ decoder: any Decoder, _ type: K.Type, allowed: Set<String>) throws -> KeyedDecodingContainer<K> {
    let all = try decoder.container(keyedBy: MigrationCodingKey.self)
    guard Set(all.allKeys.map(\.stringValue)).isSubset(of: allowed) else { throw BackendTransportError(.invalidMessage) }
    for key in all.allKeys { if try all.decodeNil(forKey: key) { throw BackendTransportError(.invalidMessage) } }
    return try decoder.container(keyedBy: type)
}
func migrationID(_ value: String) -> Bool {
    !value.isEmpty && value.utf8.count <= 128 && value.utf8.allSatisfy { (48...57).contains($0) || (65...90).contains($0) || (97...122).contains($0) || $0 == 45 || $0 == 95 }
}
private func migrationText(_ value: String, limit: Int = 4096) -> Bool { !value.isEmpty && value.utf8.count <= limit && !value.contains("\0") }
private func migrationTargetKey(_ target: StructureTarget) -> Data { Data(target.schema.utf8) + Data([0]) + Data(target.table.utf8) }

struct StructureMigrationObject: Codable, Equatable, Sendable {
    var `id`: String
    var `target`: StructureTarget
    var `draft`: StructureDraft
    var `after`: [String]
    var duckDBAppendColumns: [StructureColumn]? = nil
}
extension StructureMigrationObject {
    private enum CodingKeys: String, CodingKey { case `id`, `target`, `draft`, `after`, duckDBAppendColumns }
    init(from decoder: any Decoder) throws {
        let c = try migrationKeys(decoder, CodingKeys.self, allowed: ["id", "target", "draft", "after", "duckDBAppendColumns"])
        self.`id` = try c.decode(String.self, forKey: .`id`)
        self.`target` = try c.decode(StructureTarget.self, forKey: .`target`)
        self.`draft` = try c.decode(StructureDraft.self, forKey: .`draft`)
        self.`after` = try c.decode([String].self, forKey: .`after`)
        duckDBAppendColumns = try c.decodeIfPresent([StructureColumn].self, forKey: .duckDBAppendColumns)
        guard valid else { throw BackendTransportError(.invalidMessage) }
    }
}

struct StructureMigrationRepair: Codable, Equatable, Sendable {
    var `id`: String
    var `target`: StructureTarget
    var `key`: String
    var `action`: String
    var `replacement`: StructureKeyEdit? = nil
}
extension StructureMigrationRepair {
    private enum CodingKeys: String, CodingKey { case `id`, `target`, `key`, `action`, `replacement` }
    init(from decoder: any Decoder) throws {
        let c = try migrationKeys(decoder, CodingKeys.self, allowed: ["id", "target", "key", "action", "replacement"])
        self.`id` = try c.decode(String.self, forKey: .`id`)
        self.`target` = try c.decode(StructureTarget.self, forKey: .`target`)
        self.`key` = try c.decode(String.self, forKey: .`key`)
        self.`action` = try c.decode(String.self, forKey: .`action`)
        self.`replacement` = try c.decodeIfPresent(StructureKeyEdit.self, forKey: .`replacement`)
        guard valid else { throw BackendTransportError(.invalidMessage) }
    }
}

struct StructureMigrationDraft: Codable, Equatable, Sendable {
    var `version`: Int
    var `objects`: [StructureMigrationObject]
    var `repairs`: [StructureMigrationRepair]
}
extension StructureMigrationDraft {
    private enum CodingKeys: String, CodingKey { case `version`, `objects`, `repairs` }
    init(from decoder: any Decoder) throws {
        let c = try migrationKeys(decoder, CodingKeys.self, allowed: ["version", "objects", "repairs"])
        self.`version` = try c.decode(Int.self, forKey: .`version`)
        self.`objects` = try c.decode([StructureMigrationObject].self, forKey: .`objects`)
        self.`repairs` = try c.decode([StructureMigrationRepair].self, forKey: .`repairs`)
        guard valid else { throw BackendTransportError(.invalidMessage) }
    }
}

struct StructureMigrationRequest: Codable, Equatable, Sendable {
    var `draft`: StructureMigrationDraft? = nil
    var `apply`: StructureApply? = nil
    var duckDBInspection: DuckDBInspection? = nil
}
extension StructureMigrationRequest {
    private enum CodingKeys: String, CodingKey { case `draft`, `apply`, duckDBInspection }
    init(from decoder: any Decoder) throws {
        let c = try migrationKeys(decoder, CodingKeys.self, allowed: ["draft", "apply", "duckDBInspection"])
        self.`draft` = try c.decodeIfPresent(StructureMigrationDraft.self, forKey: .`draft`)
        self.`apply` = try c.decodeIfPresent(StructureApply.self, forKey: .`apply`)
        duckDBInspection = try c.decodeIfPresent(DuckDBInspection.self, forKey: .duckDBInspection)
    }
}


struct StructureMigrationExpectation: Codable, Equatable, Sendable {
    var `target`: StructureTarget
    var `initialFingerprint`: String
    var `identityDigest`: String
    var `afterSteps`: [String]
}
extension StructureMigrationExpectation {
    private enum CodingKeys: String, CodingKey { case `target`, `initialFingerprint`, `identityDigest`, `afterSteps` }
    init(from decoder: any Decoder) throws {
        let c = try migrationKeys(decoder, CodingKeys.self, allowed: ["target", "initialFingerprint", "identityDigest", "afterSteps"])
        self.`target` = try c.decode(StructureTarget.self, forKey: .`target`)
        self.`initialFingerprint` = try c.decode(String.self, forKey: .`initialFingerprint`)
        self.`identityDigest` = try c.decode(String.self, forKey: .`identityDigest`)
        self.`afterSteps` = try c.decode([String].self, forKey: .`afterSteps`)
        guard valid else { throw BackendTransportError(.invalidMessage) }
    }
}

struct StructureMigrationStep: Codable, Equatable, Sendable {
    var `id`: String
    var `objectId`: String
    var `phase`: String
    var `target`: StructureTarget
    var `draft`: StructureDraft
    var `sql`: [String]
    var `digest`: String
    var `before`: [StructureMigrationExpectation]
    var `after`: [StructureMigrationExpectation]
    var `risks`: [String]
    var `consequences`: [StructureConsequence]? = nil
    var `atomic`: Bool
}
extension StructureMigrationStep {
    private enum CodingKeys: String, CodingKey { case `id`, `objectId`, `phase`, `target`, `draft`, `sql`, `digest`, `before`, `after`, `risks`, `consequences`, `atomic` }
    init(from decoder: any Decoder) throws {
        let c = try migrationKeys(decoder, CodingKeys.self, allowed: ["id", "objectId", "phase", "target", "draft", "sql", "digest", "before", "after", "risks", "consequences", "atomic"])
        self.`id` = try c.decode(String.self, forKey: .`id`)
        self.`objectId` = try c.decode(String.self, forKey: .`objectId`)
        self.`phase` = try c.decode(String.self, forKey: .`phase`)
        self.`target` = try c.decode(StructureTarget.self, forKey: .`target`)
        self.`draft` = try c.decode(StructureDraft.self, forKey: .`draft`)
        self.`sql` = try c.decode([String].self, forKey: .`sql`)
        self.`digest` = try c.decode(String.self, forKey: .`digest`)
        self.`before` = try c.decode([StructureMigrationExpectation].self, forKey: .`before`)
        self.`after` = try c.decode([StructureMigrationExpectation].self, forKey: .`after`)
        self.`risks` = try c.decode([String].self, forKey: .`risks`)
        self.`consequences` = try c.decodeIfPresent([StructureConsequence].self, forKey: .`consequences`)
        self.`atomic` = try c.decode(Bool.self, forKey: .`atomic`)
        guard valid else { throw BackendTransportError(.invalidMessage) }
    }
}

struct StructureMigrationPlan: Codable, Equatable, Sendable {
    var `id`: String
    var `digest`: String
    var `engine`: String
    var `draft`: StructureMigrationDraft
    var `baselines`: [StructureBaseline]
    var `steps`: [StructureMigrationStep]
    var `risks`: [String]
    var `destructive`: Bool
    var duckDBAtomicCreate: Bool? = nil
    var duckDBAtomicCreateAppend: Bool? = nil
    var isDuckDBAtomicMigration: Bool { duckDBAtomicCreate == true || duckDBAtomicCreateAppend == true }
}

enum MariaDBOrdinaryMigrationIntent: Equatable {
    case append(StructureColumn)
    case rename(String)

    func admits(_ target: StructureTarget) -> Bool {
        guard !target.create, mariaDBRangeTailName(target.schema), mariaDBRangeTailName(target.table) else { return false }
        if case .rename(let name) = self { return name.lowercased() != target.table.lowercased() }
        return true
    }
}

extension StructureDraft {
    var mariaDBMigrationCreateKey: String? {
        guard valid, allowDestructive != true, !requiresDestructiveAuthoring, !requiresReconstructionAuthoring,
              renameTable == nil, mariaDBCreateEngine == nil, !mariaDBTimestampHistory, !mariaDBStoredAppend,
              (changes ?? []).isEmpty, (indexes ?? []).isEmpty, !columns.isEmpty, let keys, keys.count == 1,
              let key = keys.first, key.action == "add", key.kind == "primary", key.name == "PRIMARY",
              let keyColumns = key.columns, keyColumns.count == 1, let primary = keyColumns.first else { return nil }
        guard Set(columns.map { $0.name.lowercased() }).count == columns.count,
              columns.allSatisfy({ column in
                  mariaDBRangeTailName(column.name) && ["integer", "bigint"].contains(column.type.kind) &&
                      column.type.length == nil && column.type.precision == nil && column.type.scale == nil &&
                      column.type.reference == nil && column.generated == nil && column.identity == nil &&
                      ["none", "null"].contains(column.default.kind) && column.default.value == nil
              }), columns.contains(where: { $0.name == primary && !$0.nullable }) else { return nil }
        return primary
    }

    var mariaDBOrdinaryMigration: MariaDBOrdinaryMigrationIntent? {
        guard allowDestructive != true, !requiresDestructiveAuthoring, !requiresReconstructionAuthoring,
              mariaDBCreateEngine == nil, !mariaDBTimestampHistory, !mariaDBStoredAppend,
              (changes ?? []).isEmpty, (indexes ?? []).isEmpty, (keys ?? []).isEmpty else { return nil }
        if let renameTable, columns.isEmpty, mariaDBRangeTailName(renameTable) { return .rename(renameTable) }
        guard renameTable == nil, columns.count == 1, let column = columns.first,
              StructureTarget.identifier(column.name), column.nullable, column.generated == nil, column.identity == nil,
              ["integer", "bigint"].contains(column.type.kind), column.type.length == nil, column.type.precision == nil,
              column.type.scale == nil, column.type.reference == nil,
              ["none", "null"].contains(column.default.kind), column.default.value == nil else { return nil }
        return .append(column)
    }

    var hasMariaDBOrdinaryMigrationIntent: Bool { renameTable != nil || !columns.isEmpty }

    var mariaDBSupportingMigrationIndex: StructureIndexEdit? {
        guard columns.isEmpty, (changes ?? []).isEmpty, (keys ?? []).isEmpty, renameTable == nil,
              !requiresDestructiveAuthoring, !requiresReconstructionAuthoring, indexes?.count == 1,
              let index = indexes?.first, index.action == "add", index.unique != true, index.definition == nil,
              index.columns?.count == 1 else { return nil }
        return index
    }

    func isMariaDBMigrationUnit(schema: String, supportingIndexAllowed: Bool = false, ordinaryTarget: StructureTarget? = nil) -> Bool {
        if let ordinaryTarget, mariaDBOrdinaryMigration?.admits(ordinaryTarget) == true { return true }
        if supportingIndexAllowed && mariaDBSupportingMigrationIndex != nil { return true }
        guard columns.isEmpty, (indexes ?? []).isEmpty, renameTable == nil, !requiresDestructiveAuthoring,
              !requiresReconstructionAuthoring, (changes?.count ?? 0) + (keys?.count ?? 0) == 1 else { return false }
        if let change = changes?.first {
            return change.renameTo != nil && change == StructureColumnChange(name: change.name, renameTo: change.renameTo)
        }
        guard let key = keys?.first, key.kind == "foreign" else { return false }
        return key.action == "drop" || (key.action == "add" && key.reference.map { StructureTarget.sameIdentifier(schema, $0.schema) } == true)
    }
}

let structureMariaDBMigrationCreateCapability = "tableStructureMariaDBMigrationCreateV1"
let structureMariaDBOrdinaryMigrationCapability = "tableStructureMariaDBOrdinaryMigrationV1"
let structureMariaDBSupportingIndexMigrationCapability = "tableStructureMariaDBSupportingIndexMigrationV1"

extension StructureMigrationDraft {
    var wantsMariaDBMigrationCreate: Bool { objects.contains(where: \.target.create) }

    var mariaDBMigrationCreateObject: StructureMigrationObject? {
        guard repairs.isEmpty, objects.count == 1, let object = objects.first, object.after.isEmpty,
              object.target.create, mariaDBRangeTailName(object.target.schema), mariaDBRangeTailName(object.target.table),
              object.draft.mariaDBMigrationCreateKey != nil else { return nil }
        return object
    }

    var wantsMariaDBOrdinaryMigration: Bool { objects.contains { !$0.target.create && $0.draft.hasMariaDBOrdinaryMigrationIntent } }
    var wantsMariaDBSupportingIndex: Bool { objects.contains { $0.draft.mariaDBSupportingMigrationIndex != nil } }
}

extension StructureMigrationPlan {
    private enum CodingKeys: String, CodingKey { case `id`, `digest`, `engine`, `draft`, `baselines`, `steps`, `risks`, `destructive`, duckDBAtomicCreate, duckDBAtomicCreateAppend }
    init(from decoder: any Decoder) throws {
        let c = try migrationKeys(decoder, CodingKeys.self, allowed: ["id", "digest", "engine", "draft", "baselines", "steps", "risks", "destructive", "duckDBAtomicCreate", "duckDBAtomicCreateAppend"])
        self.`id` = try c.decode(String.self, forKey: .`id`)
        self.`digest` = try c.decode(String.self, forKey: .`digest`)
        self.`engine` = try c.decode(String.self, forKey: .`engine`)
        self.`draft` = try c.decode(StructureMigrationDraft.self, forKey: .`draft`)
        self.`baselines` = try c.decode([StructureBaseline].self, forKey: .`baselines`)
        self.`steps` = try c.decode([StructureMigrationStep].self, forKey: .`steps`)
        self.`risks` = try c.decode([String].self, forKey: .`risks`)
        self.`destructive` = try c.decode(Bool.self, forKey: .`destructive`)
        duckDBAtomicCreate = try c.decodeIfPresent(Bool.self, forKey: .duckDBAtomicCreate)
        if c.contains(.duckDBAtomicCreateAppend) { duckDBAtomicCreateAppend = try c.decode(Bool.self, forKey: .duckDBAtomicCreateAppend) }
        guard valid else { throw BackendTransportError(.invalidMessage) }
    }
}

struct StructureMigrationObservation: Codable, Equatable, Sendable {
    var target: StructureTarget
    var fingerprint: String
    var identityDigest: String
}
extension StructureMigrationObservation {
    private enum CodingKeys: String, CodingKey { case target, fingerprint, identityDigest }
    init(from decoder: any Decoder) throws {
        let c = try migrationKeys(decoder, CodingKeys.self, allowed: ["target", "fingerprint", "identityDigest"])
        target = try c.decode(StructureTarget.self, forKey: .target)
        fingerprint = try c.decode(String.self, forKey: .fingerprint)
        identityDigest = try c.decode(String.self, forKey: .identityDigest)
        guard valid else { throw BackendTransportError(.invalidMessage) }
    }
    var valid: Bool { target.valid && target.reconcile == nil && StructureBaseline.digest(fingerprint) && StructureBaseline.digest(identityDigest) }
}

struct StructureMigrationStepOutcome: Codable, Equatable, Sendable {
    var `id`: String
    var `state`: String
    var `statements`: [StructureStepOutcome]
    var `message`: String? = nil
    var `observed`: [StructureMigrationObservation]? = nil
}
extension StructureMigrationStepOutcome {
    private enum CodingKeys: String, CodingKey { case `id`, `state`, `statements`, `message`, `observed` }
    init(from decoder: any Decoder) throws {
        let c = try migrationKeys(decoder, CodingKeys.self, allowed: ["id", "state", "statements", "message", "observed"])
        self.`id` = try c.decode(String.self, forKey: .`id`)
        self.`state` = try c.decode(String.self, forKey: .`state`)
        self.`statements` = try c.decode([StructureStepOutcome].self, forKey: .`statements`)
        self.`message` = try c.decodeIfPresent(String.self, forKey: .`message`)
        self.`observed` = try c.decodeIfPresent([StructureMigrationObservation].self, forKey: .`observed`)
        guard valid else { throw BackendTransportError(.invalidMessage) }
    }
}

struct StructureMigrationOutcome: Codable, Equatable, Sendable {
    var `planId`: String
    var `executionId`: String
    var `state`: String
    var `steps`: [StructureMigrationStepOutcome]
    var `reconciliationRequired`: Bool
    var duckDBAtomicCreate: Bool? = nil
    var duckDBAtomicCreateAppend: Bool? = nil
    var isDuckDBAtomicMigration: Bool { duckDBAtomicCreate == true || duckDBAtomicCreateAppend == true }
}
extension StructureMigrationOutcome {
    private enum CodingKeys: String, CodingKey { case `planId`, `executionId`, `state`, `steps`, `reconciliationRequired`, duckDBAtomicCreate, duckDBAtomicCreateAppend }
    init(from decoder: any Decoder) throws {
        let c = try migrationKeys(decoder, CodingKeys.self, allowed: ["planId", "executionId", "state", "steps", "reconciliationRequired", "duckDBAtomicCreate", "duckDBAtomicCreateAppend"])
        self.`planId` = try c.decode(String.self, forKey: .`planId`)
        self.`executionId` = try c.decode(String.self, forKey: .`executionId`)
        self.`state` = try c.decode(String.self, forKey: .`state`)
        self.`steps` = try c.decode([StructureMigrationStepOutcome].self, forKey: .`steps`)
        self.`reconciliationRequired` = try c.decode(Bool.self, forKey: .`reconciliationRequired`)
        duckDBAtomicCreate = try c.decodeIfPresent(Bool.self, forKey: .duckDBAtomicCreate)
        if c.contains(.duckDBAtomicCreateAppend) { duckDBAtomicCreateAppend = try c.decode(Bool.self, forKey: .duckDBAtomicCreateAppend) }
        guard valid else { throw BackendTransportError(.invalidMessage) }
    }
}

struct StructureMigrationExport: Codable, Equatable, Sendable {
    var `version`: Int
    var `draft`: StructureMigrationDraft
    var `sql`: String
}
extension StructureMigrationExport {
    private enum CodingKeys: String, CodingKey { case `version`, `draft`, `sql` }
    init(from decoder: any Decoder) throws {
        let c = try migrationKeys(decoder, CodingKeys.self, allowed: ["version", "draft", "sql"])
        self.`version` = try c.decode(Int.self, forKey: .`version`)
        self.`draft` = try c.decode(StructureMigrationDraft.self, forKey: .`draft`)
        self.`sql` = try c.decode(String.self, forKey: .`sql`)
        guard valid else { throw BackendTransportError(.invalidMessage) }
    }
}

struct StructureMigrationReply: Codable, Equatable, Sendable {
    var `plan`: StructureMigrationPlan? = nil
    var `draft`: StructureMigrationDraft? = nil
    var `outcome`: StructureMigrationOutcome? = nil
    var `observed`: [StructureBaseline]? = nil
    var `export`: StructureMigrationExport? = nil
    var duckDBInspection: DuckDBInspectionResult? = nil
}
extension StructureMigrationReply {
    private enum CodingKeys: String, CodingKey { case `plan`, `draft`, `outcome`, `observed`, `export`, duckDBInspection }
    init(from decoder: any Decoder) throws {
        let c = try migrationKeys(decoder, CodingKeys.self, allowed: ["plan", "draft", "outcome", "observed", "export", "duckDBInspection"])
        self.`plan` = try c.decodeIfPresent(StructureMigrationPlan.self, forKey: .`plan`)
        self.`draft` = try c.decodeIfPresent(StructureMigrationDraft.self, forKey: .`draft`)
        self.`outcome` = try c.decodeIfPresent(StructureMigrationOutcome.self, forKey: .`outcome`)
        self.`observed` = try c.decodeIfPresent([StructureBaseline].self, forKey: .`observed`)
        self.`export` = try c.decodeIfPresent(StructureMigrationExport.self, forKey: .`export`)
        duckDBInspection = try c.decodeIfPresent(DuckDBInspectionResult.self, forKey: .duckDBInspection)
        guard valid else { throw BackendTransportError(.invalidMessage) }
    }
}


extension StructureMigrationObject {
    var valid: Bool {
        migrationID(id) && target.valid && target.reconcile == nil && draft.valid &&
            !draft.mariaDBVarcharWiden && !draft.mariaDBVarcharNarrowing && !draft.mariaDBDecimalNarrowing &&
            !draft.mariaDBMixedRebuild && !draft.mariaDBTimestampHistoryAppend && after.count <= 16 &&
            after.allSatisfy(migrationID) && Set(after).count == after.count && !after.contains(id) &&
            (duckDBAppendColumns == nil || DuckDBAtomicCreateMigrationAdmission.validAdditionalColumns(self))
    }
}
extension StructureMigrationRepair {
    var valid: Bool {
        guard migrationID(id), target.valid, !target.create, target.reconcile == nil, StructureTarget.identifier(key) else { return false }
        if action == "drop" { return replacement == nil }
        return action == "replace" && replacement.map { $0.valid && $0.action == "add" && $0.kind == "foreign" && StructureTarget.sameIdentifier($0.name, key) } == true
    }
}
extension StructureMigrationDraft {
    var hasDuckDBAppendColumns: Bool { objects.contains { $0.duckDBAppendColumns != nil } }
    var duckDBStatementCount: Int { objects.reduce(objects.count) { $0 + ($1.duckDBAppendColumns?.count ?? 0) } }
    var valid: Bool {
        guard version == 1, !objects.isEmpty, objects.count <= 16, repairs.count <= 16, objects.allSatisfy(\.valid), repairs.allSatisfy(\.valid) else { return false }
        let ids = objects.map(\.id) + repairs.map(\.id)
        guard Set(ids).count == ids.count, Set(objects.map { migrationTargetKey($0.target) }).count == objects.count else { return false }
        let objectIDs = Set(objects.map(\.id))
        guard objects.allSatisfy({ Set($0.after).isSubset(of: objectIDs) }) else { return false }
        let repairIDs = repairs.map { migrationTargetKey($0.target) + Data([0]) + Data($0.key.utf8) }
        return Set(repairIDs).count == repairIDs.count && (StructureTarget.intentBytes(self)?.count ?? Int.max) <= 1_048_576
    }
}
extension StructureMigrationRequest {
    func valid(for type: String) -> Bool {
        if let duckDBInspection {
            return type == "structure.migration.reconcile" && draft == nil && apply == nil && duckDBInspection.valid
        }
        switch type {
        case "structure.migration.preview": return draft?.valid == true && apply == nil
        case "structure.migration.apply", "structure.migration.export": return draft == nil && apply?.valid == true
        case "structure.migration.status", "structure.migration.reconcile", "structure.migration.close": return draft == nil && apply == nil
        default: return false
        }
    }
}
extension StructureMigrationExpectation {
    var valid: Bool { target.valid && target.reconcile == nil && StructureBaseline.digest(initialFingerprint) && StructureBaseline.digest(identityDigest) && afterSteps.count <= 96 && afterSteps.allSatisfy(migrationID) && Set(afterSteps).count == afterSteps.count }
}
extension StructureMigrationStep {
    var valid: Bool {
        migrationID(id) && migrationID(objectId) && ["repairDrop", "object", "repairAdd"].contains(phase) && target.valid && target.reconcile == nil && draft.valid && !sql.isEmpty && sql.count <= 64 && sql.allSatisfy { migrationText($0, limit: 1_048_576) } && sql.reduce(0, { $0 + $1.utf8.count }) <= 1_048_576 && StructureBaseline.digest(digest) && !before.isEmpty && before.count <= 32 && before.allSatisfy(\.valid) && after.count == before.count && after.allSatisfy(\.valid) && risks.count <= 64 && risks.allSatisfy { migrationText($0) } && (consequences?.count ?? 0) <= 512 && (consequences?.allSatisfy(\.valid) ?? true)
    }

    var matchesMariaDBMigrationCreate: Bool {
        guard let primary = draft.mariaDBMigrationCreateKey, target.create, mariaDBRangeTailName(target.schema),
              mariaDBRangeTailName(target.table), phase == "object", !atomic, sql.count == 1,
              before.count == 1, before.first?.target == target, after.count == 1, after.first?.target == target else { return false }
        let qualified = quoteMariaDBStructureIdentifier(target.schema) + "." + quoteMariaDBStructureIdentifier(target.table)
        var definitions = draft.columns.map { column in
            let type = column.type.kind == "integer" ? "INT" : "BIGINT"
            let nullability = column.nullable ? "" : " NOT NULL"
            let defaultSQL = column.default.kind == "null" ? " DEFAULT NULL" : ""
            return quoteMariaDBStructureIdentifier(column.name) + " " + type + nullability + defaultSQL
        }
        definitions.append("PRIMARY KEY (" + quoteMariaDBStructureIdentifier(primary) + ")")
        let expected = "SET STATEMENT lock_wait_timeout=5 FOR\nCREATE TABLE " + qualified + " (" + definitions.joined(separator: ", ") + ") ENGINE=InnoDB;"
        return sql[0].utf8.elementsEqual(expected.utf8)
    }

    var matchesMariaDBOrdinaryMigration: Bool {
        guard let intent = draft.mariaDBOrdinaryMigration, intent.admits(target), phase == "object",
              !atomic, sql.count == 1 else { return false }
        let schema = quoteMariaDBStructureIdentifier(target.schema)
        let qualified = schema + "." + quoteMariaDBStructureIdentifier(target.table)
        let clause: String
        switch intent {
        case .append(let column):
            let type = column.type.kind == "integer" ? "INT" : "BIGINT"
            clause = " ADD COLUMN \(quoteMariaDBStructureIdentifier(column.name)) \(type) DEFAULT NULL, ALGORITHM=INSTANT, LOCK=NONE;"
        case .rename(let name):
            let destination = StructureTarget(schema: target.schema, table: name, create: true)
            guard before.contains(where: { $0.target == destination }), after.contains(where: { $0.target == destination }) else { return false }
            clause = " RENAME TO \(schema).\(quoteMariaDBStructureIdentifier(name)), ALGORITHM=INSTANT, LOCK=EXCLUSIVE;"
        }
        let expected = "SET STATEMENT lock_wait_timeout=5 FOR\nALTER TABLE " + qualified + clause
        return sql[0].utf8.elementsEqual(expected.utf8)
    }

    var matchesMariaDBSupportingMigrationIndex: Bool {
        guard let index = draft.mariaDBSupportingMigrationIndex, let column = index.columns?.first,
              phase == "object", sql.count == 1 else { return false }
        let qualified = quoteMariaDBStructureIdentifier(target.schema) + "." + quoteMariaDBStructureIdentifier(target.table)
        let expected = "SET STATEMENT lock_wait_timeout=5 FOR\nCREATE INDEX \(quoteMariaDBStructureIdentifier(index.name)) USING BTREE ON \(qualified) (\(quoteMariaDBStructureIdentifier(column)));"
        return sql[0].utf8.elementsEqual(expected.utf8)
    }
}
extension StructureMigrationPlan {
    var mariaDBMigrationCreateTarget: StructureTarget? {
        guard engine == "mariadb" else { return nil }
        return draft.mariaDBMigrationCreateObject?.target
    }

    var valid: Bool {
        let admittedEngine = engine == "duckdb" ? DuckDBAtomicCreateMigrationAdmission.admitsPlan(self) :
            duckDBAtomicCreate == nil && duckDBAtomicCreateAppend == nil && !draft.hasDuckDBAppendColumns &&
                ["postgresql", "mysql", "mariadb", "sqlite"].contains(engine)
        guard migrationID(id), StructureBaseline.digest(digest), admittedEngine, draft.valid, !baselines.isEmpty, baselines.count <= 32, baselines.allSatisfy(\.valid), baselines.allSatisfy({ $0.engine == engine }), !steps.isEmpty, steps.count <= 96, steps.allSatisfy(\.valid), Set(steps.map(\.id)).count == steps.count, risks.count <= 64, risks.allSatisfy({ migrationText($0) }) else { return false }
        guard (StructureTarget.intentBytes(self)?.count ?? Int.max) <= 6 * 1_048_576 else { return false }
        if engine == "mariadb" && draft.wantsMariaDBMigrationCreate {
            guard let object = draft.mariaDBMigrationCreateObject, !destructive, baselines.count == 1, let baseline = baselines.first,
                  baseline.target == object.target, baseline.columns.isEmpty, (baseline.keys ?? []).isEmpty,
                  (baseline.indexes ?? []).isEmpty, baseline.advanced == nil, steps.count == 1, let step = steps.first,
                  step.objectId == object.id, step.target == object.target, step.draft == object.draft,
                  step.matchesMariaDBMigrationCreate else { return false }
        } else if engine == "mariadb" {
            guard steps.allSatisfy({ step in
                !step.target.create && !step.atomic && step.sql.count == 1 &&
                    step.draft.isMariaDBMigrationUnit(schema: step.target.schema, supportingIndexAllowed: true, ordinaryTarget: step.target) &&
                    (!step.draft.hasMariaDBOrdinaryMigrationIntent || (step.matchesMariaDBOrdinaryMigration &&
                        draft.objects.contains { $0.id == step.objectId && $0.target == step.target && $0.draft == step.draft })) &&
                    (step.draft.mariaDBSupportingMigrationIndex == nil || step.matchesMariaDBSupportingMigrationIndex)
            }) else { return false }
            for object in draft.objects where object.draft.hasMariaDBOrdinaryMigrationIntent {
                let units = steps.indices.filter { steps[$0].objectId == object.id }
                guard units.count == 1, let position = units.first, steps[position].matchesMariaDBOrdinaryMigration,
                      object.after.allSatisfy({ prerequisite in steps[..<position].contains { $0.objectId == prerequisite } }) else { return false }
            }
        }
        let ids = Set(draft.objects.map(\.id) + draft.repairs.map(\.id))
        let targets = baselines.map { migrationTargetKey($0.target) }
        guard Set(targets).count == targets.count, steps.allSatisfy({ ids.contains($0.objectId) }), steps.flatMap(\.sql).reduce(0, { $0 + $1.utf8.count }) <= 1_048_576 else { return false }
        let baselineMap = Dictionary(uniqueKeysWithValues: baselines.map { (migrationTargetKey($0.target), $0.fingerprint) })
        var identities: [Data: String] = [:]
        var prior: [String] = []
        for step in steps {
            guard step.before.count == baselines.count, step.after.count == baselines.count else { return false }
            for expectations in [step.before, step.after] {
                guard Set(expectations.map { migrationTargetKey($0.target) }) == Set(targets) else { return false }
                for value in expectations {
                    let key = migrationTargetKey(value.target)
                    guard baselineMap[key] == value.initialFingerprint else { return false }
                    if let retained = identities[key], retained != value.identityDigest { return false }
                    identities[key] = value.identityDigest
                }
            }
            guard step.before.allSatisfy({ $0.afterSteps == prior }), step.after.allSatisfy({ $0.afterSteps == prior + [step.id] }) else { return false }
            prior.append(step.id)
        }
        return true
    }
}
extension StructureMigrationStepOutcome {
    var valid: Bool {
        guard migrationID(id), ["notStarted", "applied", "failed", "partiallyApplied", "outcomeUnknown"].contains(state), !statements.isEmpty, statements.count <= 64, statements.allSatisfy({ ["notStarted", "applied", "failed", "rolledBack", "unknown"].contains($0.state) && ($0.message?.utf8.count ?? 0) <= 4096 }), message.map({ migrationText($0) }) ?? true, (observed?.count ?? 0) <= 32, observed?.allSatisfy(\.valid) ?? true else { return false }
        let unknown = statements.contains { $0.state == "unknown" }
        switch state {
        case "notStarted": return statements.allSatisfy { $0.state == "notStarted" }
        case "applied": return statements.allSatisfy { $0.state == "applied" }
        case "outcomeUnknown": return unknown
        case "partiallyApplied": return !unknown && statements.contains { $0.state == "applied" }
        default: return !unknown && statements.contains { $0.state != "applied" }
        }
    }
}
extension StructureMigrationOutcome {
    var valid: Bool {
        guard migrationID(planId), migrationID(executionId), ["applying", "applied", "failed", "partiallyApplied", "outcomeUnknown", "cancelled"].contains(state), !steps.isEmpty, steps.count <= 96, steps.allSatisfy(\.valid), Set(steps.map(\.id)).count == steps.count else { return false }
        if duckDBAtomicCreate != nil || duckDBAtomicCreateAppend != nil { return DuckDBAtomicCreateMigrationAdmission.admitsOutcome(self) }
        let lostAggregate = state == "outcomeUnknown" && steps.allSatisfy { $0.state == "outcomeUnknown" && $0.statements.allSatisfy { $0.state == "unknown" } }
        var stopped = false
        for step in steps {
            if !lostAggregate && stopped && step.state != "notStarted" { return false }
            if step.state != "applied" { stopped = true }
        }
        let unknown = steps.contains { $0.state == "outcomeUnknown" }
        let applied = steps.flatMap(\.statements).contains { $0.state == "applied" }
        switch state {
        case "applied": return steps.allSatisfy { $0.state == "applied" }
        case "outcomeUnknown": return unknown
        case "partiallyApplied": return applied && !unknown
        case "failed", "cancelled": return !applied && !unknown
        default: return !unknown
        }
    }
}
extension StructureMigrationExport {
    var valid: Bool { version == 1 && draft.valid && migrationText(sql, limit: 1_114_112) && sql.hasPrefix("-- DBeer reviewed migration: MANUAL execution.") }
}
extension StructureMigrationReply {
    var valid: Bool {
        if let duckDBInspection {
            return plan == nil && draft == nil && outcome == nil && observed == nil && self.export == nil &&
                duckDBInspection.matches(duckDBInspection.request)
        }
        return (plan?.valid ?? true) && (draft?.valid ?? true) && (outcome?.valid ?? true) && (observed?.count ?? 0) <= 32 && (observed?.allSatisfy(\.valid) ?? true) && (self.export?.valid ?? true)
    }
}

extension StructureMigrationDraft { static func == (a: Self, b: Self) -> Bool { StructureTarget.intentBytes(a) == StructureTarget.intentBytes(b) } }
