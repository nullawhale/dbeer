import SwiftUI

struct DuckDBRowInsertView: View {
    private struct Input {
        var text = ""
        var isNull: Bool
        var useDefault: Bool
    }

    let columns: [ResultColumn]
    let metadata: [[String: String]]
    let keyColumns: [Int]
    let close: () -> Void
    let add: ([ChangeValue]) -> Bool
    private var inputs: SwiftUI.State<[Input]>
    private var refused = SwiftUI.State(initialValue: false)

    init(columns: [ResultColumn], metadata: [[String: String]], keyColumns: [Int], close: @escaping () -> Void,
         add: @escaping ([ChangeValue]) -> Bool) {
        self.columns = columns
        self.metadata = metadata
        self.keyColumns = keyColumns
        self.close = close
        self.add = add
        inputs = SwiftUI.State(initialValue: metadata.enumerated().map { index, column in
            Input(isNull: column["nullable"] == "true", useDefault: !(column["generated"] ?? "").isEmpty ||
                  !keyColumns.contains(index) && !(column["default"] ?? "").isEmpty)
        })
    }

    private var values: [ChangeValue]? {
        let values = columns.indices.compactMap { index -> ChangeValue? in
            let input = inputs.wrappedValue[index]
            if input.useDefault { return .default }
            let value = input.isNull ? ChangeValue.null : .init(
                kind: columns[index].nativeType == "BLOB" ? "binary" : "text", value: input.text)
            return DuckDBReviewedWriteAdmission.editorValue(value, column: columns[index], nullable: metadata[index]["nullable"] == "true")
        }
        return values.count == columns.count ? values : nil
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            Text("Insert DuckDB Row").font(.headline)
            ScrollView {
                VStack(alignment: .leading, spacing: 12) {
                    ForEach(keyColumns + columns.indices.filter { !keyColumns.contains($0) }, id: \.self) { index in
                        let column = columns[index]
                        let binding = inputs.projectedValue[index]
                        VStack(alignment: .leading, spacing: 4) {
                            HStack {
                                Text(column.name).lineLimit(1)
                                Text(column.nativeType + keyLabel(index)).font(.caption).appSecondaryText()
                                Spacer()
                                if !(metadata[index]["generated"] ?? "").isEmpty {
                                    Text("Calculated by DuckDB").font(.caption).appSecondaryText()
                                } else if !keyColumns.contains(index), !(metadata[index]["default"] ?? "").isEmpty {
                                    Toggle("Default", isOn: binding.useDefault).toggleStyle(.checkbox)
                                        .accessibilityLabel("Use the default for \(column.name)")
                                }
                                if !binding.wrappedValue.useDefault, metadata[index]["nullable"] == "true" {
                                    Toggle("NULL", isOn: binding.isNull).toggleStyle(.checkbox)
                                        .accessibilityLabel("Set \(column.name) to NULL")
                                }
                            }
                            if !binding.wrappedValue.useDefault, !binding.wrappedValue.isNull {
                                TextField(inputHint(column), text: binding.text, axis: .vertical)
                                    .textFieldStyle(.roundedBorder).accessibilityLabel(column.name)
                            }
                        }
                    }
                }
            }.frame(maxHeight: 330)
            if refused.wrappedValue {
                Text("The row could not be added. Check the pending changes and primary key.")
                    .foregroundStyle(.red)
            }
            HStack {
                Spacer()
                Button("Cancel", action: close).keyboardShortcut(.cancelAction)
                Button("Add Pending Row") {
                    if let values, add(values) { close() }
                    else { refused.wrappedValue = true }
                }.keyboardShortcut(.defaultAction)
                    .disabled(values == nil)
            }
        }.padding(20).frame(width: 450)
    }

    private func inputHint(_ column: ResultColumn) -> String {
        switch column.nativeType {
        case "BLOB": "Base64"
        case "BOOLEAN": "true or false"
        case "UUID": "xxxxxxxx-xxxx-xxxx-xxxx-xxxxxxxxxxxx"
        case "DATE": "YYYY-MM-DD"
        case "TIME": "HH:MM:SS[.ffffff]"
        case "TIME_NS": "HH:MM:SS[.fffffffff]"
        case "TIMESTAMP_S": "YYYY-MM-DD HH:MM:SS"
        case "TIMESTAMP_MS": "YYYY-MM-DD HH:MM:SS[.fff]"
        case "TIMESTAMP": "YYYY-MM-DD HH:MM:SS[.ffffff]"
        case "TIMESTAMP_NS": "YYYY-MM-DD HH:MM:SS[.fffffffff]"
        default: "Value"
        }
    }

    private func keyLabel(_ index: Int) -> String {
        guard let position = keyColumns.firstIndex(of: index) else { return "" }
        return keyColumns.count == 1 ? " · Primary key" : " · Primary key \(position + 1)"
    }
}
