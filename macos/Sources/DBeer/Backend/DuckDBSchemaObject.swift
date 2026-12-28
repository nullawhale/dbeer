import Foundation

// These typed definitions are available for SQL review only. In particular
// never export their scalar column draft without the attached enum dictionaries
// and sequence defaults.
struct DuckDBSchemaObject: Codable, Equatable, Sendable {
    struct Sequence: Codable, Equatable, Sendable {
        var start: Int64
        var increment: Int64
        var minimum: Int64
        var maximum: Int64
        var cycle: Bool
    }

    struct View: Codable, Equatable, Sendable {
        struct Projection: Codable, Equatable, Sendable {
            var column: String
            var alias: String?
        }
        var source: SchemaObjectRef
        var all: Bool
        var columns: [Projection]
        var comment: String?
    }

    struct Table: Codable, Equatable, Sendable {
        struct Column: Codable, Equatable, Sendable {
            var name: String
            var labels: [String]?
            var sequence: String?

            var sequenceName: String? {
                guard let sequence else { return nil }
                return sequence.utf8.starts(with: "main.".utf8) ? String(sequence.dropFirst(5)) : sequence
            }
        }
        var draft: StructureDraft
        var columns: [Column]
        var columnComments: [String?]? = nil
    }

    struct TableIndex: Codable, Equatable, Sendable {
        var table: String
        var keys: StructureIndex
    }

    var name: String
    var index: TableIndex? = nil
    var labels: [String]?
    var sequence: Sequence?
    var view: View?
    var table: Table?
    var comment: String? = nil

    private static func validName(_ name: String) -> Bool {
        DuckDBLogicalRestoreReview.Table(name: name, rowCount: 0).validName
    }

    static func enumType(_ labels: [String]) -> String? {
        guard (1...32).contains(labels.count), Set(labels.map { Data($0.utf8) }).count == labels.count,
              labels.allSatisfy({ $0.utf8.count <= 512 && !$0.contains("\0") }) else { return nil }
        let values = labels.map { "'" + $0.replacingOccurrences(of: "'", with: "''", options: .literal) + "'" }
        return "ENUM(" + values.joined(separator: ", ") + ")"
    }

    static func indexColumns(_ draft: StructureDraft, extras: [Table.Column] = []) -> [StructureObservedColumn] {
        var columns = draft.columns.compactMap(DuckDBColumnDefinition.observation)
        for i in columns.indices {
            if extras.contains(where: { $0.labels != nil && $0.name.utf8.elementsEqual(columns[i].name.utf8) }) {
                columns[i].nativeType = "ENUM"
            }
        }
        return columns
    }

    private func withComments(_ create: String, kind: String) -> String? {
        guard view == nil || comment == nil else { return nil }
        func literal(_ value: String) -> String? {
            guard value.utf8.count <= 16 * 1024, !value.utf8.contains(0) else { return nil }
            return "'" + value.replacingOccurrences(of: "'", with: "''", options: .literal) + "'"
        }
        let qualified = "main." + DuckDBColumnDefinition.quote(name)
        var statements = [create]
        if let table, let comments = table.columnComments {
            guard comments.count == table.draft.columns.count, comments.contains(where: { $0 != nil }) else { return nil }
            for (column, value) in zip(table.draft.columns, comments) {
                guard let value else { continue }
                guard let text = literal(value) else { return nil }
                let target = qualified + "." + DuckDBColumnDefinition.quote(column.name)
                statements.append("COMMENT ON COLUMN \(target) IS \(text);")
            }
        }
        if let value = view?.comment ?? comment {
            guard let text = literal(value) else { return nil }
            statements.append("COMMENT ON \(kind) \(qualified) IS \(text);")
        }
        return statements.joined(separator: "\n")
    }

    func indexSQL(columns: [StructureObservedColumn]) -> String? {
        guard let index, table == nil, labels == nil, sequence == nil, view == nil,
              StructureTarget.identifier(index.table), name.utf8.elementsEqual(index.keys.name.utf8),
              DuckDBARTIndexAdmission.validARTIndex(index.keys, columns: columns) else { return nil }
        let inputs = Set(index.keys.columns.map { Data($0.utf8) })
        guard !columns.contains(where: { inputs.contains(Data($0.name.utf8)) &&
            ($0.nativeType == "INTERVAL" || $0.duckDBGeneratedExpression != nil) }) else { return nil }
        let prefix = index.keys.unique ? "CREATE UNIQUE INDEX " : "CREATE INDEX "
        let terms = index.keys.renderARTExpressions().joined(separator: ", ")
        let create = prefix + DuckDBColumnDefinition.quote(name) + " ON \"main\"." + DuckDBColumnDefinition.quote(index.table) + " (" + terms + ");"
        return withComments(create, kind: "INDEX")
    }

    var sql: String? {
        guard index == nil, Self.validName(name), [labels != nil, sequence != nil, view != nil, table != nil].filter({ $0 }).count == 1 else { return nil }
        let qualified = "main." + DuckDBColumnDefinition.quote(name)
        if let labels, let type = Self.enumType(labels) { return withComments("CREATE TYPE \(qualified) AS \(type);", kind: "TYPE") }
        if let s = sequence {
            guard s.minimum < s.maximum, (s.minimum...s.maximum).contains(s.start), s.increment != 0 else { return nil }
            let cycle = s.cycle ? "CYCLE" : "NO CYCLE"
            let create = "CREATE SEQUENCE \(qualified) INCREMENT BY \(s.increment) MINVALUE \(s.minimum) MAXVALUE \(s.maximum) START \(s.start) \(cycle);"
            return withComments(create, kind: "SEQUENCE")
        }
        if let v = view {
            guard v.source.kind == "table", v.source.schema == "main", v.source.table == nil,
                  Self.validName(v.source.name), v.source.name != name, v.all == v.columns.isEmpty, v.columns.count <= 16 else { return nil }
            var parts: [String] = []
            var names = Set<String>()
            for p in v.columns {
                guard Self.validName(p.column), names.insert(p.alias ?? p.column).inserted else { return nil }
                var item = DuckDBColumnDefinition.quote(p.column)
                if let alias = p.alias {
                    guard Self.validName(alias) else { return nil }
                    item += " AS " + DuckDBColumnDefinition.quote(alias)
                }
                parts.append(item)
            }
            let list = v.all ? "*" : parts.joined(separator: ", ")
            let create = "CREATE VIEW \(qualified) AS SELECT \(list) FROM main." + DuckDBColumnDefinition.quote(v.source.name) + ";"
            return withComments(create, kind: "VIEW")
        }
        guard let table, table.columns.count <= 16, !table.columns.isEmpty || comment != nil || table.columnComments != nil,
              DuckDBStructureCreateAdmission.validConstraints(table.draft, table: name),
              let keys = DuckDBStructureCreateAdmission.definitions(DuckDBStructureCreateAdmission.observedKeys(table.draft),
                  quote: DuckDBColumnDefinition.quote) else { return nil }
        let enums = Set(table.columns.filter { $0.labels != nil }.map { Data($0.name.utf8) })
        for key in table.draft.keys ?? [] where key.kind == "foreign" {
            guard let local = key.columns, enums.isDisjoint(with: local.map { Data($0.utf8) }) else { return nil }
        }
        var extras = table.columns[...]
        var parts: [String] = []
        for column in table.draft.columns {
            guard var part = DuckDBColumnDefinition.sql(column, in: table.draft.columns) else { return nil }
            if let extra = extras.first, extra.name.utf8.elementsEqual(column.name.utf8) {
                guard column.generated == nil else { return nil }
                if let labels = extra.labels {
                    guard extra.sequence == nil, column.type.kind == "text", let native = Self.enumType(labels),
                          native.utf8.count <= 16 * 1024 else { return nil }
                    if column.default.kind == "text" {
                        guard let value = column.default.value, labels.contains(where: { $0.utf8.elementsEqual(value.utf8) }) else { return nil }
                    } else if !["none", "null"].contains(column.default.kind) { return nil }
                    let prefix = DuckDBColumnDefinition.quote(column.name) + " VARCHAR"
                    guard part.utf8.starts(with: prefix.utf8) else { return nil }
                    part = DuckDBColumnDefinition.quote(column.name) + " " + native + String(part.dropFirst(prefix.count))
                } else {
                    guard let sequence = extra.sequence, let sequenceName = extra.sequenceName, Self.validName(sequenceName),
                          ["integer", "bigint"].contains(column.type.kind),
                          column.default.kind == "none" else { return nil }
                    part += " DEFAULT nextval('\(sequence)')"
                }
                extras.removeFirst()
            }
            parts.append(part)
        }
        guard extras.isEmpty else { return nil }
        let create = "CREATE TABLE \"main\"." + DuckDBColumnDefinition.quote(name) + " (" + (parts + keys).joined(separator: ", ") + ");"
        return withComments(create, kind: "TABLE")
    }
}
