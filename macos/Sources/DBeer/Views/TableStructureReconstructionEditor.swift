import SwiftUI

struct TableStructureReconstructionEditor: View {
    @ObservedObject var model: TableStructureEditorModel
    private var layoutAvailable: Bool { model.reconstructionAvailable || model.mariaDBNumericReorderAvailable || model.mariaDBNumericRebuildAvailable || model.mariaDBMixedRebuildAvailable }
    private var enabled: Bool { (layoutAvailable || model.mariaDBRequiredBackfillAvailable) && !model.isBusy && !model.closing && !model.invalidated && model.outcome == nil }
    private var backfills: [StructureBackfill] { model.draft.backfills ?? [] }
    private var canAppendBackfill: Bool {
        enabled && model.reconstructionColumnNames.count < 128 &&
            (model.reconstructionAvailable || model.draft.columns.isEmpty && backfills.isEmpty && model.draft.columnOrder == nil && model.draft.reconstruct != true)
    }
    var body: some View {
        GroupBox(model.mariaDBRequiredBackfillAvailable && !layoutAvailable ? "Required Value Backfill" : "Backfill and Physical Layout") {
            VStack(alignment: .leading, spacing: 8) {
                Text(model.mariaDBRequiredBackfillAvailable && !layoutAvailable ? "Backfill one new INT or BIGINT column in a separate draft. Use decimal integers and backtick-quoted source INT or BIGINT names with parentheses, +, - or *." : "Use a separate draft for backfill, physical column order or reconstruction. Remove unrelated column changes, keys, indexes, table rename or deletion before Preview. The complete SQL and preservation limits are reviewed before Apply. MySQL backfill must also be reviewed separately from physical order or reconstruction.")
                    .font(.caption).appSecondaryText()
                if model.reconstructionAvailable || model.mariaDBRequiredBackfillAvailable {
                Button("Append Required Column With Backfill") {
                    guard canAppendBackfill else { return }
                    model.draft.columns.append(.init(name: "", type: .init(kind: "integer"), nullable: false, default: .init(kind: "none")))
                    model.draft.backfills = backfills + [.init(column: "", expression: "")]
                    model.draft.allowDestructive = nil
                }.controlHover().disabled(!canAppendBackfill)
                ForEach(backfills.indices, id: \.self) { i in
                    VStack(alignment: .leading, spacing: 5) {
                        HStack {
                            StructureExactNamePicker(title: "Required new column", placeholder: "Choose appended column", names: model.draft.columns.map(\.name),
                                selection: Binding(get: { backfills.indices.contains(i) ? backfills[i].column : "" }, set: {
                                    guard enabled, backfills.indices.contains(i) else { return }
                                    model.draft.backfills?[i].column = $0; model.draft.allowDestructive = nil
                                }))
                            ControlIconButton(systemName: "minus.circle") {
                                guard enabled, backfills.indices.contains(i) else { return }
                                var retained = backfills; retained.remove(at: i)
                                model.draft.backfills = retained.isEmpty ? nil : retained
                                model.draft.allowDestructive = nil
                            }.help("Remove this backfill intent").accessibilityLabel("Remove backfill")
                        }
                        TextField("Exact backfill expression", text: Binding(get: { backfills.indices.contains(i) ? backfills[i].expression : "" }, set: {
                            guard enabled, backfills.indices.contains(i) else { return }
                            model.draft.backfills?[i].expression = $0; model.draft.allowDestructive = nil
                        })).textFieldStyle(.roundedBorder).font(.system(.body, design: .monospaced))
                        Text("The column must be NOT NULL, builtin and ordinary, with no default, generation or identity. Preview shows the exact UPDATE or copy SELECT expression; it never evaluates this expression.")
                            .font(.caption).appSecondaryText()
                    }
                }
                }
                if model.reconstructionAvailable || model.mariaDBNumericReorderAvailable {
                Toggle("Request physical column order", isOn: Binding(get: { model.draft.columnOrder != nil }, set: {
                    guard enabled else { return }
                    model.draft.columnOrder = $0 ? model.reconstructionColumnNames : nil; model.draft.allowDestructive = nil
                })).controlHover().disabled(!model.reconstructionAvailable && model.draft.columnOrder == nil && (!backfills.isEmpty || model.draft.reconstruct == true))
                if model.mariaDBNumericReorderAvailable {
                    Text("Move one existing visible numeric non-primary column. Apply rebuilds the table and its indexes under an exclusive table lock.")
                        .font(.caption).appSecondaryText()
                }
                }
                if model.mariaDBMixedReorderAvailable || model.draft.isMariaDBMixedReorder {
                    Toggle("Reorder a binary column", isOn: Binding(get: { model.draft.isMariaDBMixedReorder }, set: {
                        guard enabled else { return }
                        model.selectMariaDBMixedReorder($0)
                    })).controlHover().disabled(!model.draft.isMariaDBMixedReorder && model.hasDraft)
                    Text("Move one existing unindexed VARBINARY column. Apply rebuilds the table and its indexes under an exclusive table lock.")
                        .font(.caption).appSecondaryText()
                }
                if let order = model.draft.columnOrder,
                   model.reconstructionAvailable || model.mariaDBNumericReorderAvailable || model.mariaDBMixedReorderAvailable && model.draft.isMariaDBMixedReorder {
                    TableStructureColumnOrder(columns: order, move: model.moveReconstructionColumn)
                    if !model.hasExactReconstructionOrder {
                        Text("Column order must include every loaded and appended column exactly once. Update the list after changing appended columns.").font(.caption).foregroundStyle(.orange)
                    }
                    Button("Use Loaded and Appended Column Order") {
                        guard enabled else { return }
                        model.draft.columnOrder = model.reconstructionColumnNames; model.draft.allowDestructive = nil
                    }.controlHover()
                }
                if model.reconstructionAvailable || model.mariaDBNumericRebuildAvailable {
                Toggle(model.mariaDBNumericRebuildAvailable ? "Force table rebuild" : "Explicitly reconstruct table", isOn: Binding(get: { model.draft.reconstruct == true }, set: {
                    guard enabled, !$0 || model.reconstructionAvailable || model.draft.canStageMariaDBNumericRebuild else { return }
                    model.draft.reconstruct = $0 ? true : nil; model.draft.allowDestructive = nil
                })).controlHover().disabled(!model.reconstructionAvailable && model.draft.reconstruct != true && !model.draft.canStageMariaDBNumericRebuild)
                Text("Physical changes can rewrite stored data, lock the table and affect dependents. Preview blocks layouts whose data, constraints, indexes or dependent objects cannot be proven preserved. Partial or unknown outcomes retain this intent and require explicit reconciliation; no step is retried automatically.")
                    .font(.caption).appSecondaryText()
                }
                if model.mariaDBMixedRebuildAvailable || model.draft.mariaDBMixedRebuild && model.draft.reconstruct == true {
                    let rebuilding = model.draft.mariaDBMixedRebuild && model.draft.reconstruct == true
                    Toggle("Force mixed-type table rebuild", isOn: Binding(get: { rebuilding }, set: {
                        guard enabled else { return }
                        model.selectMariaDBMixedRebuild($0)
                    })).controlHover().disabled(!rebuilding && model.hasDraft)
                    Text("Rebuild the table and its indexes under an exclusive lock. Preview reviews the exact FORCE and preservation checks.")
                        .font(.caption).appSecondaryText()
                }
                let rebuildAvailable = model.draft.mariaDBMixedRebuild ? model.mariaDBMixedRebuildAvailable : model.mariaDBNumericRebuildAvailable
                let orderAvailable = model.draft.isMariaDBMixedReorder ? model.mariaDBMixedReorderAvailable : model.mariaDBNumericReorderAvailable
                if !model.reconstructionAvailable && ((!orderAvailable && model.draft.columnOrder != nil) || !rebuildAvailable && model.draft.reconstruct == true) {
                    Text("The connected helper does not support the physical layout intent in this draft.").font(.caption).foregroundStyle(.orange)
                } else if !layoutAvailable && !model.mariaDBRequiredBackfillAvailable {
                    Text("Backfill and layout intent is retained. Reconnect with a helper supporting table reconstruction before Preview.").font(.caption).foregroundStyle(.orange)
                }
            }.disabled(!enabled)
        }
    }
}

struct TableStructureColumnOrder: View {
    let columns: [String]
    let move: (Int, Int) -> Void

    var body: some View {
        ForEach(columns.indices, id: \.self) { index in
            HStack {
                Text("\(index + 1). " + columns[index]).font(.system(.caption, design: .monospaced)).textSelection(.enabled)
                Spacer()
                ControlIconButton(systemName: "arrow.up") { move(index, -1) }
                    .disabled(index == 0).accessibilityLabel("Move column up")
                ControlIconButton(systemName: "arrow.down") { move(index, 1) }
                    .disabled(index + 1 == columns.count).accessibilityLabel("Move column down")
            }
        }
    }
}
