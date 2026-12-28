import SwiftUI

struct DuckDBEnumFields: View {
    @ObservedObject var model: TableStructureEditorModel

    private func edit(_ index: Int, _ update: (inout [String]) -> Void) {
        guard model.canEditDuckDBCreateDraft, var type = model.draft.duckDBEnum, type.labels.indices.contains(index) else { return }
        update(&type.labels)
        model.draft.duckDBEnum = type
    }

    var body: some View {
        let labels = model.draft.duckDBEnum?.labels ?? []
        GroupBox("New ENUM") {
            VStack(alignment: .leading, spacing: 8) {
                TextField("Type name in main", text: Binding(get: { model.draft.duckDBEnum?.name ?? "" }, set: {
                    guard model.canEditDuckDBCreateDraft else { return }
                    model.draft.duckDBEnum?.name = $0
                }))
                TextField("Last column name", text: Binding(get: { model.draft.duckDBEnum?.column ?? "" }, set: {
                    guard model.canEditDuckDBCreateDraft else { return }
                    model.draft.duckDBEnum?.column = $0
                }))
                Text("Use up to 63 lowercase letters, digits or underscores for the type name, starting with a letter. The new column is nullable.")
                    .font(.caption).appSecondaryText()
                ForEach(labels.indices, id: \.self) { i in
                    HStack {
                        Text(String(i + 1)).monospacedDigit()
                        TextField("Empty string", text: Binding(get: {
                            guard let live = model.draft.duckDBEnum?.labels, live.indices.contains(i) else { return "" }
                            return live[i]
                        }, set: { value in edit(i) { $0[i] = value } }))
                        Button("Move earlier", systemImage: "chevron.up") {
                            edit(i) { if i > 0 { $0.swapAt(i, i - 1) } }
                        }.labelStyle(.iconOnly).controlHover().disabled(i == 0)
                        Button("Move later", systemImage: "chevron.down") {
                            edit(i) { if i + 1 < $0.count { $0.swapAt(i, i + 1) } }
                        }.labelStyle(.iconOnly).controlHover().disabled(i + 1 == labels.count)
                        Button("Remove label", systemImage: "minus.circle") {
                            edit(i) { if $0.count > 1 { $0.remove(at: i) } }
                        }.labelStyle(.iconOnly).controlHover().disabled(labels.count < 2)
                    }
                }
                Button("Add Label") {
                    edit(0) { if $0.count < 32 { $0.append("") } }
                }.controlHover().disabled(labels.count >= 32)
                Text("Enter 1 to 32 distinct labels in comparison order. Each label can use up to 512 UTF-8 bytes. Blank labels represent empty strings.")
                    .font(.caption).appSecondaryText()
            }.textFieldStyle(.roundedBorder)
        }
    }
}
