import SwiftUI

struct DuckDBSequenceFields: View {
    @ObservedObject var model: TableStructureEditorModel

    var body: some View {
        let columns = model.draft.columns
        let eligible = columns.indices.filter { DuckDBSequence.eligible(columns[$0]) }
        let current = model.draft.duckDBSequence
        let selected = eligible.first { current?.column.utf8.elementsEqual(columns[$0].name.utf8) == true }
        GroupBox("New sequence") {
            VStack(alignment: .leading, spacing: 8) {
                TextField("Sequence name in main", text: Binding(get: { model.draft.duckDBSequence?.name ?? "" }, set: {
                    guard model.canEditDuckDBCreateDraft else { return }
                    model.draft.duckDBSequence?.name = $0
                })).textFieldStyle(.roundedBorder)
                Picker("Default for", selection: Binding(get: { selected ?? -1 }, set: { index in
                    guard model.canEditDuckDBCreateDraft, eligible.contains(index), model.draft.columns == columns else { return }
                    model.draft.duckDBSequence?.column = columns[index].name
                })) {
                    if selected == nil { Text("Choose a BIGINT column").tag(-1) }
                    ForEach(eligible, id: \.self) { index in Text(columns[index].name).tag(index) }
                }.disabled(eligible.isEmpty)
                Text("Use up to 63 lowercase letters, digits or underscores, starting with a letter. Values start at 1 and increase by 1. Leave the selected column’s default unset below.")
                    .font(.caption).appSecondaryText()
            }
        }
    }
}
