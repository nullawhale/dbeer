import Foundation

extension DuckDBStructureCreateAdmission {
    static let constraintsRisk = "Create a persistent table with the reviewed column requirements and ordered constraints. A table without a primary key cannot be edited in the grid."

    static func risk(_ draft: StructureDraft) -> String {
        if draft.authoringVersion == 2 { return constraintsRisk }
        return validDraft(draft) ? limitation : typedLimitation
    }

    static func observedKeys(_ draft: StructureDraft) -> [StructureKey] {
        (draft.keys ?? []).map { edit in
            .init(kind: edit.kind, name: edit.name, columns: edit.columns ?? [], reference: edit.reference,
                  referenceColumns: edit.referenceColumns, onUpdate: edit.onUpdate, onDelete: edit.onDelete, supported: false)
        }
    }

    static func validConstraints(_ draft: StructureDraft, table: String = "") -> Bool {
        guard draft.valid, (1...maximumColumns).contains(draft.columns.count), draft.keys?.isEmpty != true,
              draft == .init(columns: draft.columns, keys: draft.keys, authoringVersion: 2),
              draft.keys?.allSatisfy({ $0.action == "add" }) != false else { return false }
        return DuckDBColumnDefinition.valid(draft.columns, keys: observedKeys(draft), table: table)
    }

    static func definitions(_ keys: [StructureKey], quote: (String) -> String) -> [String]? {
        var result: [String] = []
        for key in keys {
            let local = key.columns.map(quote).joined(separator: ", ")
            switch key.kind {
            case "primary": result.append("PRIMARY KEY (\(local))")
            case "unique": result.append("UNIQUE (\(local))")
            case "foreign":
                guard let table = key.reference?.table, let target = key.referenceColumns else { return nil }
                result.append("FOREIGN KEY (\(local)) REFERENCES \(quote(table)) (\(target.map(quote).joined(separator: ", ")))")
            default: return nil
            }
        }
        return result
    }
}
