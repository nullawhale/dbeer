import Foundation

extension TableStructureEditorModel {
    var usesTypedDuckDBART: Bool {
        guard isDuckDBARTIndex || isDuckDBARTIndexDrop, let baseline, baseline.columns.count > 2 else { return false }
        return duckDBStructureScope?.admitsLoad(baseline) == true
    }

    private var canEditTypedART: Bool {
        usesTypedDuckDBART && !isBusy && !closing && !invalidated && outcome == nil
    }

    var typedARTColumns: [String] {
        guard let edit = draft.indexes?.first else { return [] }
        return edit.columns ?? edit.definition?.terms.compactMap(\.column) ?? []
    }

    var typedARTOrderLabels: [String] {
        let edit = draft.indexes?.first
        return StructureIndex(name: edit?.name ?? "", columns: typedARTColumns, unique: edit?.unique == true,
                              supported: false, definition: edit?.definition).displayARTTerms
    }

    private var typedARTFunctions: [Data: DuckDBARTFunction] {
        draft.indexes?.first?.definition?.artFunctions ?? [:]
    }

    func typedARTFunction(for name: String) -> DuckDBARTFunction? {
        typedARTFunctions[Data(name.utf8)]
    }

    func setTypedARTFunction(_ function: DuckDBARTFunction?, for name: String) {
        guard duckDBARTExpressionsAvailable, canEditTypedART, let edit = draft.indexes?.first,
              let column = baseline?.columns.first(where: { $0.name.utf8.elementsEqual(name.utf8) }),
              typedARTColumns.contains(where: { $0.utf8.elementsEqual(name.utf8) }),
              function?.accepts(column.nativeType) ?? true else { return }
        var functions = typedARTFunctions
        functions[Data(name.utf8)] = function
        draft = DuckDBARTIndexAdmission.typedDraft(name: edit.name, columns: typedARTColumns,
                                                  unique: edit.unique, functions: functions)
    }

    func updateTypedARTIndex(name: String, columns: [String], unique: Bool) {
        guard canEditTypedART, isDuckDBARTIndex else { return }
        draft = name.isEmpty && columns.isEmpty && !unique ? .init(columns: []) :
            DuckDBARTIndexAdmission.typedDraft(name: name, columns: columns, unique: unique ? true : nil, functions: typedARTFunctions)
    }

    func setTypedARTColumn(_ name: String, selected: Bool) {
        guard canEditTypedART, isDuckDBARTIndex,
              baseline?.columns.contains(where: { $0.name.utf8.elementsEqual(name.utf8) }) == true else { return }
        var columns = typedARTColumns
        if let position = columns.firstIndex(where: { $0.utf8.elementsEqual(name.utf8) }) {
            guard !selected else { return }
            columns.remove(at: position)
        } else {
            guard selected else { return }
            columns.append(name)
        }
        let edit = draft.indexes?.first
        updateTypedARTIndex(name: edit?.name ?? "", columns: columns, unique: edit?.unique == true)
    }

    func moveTypedARTColumn(_ index: Int, by offset: Int) {
        guard canEditTypedART, isDuckDBARTIndex, offset == -1 || offset == 1, let edit = draft.indexes?.first else { return }
        var columns = typedARTColumns
        guard columns.indices.contains(index), columns.indices.contains(index + offset) else { return }
        columns.swapAt(index, index + offset)
        updateTypedARTIndex(name: edit.name, columns: columns, unique: edit.unique == true)
    }

    func selectTypedARTRemoval(_ name: String?) {
        guard canEditTypedART, isDuckDBARTIndexDrop else { return }
        guard let name else { draft = .init(columns: []); return }
        guard baseline?.indexes?.contains(where: { $0.name.utf8.elementsEqual(name.utf8) }) == true else { return }
        draft = DuckDBARTIndexAdmission.dropDraft(name: name)
    }
}
