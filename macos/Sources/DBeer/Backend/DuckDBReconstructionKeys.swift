import Foundation

extension DuckDBReconstructionAdmission {
    static let maximumSecondaryKeys = 16

    // Observed names describe positions on a frozen baseline. DuckDB names
    // the actual constraints itself, so these labels never enter the DDL.
    private static func keyName(kind: String, position: Int) -> String {
        position == 1 ? kind.uppercased() : "\(kind.uppercased()) \(position)"
    }

    static func keyDraft(_ key: StructureKeyEdit) -> StructureDraft {
        .init(columns: [], keys: [key], allowDestructive: true)
    }

    static func foreignDraft(source: [String] = [], table: String = "", target: [String] = [], replacing: Bool = false) -> StructureDraft {
        keyDraft(.init(action: replacing ? "replace" : "add", kind: "foreign", name: "FOREIGN", columns: source,
                       reference: .init(schema: "main", table: table, create: false), referenceColumns: target,
                       onUpdate: "NO ACTION", onDelete: "NO ACTION"))
    }

    static func removeForeignKeyDraft() -> StructureDraft {
        keyDraft(.init(action: "drop", kind: "foreign", name: "FOREIGN"))
    }

    static func keyChange(_ key: StructureKey, action: String) -> StructureDraft {
        if action == "drop" { return keyDraft(.init(action: action, kind: key.kind, name: key.name)) }
        return keyDraft(.init(action: action, kind: key.kind, name: key.name, columns: key.columns, reference: key.reference,
                              referenceColumns: key.referenceColumns, onUpdate: key.onUpdate, onDelete: key.onDelete))
    }

    static func keyEdit(_ draft: StructureDraft) -> StructureKeyEdit? {
        guard draft.valid, let key = draft.keys?.first, ["foreign", "unique", "primary"].contains(key.kind),
              StructureTarget.intentBytes(draft) == StructureTarget.intentBytes(keyDraft(key)),
              (1...maximumSecondaryKeys).contains(where: { keyName(kind: key.kind, position: $0) == key.name }),
              key.kind != "primary" || key.name == "PRIMARY",
              key.action != "add" || key.name == key.kind.uppercased() else { return nil }
        if key.action == "drop" {
            return key.columns == nil && key.referenceColumns == nil ? key : nil
        }
        guard let columns = key.columns, columns.count <= 16 else { return nil }
        if key.kind == "foreign" {
            guard key.reference?.schema == "main", key.reference?.reconcile == nil,
                  key.onUpdate == "NO ACTION", key.onDelete == "NO ACTION" else { return nil }
        } else if key.referenceColumns != nil { return nil }
        return key
    }

    private static func mapping(_ key: StructureKey) -> Data? {
        var copy = key
        copy.name = key.kind.uppercased()
        return StructureTarget.intentBytes(copy)
    }

    static func validSecondaryKeys(_ keys: [StructureKey], columns: [StructureObservedColumn], tableName: String) -> Bool {
        let start = keys.first?.kind == "primary" ? 1 : 0
        guard keys.count <= maximumSecondaryKeys + start else { return false }
        let sourceNames = Set(columns.map { Data($0.name.utf8) })
        var seen = Set<Data>()
        var positions = [String: Int]()
        for key in keys.dropFirst(start) {
            positions[key.kind, default: 0] += 1
            guard key.kind != "primary", !key.supported, let position = positions[key.kind], key.name == keyName(kind: key.kind, position: position),
                  keyEdit(keyChange(key, action: "replace")) != nil,
                  key.columns.allSatisfy({ sourceNames.contains(Data($0.utf8)) }),
                  let bytes = mapping(key), seen.insert(bytes).inserted else { return false }
            if key.kind == "unique" {
                guard start == 0 || key.columns.map({ Data($0.utf8) }) != keys[0].columns.map({ Data($0.utf8) }) else { return false }
            } else if let table = key.reference?.table, folded(table) == folded(tableName) { return false }
        }
        return true
    }

    static func resultingKeys(_ baseline: StructureBaseline, _ draft: StructureDraft) -> [StructureKey]? {
        guard var keys = baseline.keys else { return nil }
        if draft.authoringVersion == 4 { return columnProjection(baseline, draft)?.keys }
        guard draft.keys != nil else { return keys }
        guard let edit = keyEdit(draft) else { return nil }
        let replacement = StructureKey(kind: edit.kind, name: edit.name, columns: edit.columns ?? [], reference: edit.reference,
                                       referenceColumns: edit.referenceColumns, onUpdate: edit.onUpdate, onDelete: edit.onDelete, supported: false)
        if edit.kind == "primary" {
            let present = keys.first?.kind == "primary"
            let required = Set(baseline.columns.filter { !$0.nullable }.map { Data($0.name.utf8) })
            guard present != (edit.action == "add"), !present || mapping(keys[0]) != mapping(replacement),
                  replacement.columns.allSatisfy({ required.contains(Data($0.utf8)) }) else { return nil }
            switch edit.action {
            case "add": keys.insert(replacement, at: 0)
            case "drop": keys.removeFirst()
            case "replace": keys[0] = replacement
            default: return nil
            }
        } else if edit.action == "add" {
            keys.append(replacement)
        } else {
            guard let index = keys.firstIndex(where: { $0.name == edit.name && $0.kind == edit.kind }),
                  mapping(keys[index]) != mapping(replacement) else { return nil }
            if edit.action == "drop" { keys.remove(at: index) } else { keys[index] = replacement }
        }
        var counts = [String: Int]()
        for index in keys.indices where keys[index].kind != "primary" {
            let kind = keys[index].kind
            counts[kind, default: 0] += 1
            keys[index].name = keyName(kind: kind, position: counts[kind, default: 0])
        }
        return DuckDBColumnDefinition.validObservation(baseline.columns, keys: keys, table: baseline.target.table) ? keys : nil
    }

    static func observesEditedKey(_ edit: StructureKeyEdit, in observed: StructureBaseline) -> Bool {
        guard edit.action != "drop" else { return edit.kind != "primary" || observed.keys?.first?.kind != "primary" }
        return observed.keys?.contains { key in
            var candidate = key
            if edit.action == "add" { candidate.name = edit.name }
            return StructureTarget.intentBytes(keyChange(candidate, action: edit.action)) == StructureTarget.intentBytes(keyDraft(edit))
        } == true
    }
}
