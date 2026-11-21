import SwiftUI

struct TableStructureDraftFields: View {
    @ObservedObject var model: TableStructureEditorModel
    var allowCrossDatabase = false
    private var canEdit: Bool { !model.isBusy && !model.closing && !model.invalidated && model.baseline != nil && model.outcome == nil }
    var body: some View {
        VStack(alignment: .leading, spacing: 10) {
            if let support = model.baseline?.advanced { TableStructureAdvancedKindDetails(support: support) }
            if model.mariaDBExplicitCreateAvailable {
                Picker("Storage engine", selection: Binding(get: { model.draft.mariaDBCreateEngine ?? "InnoDB" }, set: {
                    model.draft.mariaDBCreateEngine = $0 == "InnoDB" ? nil : $0
                })) {
                    ForEach(["InnoDB", "MyISAM", "Aria"], id: \.self) { Text($0).tag($0) }
                }.controlHover()
            }
            if model.draft.mariaDBCreateEngine != nil {
                Text("Use signed INT or BIGINT columns without explicit defaults, generated values, identity, keys or indexes.")
                    .font(.caption).appSecondaryText()
                if !model.draft.hasMariaDBExplicitCreateShape {
                    Text("Select InnoDB to revise unsupported draft fields before choosing MyISAM or Aria.")
                        .font(.caption).foregroundStyle(.orange)
                }
            }
            if model.mariaDBRangeAppendAvailable {
                mariaDBRangeAppendFields
            } else if model.profile.engine == .mariadb, let change = model.draft.mariaDBVirtualExpressionChange {
                mariaDBVirtualExpressionFields(change)
            } else {
                if let column = model.mariaDBVirtualExpressionColumn, let expression = column.mariaDBVirtualExpression {
                    Button("Change VIRTUAL Expression") {
                        guard canEdit, !model.hasDraft else { return }
                        model.draft.changes = [.init(name: column.name, generated: .init(storage: "virtual", expression: expression))]
                    }.controlHover().disabled(model.hasDraft)
                }
                ordinaryFields
            }
        }.disabled(!canEdit)
    }
    private func mariaDBVirtualExpressionFields(_ change: StructureColumnChange) -> some View {
        GroupBox("VIRTUAL Expression") {
            VStack(alignment: .leading, spacing: 8) {
                HStack {
                    Text(change.name).textSelection(.enabled)
                    Spacer()
                    ControlIconButton(systemName: "minus.circle") {
                        guard canEdit, model.draft.mariaDBVirtualExpressionChange != nil else { return }
                        model.draft = StructureDraft(columns: [])
                    }.accessibilityLabel("Remove VIRTUAL expression change")
                }
                TextField("New expression", text: Binding(get: {
                    model.draft.mariaDBVirtualExpressionChange?.generated?.expression ?? ""
                }, set: { expression in
                    guard canEdit, var current = model.draft.mariaDBVirtualExpressionChange else { return }
                    current.generated?.expression = expression
                    model.draft.changes = [current]
                })).textFieldStyle(.roundedBorder)
                Text("Use decimal integers, backtick-quoted INT or BIGINT columns, parentheses, +, - or *. Preview reviews the change in computed values.")
                    .font(.caption).appSecondaryText()
            }
        }
    }
    private var mariaDBRangeAppendFields: some View {
        VStack(alignment: .leading, spacing: 8) {
            Text("Append one nullable INT column to this InnoDB RANGE partitioned table. Existing partition bounds, indexes and row values are checked after Apply.")
                .font(.caption).appSecondaryText()
            if model.draft.isMariaDBRangeAppend {
                HStack {
                    TextField("New column name", text: Binding(get: { model.draft.columns.first?.name ?? "" }, set: {
                        guard canEdit, model.draft.isMariaDBRangeAppend else { return }
                        model.draft.columns[0].name = $0
                    })).textFieldStyle(.roundedBorder)
                    ControlIconButton(systemName: "minus.circle") { model.draft.columns = [] }.accessibilityLabel("Remove new column")
                }
            } else if model.draft == StructureDraft(columns: []) {
                Button("Add Nullable INT Column") { model.draft.columns = [TableStructureEditorModel.emptyColumn] }.controlHover()
            } else {
                Text("This draft contains edits outside the supported append. Remove them before previewing.").font(.caption).appSecondaryText()
                Button("Clear Draft") { model.draft = StructureDraft(columns: []) }.controlHover()
            }
        }
    }
    private var ordinaryFields: some View {
        Group {
            if !model.create && (model.tableDropAvailable || model.draft.dropTable) {
                Toggle("Drop table and all its stored data", isOn: Binding(get: { model.draft.dropTable }, set: {
                    model.draft.dropTable = $0; model.draft.allowDestructive = nil
                })).controlHover().disabled(!model.tableDropAvailable || model.baseline?.advanced != nil)
                if model.draft.dropTable {
                    Text("Table deletion must be the only operation in this draft. Other authored edits are retained; remove them or turn off Drop table before Preview. Dependencies and data-loss consequences are reviewed before Apply.").font(.caption).foregroundStyle(.orange)
                }
            }
            Group {
            if !model.create && model.authoringAvailable && model.permitsAdvanced("renameTable") {
                Toggle("Rename table", isOn: Binding(get: { model.draft.renameTable != nil }, set: { model.draft.renameTable = $0 ? "" : nil })).controlHover()
                if model.draft.renameTable != nil {
                    TextField("Exact resulting table name", text: Binding(get: { model.draft.renameTable ?? "" }, set: { model.draft.renameTable = $0 })).textFieldStyle(.roundedBorder)
                    Text("The reviewed target and execution history keep the original table name. Reconciliation can read the resulting table explicitly.").font(.caption).appSecondaryText()
                }
            }
            ForEach(model.draft.columns.indices, id: \.self) { i in
                TableStructureNewColumnEditor(column: columnBinding(i), number: i + 1, engine: model.profile.engine,
                    create: model.create, authoringAvailable: model.authoringAvailable, mariaDBGeneratedColumnsAvailable: model.mariaDBGeneratedColumnsAvailable,
                    mariaDBAutoIncrementCreateAvailable: model.mariaDBAutoIncrementCreateAvailable,
                    plainIntegerCreate: model.draft.mariaDBCreateEngine != nil, canRemove: !model.create || model.draft.columns.count > 1) {
                    guard canEdit, model.draft.columns.indices.contains(i) else { return }
                    let removed = model.draft.columns.remove(at: i)
                    let fills = (model.draft.backfills ?? []).filter { !StructureTarget.sameIdentifier($0.column, removed.name) }
                    model.draft.backfills = fills.isEmpty ? nil : fills
                    model.draft.columnOrder = model.draft.columnOrder?.filter { !StructureTarget.sameIdentifier($0, removed.name) }
                    if model.draft.destructive { model.draft.allowDestructive = nil }
                }
            }
            if !model.mariaDBColumnAuthoringPermitted {
                Text(model.mariaDBAutoIncrementCreateAvailable ? "A new MariaDB table supports nullable virtual and stored generated columns and one AUTO_INCREMENT with an explicit single-column primary key." : model.mariaDBGeneratedColumnsAvailable ? "Append supports nullable virtual generated columns. Remove stored generation, identity, and changes to existing generated columns." : "Remove generation and identity changes from this draft to use it with the connected MariaDB helper.")
                    .font(.caption).appSecondaryText()
            }
            if model.create {
                Button("Add Column") {
                    guard canEdit, model.draft.columns.count < 128 else { return }
                    model.draft.columns.append(TableStructureEditorModel.emptyColumn)
                }.controlHover().disabled(!canEdit || model.draft.columns.count >= 128)
            }
            if model.draft.mariaDBCreateEngine == nil { TableStructureIntentEditors(model: model, allowCrossDatabase: allowCrossDatabase) }
            if !model.create && model.permitsAdvanced("reconstruction") { TableStructureReconstructionEditor(model: model) }
            }.disabled(model.draft.dropTable)
            if model.draft.dropTable {
                Toggle("Include table deletion in Preview", isOn: Binding(get: { model.draft.allowDestructive == true }, set: { model.draft.allowDestructive = $0 })).controlHover()
            }
        }
    }
    private func columnBinding(_ i: Int) -> Binding<StructureColumn> {
        Binding(get: { model.draft.columns.indices.contains(i) ? model.draft.columns[i] : TableStructureEditorModel.emptyColumn }, set: {
            guard canEdit, model.draft.columns.indices.contains(i) else { return }
            let oldName = model.draft.columns[i].name
            model.draft.columns[i] = $0
            let newName = $0.name
            model.draft.backfills = model.draft.backfills?.map { fill in
                var updated = fill
                if StructureTarget.sameIdentifier(fill.column, oldName) { updated.column = newName }
                return updated
            }
            model.draft.columnOrder = model.draft.columnOrder?.map { StructureTarget.sameIdentifier($0, oldName) ? newName : $0 }
            if model.draft.destructive { model.draft.allowDestructive = nil }
        })
    }
}
