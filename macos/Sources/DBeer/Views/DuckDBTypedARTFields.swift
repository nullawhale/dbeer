import SwiftUI

struct DuckDBTypedARTFields: View {
    @ObservedObject var model: TableStructureEditorModel

    var body: some View {
        if let baseline = model.baseline {
            if model.isDuckDBARTIndex {
                TextField("Index name", text: Binding(get: { model.draft.indexes?.first?.name ?? "" },
                    set: { model.setDuckDBARTIndexName($0) })).textFieldStyle(.roundedBorder)
                Toggle("Require unique combinations", isOn: Binding(get: { model.draft.indexes?.first?.unique == true },
                    set: { model.setDuckDBARTIndexUnique($0) })).controlHover()
                Text("Index columns").font(.headline)
                ForEach(baseline.columns.indices, id: \.self) { position in
                    let column = baseline.columns[position]
                    HStack {
                        Toggle(column.name, isOn: Binding(get: {
                            model.typedARTColumns.contains { $0.utf8.elementsEqual(column.name.utf8) }
                        }, set: { model.setTypedARTColumn(column.name, selected: $0) })).controlHover()
                        if model.duckDBARTExpressionsAvailable,
                           model.typedARTColumns.contains(where: { $0.utf8.elementsEqual(column.name.utf8) }) {
                            functionPicker(for: column)
                        }
                        Spacer()
                        Text(column.nativeType + (column.nullable ? " · NULL" : " · NOT NULL")).font(.caption).appSecondaryText()
                    }
                }
                if model.typedARTColumns.count > 1 {
                    Text("Index order").font(.headline)
                    TableStructureColumnOrder(columns: model.typedARTOrderLabels, move: model.moveTypedARTColumn)
                }
            }
            if let indexes = baseline.indexes, !indexes.isEmpty {
                Text(model.isDuckDBARTIndexDrop ? "Select one index to remove" : "Existing indexes").font(.headline)
                ForEach(indexes.indices, id: \.self) { i in
                    let index = indexes[i]
                    HStack {
                        if model.isDuckDBARTIndexDrop {
                            Toggle(index.name, isOn: Binding(get: {
                                model.draft.allowDestructive == true &&
                                    model.duckDBARTIndexToRemove?.utf8.elementsEqual(index.name.utf8) == true
                            }, set: { model.selectTypedARTRemoval($0 ? index.name : nil) })).controlHover()
                        } else {
                            Text(index.name)
                        }
                        Spacer()
                        Text((index.unique ? "UNIQUE · " : "") + index.displayARTTerms.joined(separator: ", "))
                            .font(.system(.caption, design: .monospaced)).appSecondaryText().textSelection(.enabled)
                    }
                }
            }
        }
    }

    @ViewBuilder private func functionPicker(for column: StructureObservedColumn) -> some View {
        let options = DuckDBARTFunction.allCases.filter { $0.accepts(column.nativeType) }
        if !options.isEmpty {
            Picker("Index value for \(column.name)", selection: Binding(
                get: { model.typedARTFunction(for: column.name) },
                set: { model.setTypedARTFunction($0, for: column.name) }
            )) {
                Text("Column value").tag(DuckDBARTFunction?.none)
                ForEach(options, id: \.rawValue) { function in
                    Text(function.rawValue.uppercased() + "()").tag(Optional(function))
                }
            }
            .labelsHidden().fixedSize().controlHover()
        }
    }
}
