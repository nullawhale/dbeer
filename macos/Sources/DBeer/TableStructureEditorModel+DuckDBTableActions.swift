import Foundation

extension TableStructureEditorModel {
    var isDuckDBTableAction: Bool { duckDBStructureScope == .tableActions }

    var canRenameDuckDBTable: Bool {
        isDuckDBTableAction && baseline?.indexes == []
    }

    private var canEditDuckDBTableAction: Bool {
        isDuckDBTableAction && !isBusy && !closing && !invalidated && outcome == nil && baseline != nil
    }

    func setDuckDBTableRename(_ name: String) {
        guard canEditDuckDBTableAction, canRenameDuckDBTable else { return }
        draft = name.isEmpty ? .init(columns: []) : DuckDBTableActions.rename(name)
    }

    func setDuckDBTableRemoval(_ selected: Bool) {
        guard canEditDuckDBTableAction else { return }
        draft = selected ? DuckDBTableActions.drop : .init(columns: [])
    }
}
