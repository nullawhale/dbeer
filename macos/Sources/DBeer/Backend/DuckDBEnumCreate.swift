import Foundation

/// A new named type and its final nullable column. DuckDB retains the
/// dictionary on the column but does not retain its original type name.
struct DuckDBEnum: Codable, Equatable, Sendable {
    var name: String
    var column: String
    var labels: [String]

    static func == (lhs: Self, rhs: Self) -> Bool {
        lhs.name.utf8.elementsEqual(rhs.name.utf8) && lhs.column.utf8.elementsEqual(rhs.column.utf8) &&
            lhs.labels.count == rhs.labels.count && zip(lhs.labels, rhs.labels).allSatisfy { $0.utf8.elementsEqual($1.utf8) }
    }

    var dictionary: String? {
        guard (1...63).contains(name.utf8.count), let first = name.utf8.first, (97...122).contains(first),
              name.utf8.allSatisfy({ (97...122).contains($0) || (48...57).contains($0) || $0 == 95 }),
              StructureTarget.identifier(column), let sql = DuckDBSchemaObject.enumType(labels),
              sql.utf8.count <= 16_384 else { return nil }
        return sql
    }

    var observed: StructureObservedColumn {
        .init(name: column, nativeType: "ENUM", nullable: true, canModify: false)
    }

    func distinct(from names: [String]) -> Bool {
        let folded = DuckDBReconstructionAdmission.folded(column)
        return !names.contains(where: { DuckDBReconstructionAdmission.folded($0) == folded })
    }

    func validObservation(_ columns: [StructureObservedColumn], keys: [StructureKey], table: String) -> Bool {
        guard dictionary != nil, (2...DuckDBStructureCreateAdmission.maximumColumns).contains(columns.count),
              let last = columns.last, StructureTarget.intentBytes(last) == StructureTarget.intentBytes(observed) else { return false }
        let plain = Array(columns.dropLast())
        return distinct(from: plain.map(\.name)) && DuckDBColumnDefinition.validObservation(plain, keys: keys, table: table)
    }
}

extension DuckDBEnum {
    private enum CodingKeys: String, CodingKey { case name, column, labels }

    init(from decoder: any Decoder) throws {
        let c = try migrationKeys(decoder, CodingKeys.self, allowed: ["name", "column", "labels"])
        name = try c.decode(String.self, forKey: .name)
        column = try c.decode(String.self, forKey: .column)
        labels = try c.decode([String].self, forKey: .labels)
        guard dictionary != nil else { throw BackendTransportError(.invalidMessage) }
    }
}

enum DuckDBEnumCreate {
    static let capability = "duckdbEnumCreateV1"
    static let limit = "Create a named ENUM and a new table in main. The last column is nullable and uses the new type."
    static let risk = "Create both objects in one DuckDB transaction. Label order determines ENUM comparisons."

    static var initialDraft: StructureDraft {
        var draft = DuckDBStructureCreateAdmission.draft(primary: "id", value: "label")
        draft.authoringVersion = 2
        draft.columns.removeLast()
        draft.duckDBEnum = .init(name: "", column: "state", labels: ["new", "closed"])
        return draft
    }

    static func validIntent(_ draft: StructureDraft, table: String = "") -> Bool {
        guard let type = draft.duckDBEnum, type.dictionary != nil, draft.duckDBSequence == nil,
              draft.columns.count < DuckDBStructureCreateAdmission.maximumColumns,
              type.distinct(from: draft.columns.map(\.name)) else { return false }
        var plain = draft
        plain.duckDBEnum = nil
        return DuckDBStructureCreateAdmission.validConstraints(plain, table: table)
    }

    static func projectedColumns(_ draft: StructureDraft) -> [StructureObservedColumn]? {
        guard let type = draft.duckDBEnum, validIntent(draft) else { return nil }
        let columns = draft.columns.compactMap(DuckDBColumnDefinition.observation)
        guard columns.count == draft.columns.count else { return nil }
        return columns + [type.observed]
    }

    static func validBaseline(_ baseline: StructureBaseline) -> Bool {
        var plain = baseline
        if baseline.target.create {
            guard baseline.duckDBEnum == nil, baseline.limitations == [limit] else { return false }
            plain.limitations = [DuckDBStructureCreateAdmission.limitation]
        } else {
            guard baseline.limitations == [risk], let type = baseline.duckDBEnum, let keys = baseline.keys,
                  type.validObservation(baseline.columns, keys: keys, table: baseline.target.table) else { return false }
            plain.columns.removeLast()
            plain.duckDBEnum = nil
            plain.limitations = [DuckDBStructureCreateAdmission.constraintsRisk]
        }
        return DuckDBStructureCreateAdmission.validBaselineShape(plain)
    }

    static func sql(_ draft: StructureDraft, target: StructureTarget, catalog: String) -> String? {
        guard DuckDBStructureCreateAdmission.target(target), validIntent(draft, table: target.table),
              let type = draft.duckDBEnum, let dictionary = type.dictionary,
              let keys = DuckDBStructureCreateAdmission.definitions(DuckDBStructureCreateAdmission.observedKeys(draft),
                  quote: DuckDBColumnDefinition.quote) else { return nil }
        var parts = draft.columns.compactMap { DuckDBColumnDefinition.sql($0, in: draft.columns) }
        guard parts.count == draft.columns.count else { return nil }
        let prefix = DuckDBColumnDefinition.quote(catalog) + ".\"main\"."
        let typeName = prefix + DuckDBColumnDefinition.quote(type.name)
        parts.append(DuckDBColumnDefinition.quote(type.column) + " " + typeName)
        let table = prefix + DuckDBColumnDefinition.quote(target.table)
        return "CREATE TYPE \(typeName) AS \(dictionary);\n" +
            "CREATE TABLE \(table) (" + (parts + keys).joined(separator: ", ") + ");"
    }

    static func matchesPlan(_ plan: StructurePlan, _ draft: StructureDraft, _ baseline: StructureBaseline) -> Bool {
        guard plan.valid, validBaseline(baseline), let catalog = baseline.duckDBCatalog,
              let text = sql(draft, target: baseline.target, catalog: catalog),
              plan.baselineId.utf8.elementsEqual(baseline.id.utf8), plan.target == baseline.target,
              plan.sql.count == 1, plan.risks == [risk], plan.sql[0].utf8.elementsEqual(text.utf8),
              (plan.destructive == true) == DuckDBColumnDefinition.requiresConfirmation(draft),
              plan.resultTarget == nil, !plan.droppedTarget, plan.consequences.isEmpty, plan.validationChecks.isEmpty else { return false }
        return true
    }

    static func observes(_ observed: StructureBaseline, target: StructureTarget, draft: StructureDraft) -> Bool {
        guard observed.valid, observed.engine == "duckdb", validBaseline(observed), observed.duckDBEnum == draft.duckDBEnum,
              observed.target == .init(schema: target.schema, table: target.table, create: false),
              validIntent(draft, table: target.table), let columns = projectedColumns(draft) else { return false }
        return StructureTarget.intentBytes(observed.columns) == StructureTarget.intentBytes(columns) &&
            StructureTarget.intentBytes(observed.keys) == StructureTarget.intentBytes(DuckDBStructureCreateAdmission.observedKeys(draft))
    }
}
