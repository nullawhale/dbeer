import Foundation

struct DuckDBSequence: Codable, Equatable, Sendable {
    var name: String
    var column: String

    static func == (lhs: Self, rhs: Self) -> Bool {
        lhs.name.utf8.elementsEqual(rhs.name.utf8) && lhs.column.utf8.elementsEqual(rhs.column.utf8)
    }

    var expression: String? {
        guard (1...63).contains(name.utf8.count), let first = name.utf8.first, (97...122).contains(first),
              name.utf8.allSatisfy({ (97...122).contains($0) || (48...57).contains($0) || $0 == 95 }),
              StructureTarget.identifier(column) else { return nil }
        return "nextval('main." + name + "')"
    }

    static func eligible(_ column: StructureColumn) -> Bool {
        column.type == .init(kind: "bigint") && column.default == .init(kind: "none") &&
            column.generated == nil && column.identity == nil && StructureTarget.identifier(column.name)
    }
}

extension DuckDBSequence {
    private enum CodingKeys: String, CodingKey { case name, column }
    init(from decoder: any Decoder) throws {
        let c = try migrationKeys(decoder, CodingKeys.self, allowed: ["name", "column"])
        name = try c.decode(String.self, forKey: .name)
        column = try c.decode(String.self, forKey: .column)
        guard expression != nil else { throw BackendTransportError(.invalidMessage) }
    }
}

enum DuckDBSequenceCreate {
    static let capability = "duckdbSequenceCreateV1"
    static let limit = "Create a new sequence and a new table in main. Choose a BIGINT column without a default or a generated expression."
    static let risk = "Create both objects in one DuckDB transaction. The new sequence starts at 1. Future allocations may leave gaps."

    static var initialDraft: StructureDraft {
        var draft = DuckDBStructureCreateAdmission.draft(primary: "id", value: "label")
        draft.authoringVersion = 2
        draft.columns[1].type = .init(kind: "text")
        draft.duckDBSequence = .init(name: "", column: "id")
        return draft
    }

    static func validIntent(_ draft: StructureDraft, table: String = "") -> Bool {
        guard let sequence = draft.duckDBSequence, sequence.expression != nil,
              draft.columns.contains(where: { $0.name.utf8.elementsEqual(sequence.column.utf8) && DuckDBSequence.eligible($0) }) else { return false }
        var plain = draft
        plain.duckDBSequence = nil
        return DuckDBStructureCreateAdmission.validConstraints(plain, table: table)
    }

    static func projectedColumns(_ draft: StructureDraft) -> [StructureObservedColumn]? {
        guard let sequence = draft.duckDBSequence, let expression = sequence.expression, validIntent(draft) else { return nil }
        var columns = draft.columns.compactMap(DuckDBColumnDefinition.observation)
        guard columns.count == draft.columns.count,
              let index = columns.firstIndex(where: { $0.name.utf8.elementsEqual(sequence.column.utf8) }) else { return nil }
        columns[index].defaultExpression = expression
        return columns
    }

    static func sequence(_ columns: [StructureObservedColumn]) -> DuckDBSequence? {
        let matches = columns.indices.filter { columns[$0].defaultExpression?.hasPrefix("nextval(") == true }
        guard matches.count == 1, let index = matches.first, let expression = columns[index].defaultExpression,
              columns[index].nativeType == "BIGINT", columns[index].duckDBGeneratedExpression == nil else { return nil }
        let name = String(expression.dropFirst("nextval('main.".count).dropLast(2))
        let sequence = DuckDBSequence(name: name, column: columns[index].name)
        guard sequence.expression?.utf8.elementsEqual(expression.utf8) == true else { return nil }
        return sequence
    }

    static func removingSequence(_ columns: [StructureObservedColumn]) -> [StructureObservedColumn]? {
        guard let sequence = sequence(columns),
              let index = columns.firstIndex(where: { $0.name.utf8.elementsEqual(sequence.column.utf8) }) else { return nil }
        var result = columns
        result[index].defaultExpression = nil
        return result
    }

    static func validBaseline(_ baseline: StructureBaseline) -> Bool {
        var plain = baseline
        if baseline.target.create {
            guard baseline.limitations == [limit] else { return false }
            plain.limitations = [DuckDBStructureCreateAdmission.limitation]
        } else {
            guard baseline.limitations == [risk], let columns = removingSequence(baseline.columns) else { return false }
            plain.columns = columns
            plain.limitations = [DuckDBStructureCreateAdmission.constraintsRisk]
        }
        return DuckDBStructureCreateAdmission.validBaselineShape(plain)
    }

    static func sql(_ draft: StructureDraft, target: StructureTarget, catalog: String) -> String? {
        guard DuckDBStructureCreateAdmission.target(target), validIntent(draft, table: target.table),
              let sequence = draft.duckDBSequence, let expression = sequence.expression,
              let keys = DuckDBStructureCreateAdmission.definitions(DuckDBStructureCreateAdmission.observedKeys(draft),
                  quote: DuckDBColumnDefinition.quote) else { return nil }
        var parts: [String] = []
        for column in draft.columns {
            guard var definition = DuckDBColumnDefinition.sql(column, in: draft.columns) else { return nil }
            if column.name.utf8.elementsEqual(sequence.column.utf8) { definition += " DEFAULT " + expression }
            parts.append(definition)
        }
        let prefix = DuckDBColumnDefinition.quote(catalog) + ".\"main\"."
        let sequenceName = prefix + DuckDBColumnDefinition.quote(sequence.name)
        let table = prefix + DuckDBColumnDefinition.quote(target.table)
        return "CREATE SEQUENCE \(sequenceName) INCREMENT BY 1 MINVALUE 1 MAXVALUE 9223372036854775807 START 1 NO CYCLE;\n" +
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
        guard observed.valid, observed.engine == "duckdb", validBaseline(observed),
              observed.target == .init(schema: target.schema, table: target.table, create: false),
              validIntent(draft, table: target.table), let columns = projectedColumns(draft) else { return false }
        return columns == observed.columns && observed.keys == DuckDBStructureCreateAdmission.observedKeys(draft)
    }
}
