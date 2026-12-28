import SwiftUI

struct DuckDBTableActionFields: View {
    @ObservedObject var model: TableStructureEditorModel

    var body: some View {
        if let baseline = model.baseline {
            if model.canRenameDuckDBTable {
                TextField("New table name", text: Binding(get: { model.draft.renameTable ?? "" },
                    set: { model.setDuckDBTableRename($0) }))
                    .textFieldStyle(.roundedBorder).disabled(model.draft.dropTable)
            } else {
                Text("DuckDB cannot rename a table with explicit indexes. Review index removal separately before renaming.")
                    .font(.caption).appSecondaryText()
            }
            if let indexes = baseline.indexes, !indexes.isEmpty {
                Text("Indexes owned by this table").font(.headline)
                ForEach(indexes.indices, id: \.self) { i in
                    let index = indexes[i]
                    Text(index.name + (index.unique ? " · UNIQUE · " : " · ") + index.displayARTTerms.joined(separator: ", "))
                        .font(.system(.caption, design: .monospaced)).textSelection(.enabled)
                }
            }
            Toggle("Drop table and all its rows", isOn: Binding(get: { model.draft.dropTable },
                set: { model.setDuckDBTableRemoval($0) })).controlHover()
            if model.draft.dropTable {
                Text(DuckDBTableActions.dropRisk).font(.caption).foregroundStyle(.orange)
            }
        }
    }
}
