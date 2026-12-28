import Foundation

extension TableStructureEditorModel {
    private var canEditDuckDBColumns: Bool {
        isDuckDBReconstruction && baseline != nil && outcome == nil && !isBusy && !closing && !invalidated
    }

    var canAppendDuckDBRebuildColumn: Bool {
        guard canEditDuckDBColumns, draft.authoringVersion == 4, let baseline else { return false }
        let dropped = draft.changes?.filter(\.drop).count ?? 0
        return baseline.columns.count - dropped + draft.columns.count < DuckDBStructureCreateAdmission.maximumColumns
    }

    func beginDuckDBColumnEdits() {
        guard canEditDuckDBColumns, draft.authoringVersion != 4 else { return }
        draft = DuckDBReconstructionAdmission.columnDraft()
    }

    func duckDBChange(for name: String) -> StructureColumnChange {
        draft.changes?.first { $0.name.utf8.elementsEqual(name.utf8) } ?? .init(name: name)
    }

    func editDuckDBColumn(_ name: String, edit: (inout StructureColumnChange) -> Void) {
        guard canEditDuckDBColumns, draft.authoringVersion == 4,
              let original = baseline?.columns.first(where: { $0.name.utf8.elementsEqual(name.utf8) }) else { return }
        var changes = (draft.changes ?? []).filter { !$0.name.utf8.elementsEqual(name.utf8) }
        var change = duckDBChange(for: name)
        edit(&change)
        guard change.name.utf8.elementsEqual(name.utf8) else { return }
        if change.renameTo?.utf8.elementsEqual(name.utf8) == true { change.renameTo = nil }
        if change.nullable == original.nullable { change.nullable = nil }
        if let value = change.default, let previous = DuckDBColumnDefinition.storedColumn(original),
           value.kind == previous.default.kind && value.value.map({ Data($0.utf8) }) == previous.default.value.map({ Data($0.utf8) }) {
            change.default = nil
        }
        if change.drop { change = .init(name: name, drop: true) }
        if change != .init(name: name) { changes.append(change) }
        draft = DuckDBReconstructionAdmission.columnDraft(changes: changes, columns: draft.columns)
    }

    func appendDuckDBRebuildColumn() {
        guard canAppendDuckDBRebuildColumn else { return }
        draft.columns.append(Self.emptyColumn)
    }

    func editDuckDBRebuildColumn(at index: Int, edit: (inout StructureColumn) -> Void) {
        guard canEditDuckDBColumns, draft.authoringVersion == 4, draft.columns.indices.contains(index) else { return }
        edit(&draft.columns[index])
    }

    func removeDuckDBRebuildColumn(at index: Int) {
        guard canEditDuckDBColumns, draft.authoringVersion == 4, draft.columns.indices.contains(index) else { return }
        draft.columns.remove(at: index)
    }
}
