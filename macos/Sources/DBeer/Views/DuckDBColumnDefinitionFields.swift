import SwiftUI

struct DuckDBColumnDefinitionFields: View {
    @ObservedObject var model: TableStructureEditorModel
    let index: Int
    let column: StructureColumn
    var updateDefault: ((StructureDefault) -> Void)? = nil

    private enum Mode: String {
        case none = "No default", null = "SQL NULL", literal = "Constant", today = "Current date"
        case timestamp = "Current timestamp", generated = "Generated"
    }

    private var mode: Mode {
        if column.generated != nil { return .generated }
        switch column.default.kind {
        case "none": return .none
        case "null": return .null
        case "expression": return column.default.value == "CURRENT_DATE" ? .today : .timestamp
        default: return .literal
        }
    }

    private var sources: [String] { updateDefault == nil ? model.duckDBGeneratedSources(at: index) : [] }

    private func setDefault(_ value: StructureDefault) {
        if let updateDefault { updateDefault(value) }
        else { model.setDuckDBDefault(value, at: index) }
    }

    private func select(_ selection: Mode) {
        switch selection {
        case .none: setDefault(.init(kind: "none"))
        case .null: setDefault(.init(kind: "null"))
        case .today: setDefault(.init(kind: "expression", value: "CURRENT_DATE"))
        case .timestamp: setDefault(.init(kind: "expression", value: "CURRENT_TIMESTAMP"))
        case .literal:
            guard let kind = DuckDBColumnDefinition.literalKind(column.type) else { return }
            setDefault(.init(kind: kind, value: kind == "boolean" ? "false" : ""))
        case .generated:
            if let source = sources.first { model.setDuckDBGeneration(.init(source: source), at: index) }
        }
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 6) {
            Picker("Value", selection: Binding(get: { mode }, set: select)) {
                Text(Mode.none.rawValue).tag(Mode.none)
                if column.nullable { Text(Mode.null.rawValue).tag(Mode.null) }
                if DuckDBColumnDefinition.literalKind(column.type) != nil { Text(Mode.literal.rawValue).tag(Mode.literal) }
                if column.type.kind == "duckdbDate" { Text(Mode.today.rawValue).tag(Mode.today) }
                if column.type.kind == "duckdbTimestamp" { Text(Mode.timestamp.rawValue).tag(Mode.timestamp) }
                if mode == .generated || !sources.isEmpty { Text(Mode.generated.rawValue).tag(Mode.generated) }
            }.controlHover()
            if mode == .generated {
                if let recipe = DuckDBVirtualColumn.parse(column, in: model.draft.columns) {
                    generatedFields(recipe)
                } else {
                    Text("Select a new value rule. The source column changed or was removed.").font(.caption).appSecondaryText()
                }
            } else if mode == .literal {
                literalField
            }
        }
    }

    @ViewBuilder private var literalField: some View {
        let binding = Binding(get: { column.default.value ?? "" }, set: { value in
            setDefault(.init(kind: column.default.kind, value: value))
        })
        if column.type.kind == "boolean" {
            Picker("Default", selection: binding) {
                Text("True").tag("true")
                Text("False").tag("false")
            }.controlHover()
        } else {
            let native = DuckDBAppendColumnType.nativeType(column.type) ?? ""
            TextField("Default \(native)", text: binding).textFieldStyle(.roundedBorder)
            if DuckDBColumnDefinition.defaultExpression(column) == nil {
                Text("Enter an exact \(native) value with the declared precision.").font(.caption).appSecondaryText()
            } else if column.type.kind == "text", binding.wrappedValue.isEmpty {
                Text("The default is an empty string.").font(.caption).appSecondaryText()
            }
        }
    }

    private func generatedFields(_ recipe: DuckDBVirtualColumn) -> some View {
        VStack(alignment: .leading, spacing: 6) {
            StructureExactNamePicker(title: "From", placeholder: "Choose column", names: sources,
                selection: Binding(get: { recipe.source }, set: { source in
                    var next = recipe
                    next.source = source
                    model.setDuckDBGeneration(next, at: index)
                }))
            HStack {
                Picker("Operation", selection: Binding(get: { recipe.operation }, set: { operation in
                    var next = recipe
                    next.operation = operation
                    model.setDuckDBGeneration(next, at: index)
                })) {
                    ForEach(DuckDBVirtualColumn.Operation.available(column.type), id: \.self) { op in Text(op.rawValue).tag(op) }
                }.controlHover()
                if recipe.operation.symbol != nil {
                    TextField("Integer", value: Binding(get: { recipe.operand }, set: { operand in
                        var next = recipe
                        next.operand = operand
                        model.setDuckDBGeneration(next, at: index)
                    }), format: .number.grouping(.never)).textFieldStyle(.roundedBorder)
                }
            }
            Text(recipe.expression).font(.system(.caption, design: .monospaced)).textSelection(.enabled)
        }
    }
}
