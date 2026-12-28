import Foundation

enum StructureDraftFileError: LocalizedError {
    case invalidDocument, incompatibleTarget, changedDraft, changedDuckDB

    var errorDescription: String? {
        switch self {
        case .invalidDocument:
            "The structure draft is invalid, unsupported or exceeds its size limits."
        case .incompatibleTarget:
            "Open this draft from the same database engine, schema and table. Create-table drafts require a matching create-table editor."
        case .changedDraft:
            "The structure draft changed while the file dialog was open. Review the current draft and save again."
        case .changedDuckDB:
            "The selected DuckDB file, its write-ahead log or the table definition changed. Load the current structure and review the changes again."
        }
    }
}

/// Portable intent deliberately excludes server baselines, execution plans and grants.
struct StructureDraftDocument: Codable, Equatable, Sendable {
    static let maximumBytes = 1_048_576
    static let currentFormatVersion = 5
    static let mariaDBExplicitCreateFormatVersion = 6
    static let mariaDBNativeStorageAppendFormatVersion = 7
    static let mariaDBTimestampHistoryFormatVersion = 8
    static let mariaDBVarcharWidenFormatVersion = 9
    static let mariaDBMixedRebuildFormatVersion = 10
    static let mariaDBDecimalNarrowingFormatVersion = 14
    static let mariaDBVarcharNarrowingFormatVersion = 11
    static let mariaDBMixedReorderFormatVersion = 12
    static let mariaDBTimestampHistoryAppendFormatVersion = 13
    static let duckDBFormatVersion = 15
    let formatVersion: Int
    let engine: DatabaseEngine
    let target: StructureTarget
    let draft: StructureDraft
    let duckDBBinding: DuckDBStructureDraftBinding?

    init(engine: DatabaseEngine, target: StructureTarget, draft: StructureDraft, duckDBBinding: DuckDBStructureDraftBinding? = nil) {
        self.duckDBBinding = duckDBBinding
        let storageAppend = engine == .mariadb && !target.create && draft.isMariaDBNativeStorageAppend
        formatVersion = engine == .duckdb ? Self.duckDBFormatVersion :
            draft.mariaDBTimestampHistoryAppend ? Self.mariaDBTimestampHistoryAppendFormatVersion :
            draft.isMariaDBMixedReorder ? Self.mariaDBMixedReorderFormatVersion :
            draft.mariaDBMixedRebuild ? Self.mariaDBMixedRebuildFormatVersion :
            draft.mariaDBDecimalNarrowing ? Self.mariaDBDecimalNarrowingFormatVersion :
            draft.mariaDBVarcharNarrowing ? Self.mariaDBVarcharNarrowingFormatVersion :
            draft.mariaDBVarcharWiden ? Self.mariaDBVarcharWidenFormatVersion :
            draft.mariaDBTimestampHistory ? Self.mariaDBTimestampHistoryFormatVersion :
            storageAppend ? Self.mariaDBNativeStorageAppendFormatVersion :
            draft.mariaDBCreateEngine == nil ? Self.currentFormatVersion : Self.mariaDBExplicitCreateFormatVersion
        self.engine = engine
        self.target = .init(schema: target.schema, table: target.table, create: target.create)
        var retained = draft
        retained.allowDestructive = nil
        if retained.backfills?.isEmpty == true { retained.backfills = nil }
        if retained.columnOrder?.isEmpty == true { retained.columnOrder = nil }
        if retained.reconstruct == false { retained.reconstruct = nil }
        // DuckDB uses v4 for a rebuild even if only nullability or names change.
        if engine != .duckdb { retained.authoringVersion = storageAppend ? 4 : retained.minimumAuthoringVersion }
        self.draft = retained
    }

    private enum CodingKeys: String, CodingKey { case formatVersion, engine, target, draft, duckDBBinding }

    init(from decoder: any Decoder) throws {
        let fields = try decoder.container(keyedBy: DraftFileCodingKey.self)
        let values = try decoder.container(keyedBy: CodingKeys.self)
        let version = try values.decode(Int.self, forKey: .formatVersion)
        var expected: Set<String> = ["formatVersion", "engine", "target", "draft"]
        if version == Self.duckDBFormatVersion { expected.insert("duckDBBinding") }
        guard Set(fields.allKeys.map(\.stringValue)) == expected else { throw StructureDraftFileError.invalidDocument }
        if version == Self.duckDBFormatVersion {
            let engine = try values.decode(DatabaseEngine.self, forKey: .engine)
            let target = try values.decode(StructureTarget.self, forKey: .target)
            let intent = try values.decode(StructureDraft.self, forKey: .draft)
            let binding = try values.decode(DuckDBStructureDraftBinding.self, forKey: .duckDBBinding)
            guard engine == .duckdb, target.reconcile == nil, intent.allowDestructive == nil else {
                throw StructureDraftFileError.invalidDocument
            }
            self.init(engine: engine, target: target, draft: intent, duckDBBinding: binding)
            guard self.draft == intent, self.valid else { throw StructureDraftFileError.invalidDocument }
            return
        }
        guard [1, 2, 3, 4, Self.currentFormatVersion, Self.mariaDBExplicitCreateFormatVersion, Self.mariaDBNativeStorageAppendFormatVersion, Self.mariaDBTimestampHistoryFormatVersion,
               Self.mariaDBVarcharWidenFormatVersion, Self.mariaDBMixedRebuildFormatVersion, Self.mariaDBVarcharNarrowingFormatVersion, Self.mariaDBMixedReorderFormatVersion, Self.mariaDBTimestampHistoryAppendFormatVersion, Self.mariaDBDecimalNarrowingFormatVersion].contains(version) else {
            throw StructureDraftFileError.invalidDocument
        }
        let target = try values.decode(StructureTarget.self, forKey: .target)
        guard target.reconcile == nil else { throw StructureDraftFileError.invalidDocument }
        var draft = try values.decode(StructureDraft.self, forKey: .draft)
        let engine = try values.decode(DatabaseEngine.self, forKey: .engine)
        guard (version == Self.mariaDBExplicitCreateFormatVersion) == (draft.mariaDBCreateEngine != nil) else {
            throw StructureDraftFileError.invalidDocument
        }
        guard (version == Self.mariaDBTimestampHistoryFormatVersion) == draft.mariaDBTimestampHistory else {
            throw StructureDraftFileError.invalidDocument
        }
        guard (version == Self.mariaDBTimestampHistoryAppendFormatVersion) == draft.mariaDBTimestampHistoryAppend else {
            throw StructureDraftFileError.invalidDocument
        }
        guard (version == Self.mariaDBMixedRebuildFormatVersion) == (draft.mariaDBMixedRebuild && draft.reconstruct == true),
              (version == Self.mariaDBMixedReorderFormatVersion) == draft.isMariaDBMixedReorder else {
            throw StructureDraftFileError.invalidDocument
        }
        guard (version == Self.mariaDBVarcharWidenFormatVersion) == draft.mariaDBVarcharWiden else {
            throw StructureDraftFileError.invalidDocument
        }
        guard (version == Self.mariaDBDecimalNarrowingFormatVersion) == draft.mariaDBDecimalNarrowing else {
            throw StructureDraftFileError.invalidDocument
        }
        guard (version == Self.mariaDBVarcharNarrowingFormatVersion) == draft.mariaDBVarcharNarrowing else {
            throw StructureDraftFileError.invalidDocument
        }
        if version == Self.mariaDBNativeStorageAppendFormatVersion {
            guard engine == .mariadb, !target.create, draft.isMariaDBNativeStorageAppend else { throw StructureDraftFileError.invalidDocument }
        }
        if version < 5 {
            let intent = try values.nestedContainer(keyedBy: DraftFileCodingKey.self, forKey: .draft)
            guard !intent.allKeys.contains(where: { ["backfills", "columnOrder", "reconstruct"].contains($0.stringValue) }),
                  draft.authoringVersion != 5 else { throw StructureDraftFileError.invalidDocument }
        }
        if version < 4 {
            let intent = try values.nestedContainer(keyedBy: DraftFileCodingKey.self, forKey: .draft)
            guard !intent.allKeys.contains(where: { $0.stringValue == "dropTable" }) else { throw StructureDraftFileError.invalidDocument }
            if let key = DraftFileCodingKey(stringValue: "changes"), intent.contains(key) {
                var changes = try intent.nestedUnkeyedContainer(forKey: key)
                while !changes.isAtEnd {
                    let change = try changes.nestedContainer(keyedBy: DraftFileCodingKey.self)
                    guard !change.allKeys.contains(where: { ["drop", "usingExpression", "unsigned", "charset", "collation"].contains($0.stringValue) }) else { throw StructureDraftFileError.invalidDocument }
                }
            }
        }
        guard [nil, 2, 3, 4, 5].contains(draft.authoringVersion),
              !draft.requiresReconstructionAuthoring || draft.authoringVersion == 5,
              !draft.requiresDestructiveAuthoring || [4, 5].contains(draft.authoringVersion),
              !draft.requiresIndexAuthoring || [3, 4, 5].contains(draft.authoringVersion) else { throw StructureDraftFileError.invalidDocument }
        guard (version != 1 || !draft.requiresAuthoringV2 && !draft.requiresIndexAuthoring && !draft.requiresDestructiveAuthoring && draft.authoringVersion == nil),
              (version >= 3 || !draft.requiresIndexAuthoring && draft.authoringVersion != 3),
              (version >= 4 || !draft.requiresDestructiveAuthoring && draft.authoringVersion != 4) else { throw StructureDraftFileError.invalidDocument }
        if version != Self.mariaDBNativeStorageAppendFormatVersion && draft.isMariaDBNativeStorageAppend {
            draft.authoringVersion = draft.minimumAuthoringVersion
        }
        self.init(engine: engine, target: target, draft: draft)
        guard valid else { throw StructureDraftFileError.invalidDocument }
    }

    var valid: Bool {
        if engine == .duckdb {
            return formatVersion == Self.duckDBFormatVersion && duckDBBinding?.admits(target: target, draft: draft) == true
        }
        guard duckDBBinding == nil else { return false }
        guard [.postgresql, .mysql, .mariadb, .sqlite].contains(engine), draft.numericScalePermitted(for: engine),
              StructureTarget.identifier(target.schema),
              StructureTarget.identifier(target.table) || target.create && target.table.isEmpty,
              draft.columns.count <= 128,
              [nil, 2, 3, 4, 5].contains(draft.authoringVersion),
              draft.renameTable.map(Self.name) ?? true,
              (draft.changes?.count ?? 0) + (draft.indexes?.count ?? 0) + (draft.keys?.count ?? 0) <= 64,
              (draft.backfills?.count ?? 0) <= 128, (draft.columnOrder?.count ?? 0) <= 128,
              (draft.backfills ?? []).allSatisfy({ Self.name($0.column) && Self.text($0.expression, maximum: 4096) }),
              (draft.columnOrder ?? []).allSatisfy(Self.name) else { return false }
        guard draft.mariaDBCreateEngine == nil || (engine == .mariadb && target.create && draft.hasMariaDBExplicitCreateShape) else { return false }
        guard !draft.mariaDBTimestampHistory || (engine == .mariadb && target.create && draft.hasMariaDBTimestampHistoryShape) else { return false }
        guard !draft.mariaDBDecimalNarrowing || (engine == .mariadb && !target.create && draft.mariaDBDecimalNarrowingChange != nil) else { return false }
        guard !draft.mariaDBVarcharNarrowing || (engine == .mariadb && !target.create && draft.mariaDBVarcharNarrowingChange != nil) else { return false }
        guard !draft.mariaDBVarcharWiden || (engine == .mariadb && !target.create && draft.mariaDBVarcharWidenChange != nil) else { return false }
        guard !draft.mariaDBTimestampHistoryAppend || (engine == .mariadb && !target.create && draft.mariaDBTimestampHistoryAppendColumn != nil) else { return false }
        guard !draft.mariaDBMixedRebuild || (engine == .mariadb && !target.create && draft.hasMariaDBMixedRebuildIntent) else { return false }
        // Incomplete editor fields remain saveable, while imported collections and text stay bounded.
        return draft.columns.allSatisfy { column in
            Self.name(column.name) && Self.type(column.type) && Self.defaultValue(column.default) && Self.generation(column.generated) && Self.identity(column.identity)
        } && (draft.changes ?? []).allSatisfy { change in
            Self.name(change.name) && (change.type.map(Self.type) ?? true) &&
                (change.default.map(Self.defaultValue) ?? true) && (change.renameTo.map(Self.name) ?? true) && Self.generation(change.generated) && Self.identity(change.identity) &&
                Self.text(change.usingExpression, maximum: 4096) && (change.charset.map(Self.name) ?? true) &&
                (change.collation.map { Self.name($0.schema) && Self.name($0.name) } ?? true)
        } && (draft.indexes ?? []).allSatisfy { index in
            ["add", "drop", "replace"].contains(index.action) && Self.name(index.name) &&
                Self.names(index.columns ?? []) && (index.definition.map { index.columns == nil && Self.indexDefinition($0) } ?? true)
        } && (draft.keys ?? []).allSatisfy { key in
            ["add", "drop", "replace"].contains(key.action) &&
                ["primary", "unique", "foreign"].contains(key.kind) && Self.name(key.name) &&
                Self.names(key.columns ?? []) && Self.names(key.referenceColumns ?? []) &&
                (key.reference.map { Self.name($0.schema) && Self.name($0.table) && !$0.create && $0.reconcile != true } ?? true) &&
                (key.onUpdate.map { $0.isEmpty || StructureKeyEdit.actions.contains($0) } ?? true) &&
                (key.onDelete.map { $0.isEmpty || StructureKeyEdit.actions.contains($0) } ?? true)
        }
    }

    private static func name(_ value: String) -> Bool { value.utf8.count <= 63 && !value.contains("\0") }
    private static func names(_ values: [String]) -> Bool { values.count <= 32 && values.allSatisfy(name) }
    private static func type(_ value: StructureDataType) -> Bool {
        ["integer", "bigint", "boolean", "text", "real", "blob", "any", "sqliteNumeric", "varchar", "numeric", "reference"].contains(value.kind) &&
            (value.reference.map { name($0.schema) && name($0.name) } ?? true) &&
            [value.length, value.precision, value.scale].allSatisfy { $0.map { (-1_000_000...1_000_000).contains($0) } ?? true }
    }
    private static func indexDefinition(_ value: StructureIndexDefinition) -> Bool {
        name(value.method) && value.terms.count <= 32 && names(value.includes ?? []) &&
            text(value.predicate, maximum: 4096) && indexOptions(value.options) && value.terms.allSatisfy { term in
                (term.column.map(name) ?? true) && text(term.expression, maximum: 4096) &&
                    (term.prefixLength.map { (-65_535...65_535).contains($0) } ?? true) &&
                    [term.collation, term.opclass].allSatisfy { $0.map { name($0.schema) && name($0.name) } ?? true } && indexOptions(term.options)
            }
    }
    private static func indexOptions(_ values: [StructureIndexOption]?) -> Bool {
        (values?.count ?? 0) <= 32 && (values ?? []).allSatisfy { name($0.name) && text($0.value, maximum: 1024) }
    }
    private static func text(_ value: String?, maximum: Int) -> Bool { value.map { $0.utf8.count <= maximum && !$0.contains("\0") } ?? true }
    private static func defaultValue(_ value: StructureDefault) -> Bool {
        ["none", "null", "text", "numeric", "boolean", "expression"].contains(value.kind) &&
            (value.value.map { $0.utf8.count <= 4096 && !$0.contains("\0") } ?? true)
    }

    private static func generation(_ value: StructureGeneration?) -> Bool {
        guard let value else { return true }
        return ["none", "stored", "virtual"].contains(value.storage) && (value.expression.map { $0.utf8.count <= 4096 && !$0.contains("\0") } ?? true)
    }
    private static func identity(_ value: StructureIdentity?) -> Bool {
        guard let value else { return true }
        return ["none", "always", "byDefault", "autoIncrement"].contains(value.kind) &&
            [value.start, value.increment, value.minimum, value.maximum, value.cache].allSatisfy { $0.map { $0.utf8.count <= 64 && !$0.contains("\0") } ?? true }
    }

    static func == (lhs: Self, rhs: Self) -> Bool {
        lhs.formatVersion == rhs.formatVersion && lhs.engine == rhs.engine && lhs.target == rhs.target &&
            lhs.draft == rhs.draft && lhs.duckDBBinding == rhs.duckDBBinding
    }
}

struct DraftFileCodingKey: CodingKey {
    var stringValue: String
    var intValue: Int? { nil }
    init?(stringValue: String) { self.stringValue = stringValue }
    init?(intValue: Int) { nil }
}

struct LoadedStructureDraft: Sendable {
    let document: StructureDraftDocument
    let version: SQLFileVersion
}

enum StructureDraftStore {
    static func text(_ document: StructureDraftDocument) throws -> String {
        guard document.valid else { throw StructureDraftFileError.invalidDocument }
        let encoder = JSONEncoder()
        encoder.outputFormatting = [.prettyPrinted, .sortedKeys, .withoutEscapingSlashes]
        let data = try encoder.encode(document)
        guard data.count < StructureDraftDocument.maximumBytes else { throw StructureDraftFileError.invalidDocument }
        return String(decoding: data, as: UTF8.self) + "\n"
    }

    static func read(_ url: URL) throws -> LoadedStructureDraft {
        let file = try SQLFileBinding.read(url, maximumBytes: StructureDraftDocument.maximumBytes)
        let data = Data(file.text.utf8)
        try ExactJSONKeys.validate(data, maximumBytes: StructureDraftDocument.maximumBytes)
        let document = try JSONDecoder().decode(StructureDraftDocument.self, from: data)
        return .init(document: document, version: file.version)
    }

    static func destinationVersion(_ url: URL, maximumBytes: Int = 2_097_152) throws -> SQLFileVersion? {
        if !FileManager.default.fileExists(atPath: url.path) { return nil }
        return try SQLFileBinding.read(url, maximumBytes: maximumBytes).version
    }

    static func write(_ document: StructureDraftDocument, to url: URL, expectedVersion: SQLFileVersion?) throws -> SQLFileVersion {
        try SQLFileBinding.write(text(document), to: url, expectedVersion: expectedVersion).version
    }

    static func sql(_ plan: StructurePlan) throws -> String {
        guard plan.valid else { throw StructureDraftFileError.invalidDocument }
        let target = (plan.target.schema + "." + plan.target.table).components(separatedBy: .newlines).map { "-- " + $0 }
        let warnings = (plan.risks + plan.consequences.map { $0.object + ": " + $0.message }).flatMap { $0.components(separatedBy: .newlines) }.map { "-- Warning: " + $0 }
        let header = ["-- DBeer reviewed structure SQL"] + target + [
                      "-- Captured plan. Review the current target before executing.",
                      "-- Steps can commit independently on engines with implicit DDL commits."] + warnings
        let steps = plan.sql.enumerated().map { index, sql in "-- Step \(index + 1)\n" + sql }
        return header.joined(separator: "\n") + "\n\n" + steps.joined(separator: "\n\n") + "\n"
    }
}
