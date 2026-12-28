import SwiftUI

struct TableStructureDraftFields: View {
    @ObservedObject var model: TableStructureEditorModel
    var allowCrossDatabase = false
    private var canEdit: Bool { !model.isBusy && !model.closing && !model.invalidated && model.baseline != nil && model.outcome == nil }
    var body: some View {
        VStack(alignment: .leading, spacing: 10) {
            if let support = model.baseline?.advanced, !model.mariaDBNativeStorageAppendAvailable, !model.mariaDBTimestampHistoryAppendAvailable {
                TableStructureAdvancedKindDetails(support: support)
            }
            if model.mariaDBExplicitCreateAvailable {
                Picker("Storage engine", selection: Binding(get: { model.draft.mariaDBCreateEngine ?? "InnoDB" }, set: {
                    model.draft.mariaDBCreateEngine = $0 == "InnoDB" ? nil : $0
                })) {
                    ForEach(["InnoDB", "MyISAM", "Aria"], id: \.self) { Text($0).tag($0) }
                }.controlHover().disabled(model.draft.mariaDBTimestampHistory)
            }
            if model.mariaDBTimestampHistoryAvailable {
                Toggle("Keep row history", isOn: Binding(get: { model.draft.mariaDBTimestampHistory }, set: {
                    model.draft.mariaDBTimestampHistory = $0
                })).controlHover().disabled(!canEdit || model.draft.mariaDBCreateEngine != nil)
            }
            if model.draft.mariaDBTimestampHistory {
                Text("Updates and deletes retain previous rows and can increase storage usage.")
                    .font(.caption).appSecondaryText()
            }
            if model.draft.mariaDBCreateEngine != nil {
                Text("Use signed INT or BIGINT columns without explicit defaults, generated values, identity, keys or indexes.")
                    .font(.caption).appSecondaryText()
                if !model.draft.hasMariaDBExplicitCreateShape {
                    Text("Select InnoDB to revise unsupported draft fields before choosing MyISAM or Aria.")
                        .font(.caption).foregroundStyle(.orange)
                }
            }
            if model.isDuckDBCreate {
                if model.duckDBStructureScope == .sequenceCreate {
                    DuckDBSequenceFields(model: model).disabled(!canEdit)
                } else if model.duckDBStructureScope == .enumCreate {
                    DuckDBEnumFields(model: model).disabled(!canEdit)
                }
                duckDBCreateFields
            } else if model.isDuckDBTableAction {
                DuckDBTableActionFields(model: model).disabled(!canEdit)
            } else if model.usesTypedDuckDBART {
                DuckDBTypedARTFields(model: model).disabled(!canEdit)
            } else if model.isDuckDBARTIndex {
                if let column = model.duckDBARTIndexColumn {
                    LabeledContent("Column", value: column)
                    TextField("Index name", text: Binding(get: { model.draft.indexes?.first?.name ?? "" }, set: {
                        guard canEdit else { return }
                        model.setDuckDBARTIndexName($0)
                    })).textFieldStyle(.roundedBorder).disabled(!canEdit)
                    if model.duckDBUniqueARTIndexAvailable {
                        Toggle("Require unique values", isOn: Binding(get: {
                            model.draft.indexes?.first?.unique == true
                        }, set: { model.setDuckDBARTIndexUnique($0) }))
                        .disabled(!canEdit)
                    }
                }
            } else if model.isDuckDBARTIndexDrop {
                if let name = model.duckDBARTIndexToRemove {
                    LabeledContent("Index", value: name)
                    Toggle(model.baseline?.indexes?.first?.unique == true ? "Remove this UNIQUE index" : "Remove this index", isOn: Binding(get: {
                        model.draft.indexes?.first?.action == "drop"
                    }, set: { model.setDuckDBARTIndexRemoval($0) }))
                    .disabled(!canEdit)
                }
            } else if model.isDuckDBColumnAppend {
                duckDBColumnAppendFields
            } else if model.isDuckDBColumnRename {
                if let column = model.duckDBRenameColumn {
                    LabeledContent("Column", value: column)
                    TextField("New column name", text: Binding(get: { model.draft.changes?.first?.renameTo ?? "" }, set: {
                        model.setDuckDBRenamedColumnName($0)
                    })).textFieldStyle(.roundedBorder).disabled(!canEdit)
                }
            } else if model.isDuckDBReconstruction {
                duckDBReconstructionOperation
                if let key = model.draft.keys?.first {
                    duckDBKeyFields(key)
                } else if model.draft.authoringVersion == 4 {
                    duckDBColumnEdits
                } else if model.draft.reconstruct == true {
                    if model.duckDBBackfillAvailable {
                        Toggle("Add a required column", isOn: Binding(get: {
                            !model.draft.columns.isEmpty
                        }, set: { model.setDuckDBBackfill($0) }))
                        .controlHover().disabled(!canEdit || model.draft.columnOrder != nil)
                    }
                    if let column = model.draft.columns.first {
                        duckDBBackfillFields(column)
                    } else if model.reconstructionColumnNames.count > 1 {
                        Toggle("Change column order", isOn: Binding(get: {
                            model.draft.columnOrder != nil
                        }, set: { model.setDuckDBReconstructionColumnOrder($0) }))
                        .controlHover().disabled(!canEdit)
                        if let order = model.draft.columnOrder {
                            TableStructureColumnOrder(columns: order, move: model.moveReconstructionColumn)
                                .disabled(!canEdit)
                            if order.map({ Data($0.utf8) }) == model.reconstructionColumnNames.map({ Data($0.utf8) }) {
                                Text("Move a column to change the physical order.").font(.caption).appSecondaryText()
                            }
                        }
                    }
                }
            } else if model.isDuckDBPayloadWiden {
                if let column = model.duckDBPayloadColumn {
                    LabeledContent("Column", value: column)
                    Toggle("Widen BIGINT to DECIMAL(38,0)", isOn: Binding(get: {
                        model.draft.changes?.first?.type != nil
                    }, set: { model.setDuckDBPayloadWiden($0) }))
                    .disabled(!canEdit)
                }
            } else if model.mariaDBTimestampHistoryAppendAvailable {
                mariaDBTimestampHistoryAppendFields
            } else if model.mariaDBNativeStorageAppendAvailable {
                mariaDBNativeStorageAppendFields
            } else if model.mariaDBRangeAppendAvailable {
                mariaDBRangeAppendFields
            } else if model.profile.engine == .mariadb, let change = model.draft.mariaDBVirtualExpressionChange {
                mariaDBVirtualExpressionFields(change)
            } else if model.draft.mariaDBDecimalNarrowing, let change = model.draft.changes?.first {
                mariaDBDecimalNarrowingFields(change)
            } else if let change = model.draft.mariaDBVarcharNarrowingChange {
                mariaDBVarcharNarrowingFields(change)
            } else if model.draft.mariaDBVarcharWiden, let change = model.draft.changes?.first {
                mariaDBVarcharWidenFields(change)
            } else if model.profile.engine == .mariadb, let change = model.draft.mariaDBCharsetChange {
                mariaDBCharsetFields(change)
            } else if model.profile.engine == .mariadb, let change = model.draft.mariaDBIntegerNarrowingChange {
                mariaDBIntegerNarrowingFields(change)
            } else if model.profile.engine == .mariadb, let change = model.draft.mariaDBCollationChange {
                mariaDBCollationFields(change)
            } else {
                if let column = model.mariaDBDecimalNarrowingColumns.first {
                    Button("Narrow DECIMAL") {
                        guard canEdit, !model.hasDraft else { return }
                        model.selectMariaDBDecimalNarrowingColumn(column.name)
                    }.controlHover().disabled(model.hasDraft)
                }
                if let column = model.mariaDBVarcharNarrowingColumns.first {
                    Button("Narrow VARCHAR") {
                        guard canEdit, !model.hasDraft else { return }
                        model.selectMariaDBVarcharNarrowingColumn(column.name)
                    }.controlHover().disabled(model.hasDraft)
                }
                if let column = model.mariaDBVarcharWidenColumns.first {
                    Button("Widen VARCHAR Without Rebuild") {
                        guard canEdit, !model.hasDraft else { return }
                        model.selectMariaDBVarcharWidenColumn(column.name)
                    }.controlHover().disabled(model.hasDraft)
                }
                if let column = model.mariaDBCharsetColumns.first {
                    Button("Convert Character Set") {
                        guard canEdit, !model.hasDraft else { return }
                        selectCharsetColumn(column)
                    }.controlHover().disabled(model.hasDraft)
                }
                if let column = model.mariaDBIntegerNarrowingColumns.first {
                    Button("Narrow BIGINT to INT") {
                        guard canEdit, !model.hasDraft else { return }
                        selectIntegerNarrowingColumn(column.name)
                    }.controlHover().disabled(model.hasDraft)
                }
                if let column = model.mariaDBCollationColumns.first {
                    Button("Change Collation") {
                        guard canEdit, !model.hasDraft else { return }
                        selectCollationColumn(column)
                    }.controlHover().disabled(model.hasDraft)
                }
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

    private var duckDBReconstructionOperation: some View {
        let keys = model.duckDBReconstructionKeys
        return Picker("Operation", selection: Binding(get: {
            if let key = model.draft.keys?.first { return key.action == "add" ? key.kind : "editKey" }
            if model.draft.authoringVersion == 4 { return "columns" }
            return model.draft.reconstruct == true ? "rebuild" : "none"
        }, set: { choice in
            switch choice {
            case "foreign", "unique", "primary": model.setDuckDBNewKey(choice)
            case "editKey":
                if let first = keys.first { model.setDuckDBKeyChange(name: first.name, action: "replace") }
            case "columns": model.beginDuckDBColumnEdits()
            case "rebuild": model.setDuckDBReconstruction(true)
            default: model.setDuckDBNewKey(nil)
            }
        })) {
            Text("Choose operation").tag("none")
            Text("Rebuild this table").tag("rebuild")
            if keys.first?.kind != "primary", !model.duckDBPrimaryCandidates.isEmpty {
                Text("Add a primary key").tag("primary")
            }
            if model.duckDBSecondaryKeys.count < DuckDBReconstructionAdmission.maximumSecondaryKeys {
                Text("Add a foreign key").tag("foreign")
                Text("Add a unique key").tag("unique")
            }
            if !keys.isEmpty { Text("Change an existing key").tag("editKey") }
            Text("Edit columns").tag("columns")
        }.controlHover().disabled(!canEdit)
    }

    private func duckDBKeyLabel(_ key: StructureKey) -> String {
        let columns = key.columns.joined(separator: ", ")
        if let reference = key.reference {
            let target = key.referenceColumns?.joined(separator: ", ") ?? ""
            return "\(key.name) (\(columns)) → \(reference.table) (\(target))"
        }
        return "\(key.name) (\(columns))"
    }

    private func duckDBKeyFields(_ key: StructureKeyEdit) -> some View {
        VStack(alignment: .leading, spacing: 8) {
            if key.action != "add" {
                Picker("Existing key", selection: Binding(get: { key.name }, set: {
                    model.setDuckDBKeyChange(name: $0, action: "replace")
                })) {
                    ForEach(model.duckDBReconstructionKeys, id: \.name) { original in
                        Text(duckDBKeyLabel(original)).tag(original.name)
                    }
                }.controlHover()
                Picker("Change", selection: Binding(get: { key.action }, set: {
                    model.setDuckDBKeyChange(name: key.name, action: $0)
                })) {
                    Text("Replace").tag("replace")
                    Text("Remove").tag("drop")
                }.controlHover()
            }
            if key.action == "drop" {
                Text(key.kind == "primary" ? "Removing the primary key disables row editing. Existing NOT NULL constraints remain." :
                    key.kind == "unique" ? "Removing this key allows future duplicate values." :
                    "The rebuilt table will no longer enforce this relationship. Existing rows are preserved.")
                    .font(.caption).foregroundStyle(.orange)
            } else {
                if key.kind == "foreign" {
                    TextField("Referenced table in main", text: Binding(get: {
                        model.draft.keys?.first?.reference?.table ?? ""
                    }, set: { model.draft.keys?[0].reference?.table = $0 }))
                    .textFieldStyle(.roundedBorder)
                }
                StructureOrderedColumnsEditor(title: key.kind == "foreign" ? "Source columns in key order" :
                    key.kind == "primary" ? "Required columns in primary key order" : "Unique key columns",
                    options: key.kind == "primary" ? model.duckDBPrimaryCandidates : model.reconstructionColumnNames,
                    columns: Binding(get: { model.draft.keys?.first?.columns ?? [] }, set: { model.draft.keys?[0].columns = $0 }))
                if key.kind == "foreign" {
                    StructureOrderedColumnsEditor(title: "Referenced primary or unique key in matching order", options: nil,
                        columns: Binding(get: { model.draft.keys?.first?.referenceColumns ?? [] }, set: { model.draft.keys?[0].referenceColumns = $0 }))
                } else {
                    Text("Apply checks the existing rows for duplicates. A conflict rolls back the rebuild.")
                        .font(.caption).appSecondaryText()
                }
            }
        }.disabled(!canEdit)
    }

    private var duckDBColumnAppendFields: some View {
        let type = model.draft.columns.first?.type ?? DuckDBAppendColumnType.bigint.initialType
        let name = model.draft.columns.first?.name ?? ""
        return VStack(alignment: .leading, spacing: 8) {
            TextField("New nullable column name", text: Binding(get: { name }, set: { model.setDuckDBAppendedColumnName($0) }))
                .textFieldStyle(.roundedBorder)
            if model.baseline?.limitations == [DuckDBColumnAppendAdmission.limitation] {
                duckDBScalarTypeFields(type) { newType in
                    model.setDuckDBAppendedColumn(name: name, type: newType)
                }
            }
        }.disabled(!canEdit)
    }

    private func duckDBBackfillFields(_ column: StructureColumn) -> some View {
        let kind = DuckDBAppendColumnType(rawValue: column.type.kind)
        let value = Binding(get: { model.duckDBBackfillValue ?? "" }, set: {
            model.setDuckDBBackfill(name: column.name, type: column.type, value: $0)
        })
        return VStack(alignment: .leading, spacing: 8) {
            TextField("Required column name", text: Binding(get: { column.name }, set: {
                model.setDuckDBBackfill(name: $0, type: column.type, value: model.duckDBBackfillValue)
            })).textFieldStyle(.roundedBorder)
            duckDBScalarTypeFields(column.type) {
                model.setDuckDBBackfill(name: column.name, type: $0,
                                       value: $0.kind == column.type.kind ? model.duckDBBackfillValue : nil)
            }
            if !model.duckDBBackfillSources.isEmpty {
                Picker("Fill from", selection: Binding(get: {
                    model.duckDBBackfillSource.map { Data($0.utf8) } ?? Data()
                }, set: { bytes in
                    model.setDuckDBBackfillSource(bytes.isEmpty ? nil : String(decoding: bytes, as: UTF8.self))
                })) {
                    Text("Constant").tag(Data())
                    ForEach(Array(model.duckDBBackfillSources.enumerated()), id: \.offset) { _, name in
                        Text("Column “\(name)”").tag(Data(name.utf8))
                    }
                }.controlHover()
            }
            let label = model.duckDBBackfillSource == nil ? "Backfill value" : "Fallback for NULL"
            if kind == .boolean {
                Picker(label, selection: value) {
                    Text("Choose a value").tag("")
                    Text("True").tag("true")
                    Text("False").tag("false")
                }.controlHover()
            } else {
                HStack {
                    TextField(kind == .blob ? label + " (Base64)" : label, text: value)
                        .textFieldStyle(.roundedBorder)
                    if kind == .text || kind == .blob {
                        Button("Use Empty Value") { value.wrappedValue = "" }.controlHover()
                            .disabled(model.duckDBBackfillValue == "")
                    }
                }
            }
            Text(model.duckDBBackfillSource == nil
                ? "Existing rows receive this value. Future inserts must supply a value."
                : "Copy each stored value and use the fallback for NULL. Future inserts must supply a value.")
                .font(.caption).appSecondaryText()
        }.disabled(!canEdit)
    }

    private var duckDBCreateFields: some View {
        VStack(alignment: .leading, spacing: 8) {
            ForEach(model.draft.columns.indices, id: \.self) { index in
                duckDBCreateColumnFields(at: index)
            }
            if model.typedDuckDBCreateAvailable {
                Button("Add Column") { model.addDuckDBCreateColumn() }
                    .controlHover().disabled(model.draft.columns.count >= model.duckDBCreateColumnLimit)
                let keyOrder = model.duckDBCreatePrimaryKeyColumns
                if keyOrder.count > 1 {
                    GroupBox("Primary Key Order") {
                        VStack(alignment: .leading, spacing: 4) {
                            let names = keyOrder.map { index in
                                let name = model.draft.columns[index].name
                                return name.isEmpty ? "Unnamed column \(index + 1)" : name
                            }
                            TableStructureColumnOrder(columns: names, move: model.moveDuckDBCreatePrimaryKey)
                        }
                    }
                }
                if keyOrder.isEmpty {
                    Text("Without a primary key, the grid is read-only.").font(.caption).appSecondaryText()
                }
                ForEach(model.duckDBCreateSecondaryKeys, id: \.name) { key in
                    duckDBCreateKey(key)
                }
                HStack {
                    Button("Add unique key") { model.addDuckDBCreateKey("unique") }.controlHover()
                    Button("Add foreign key") { model.addDuckDBCreateKey("foreign") }.controlHover()
                }
                .disabled(model.duckDBCreateSecondaryKeys.count >= DuckDBReconstructionAdmission.maximumSecondaryKeys)
            }
        }.disabled(!canEdit)
    }

    private func duckDBCreateKey(_ key: StructureKeyEdit) -> some View {
        VStack(alignment: .leading, spacing: 6) {
            Divider()
            HStack {
                Text(key.name).font(.headline)
                Spacer()
                ControlIconButton(systemName: "minus.circle") { model.removeDuckDBCreateKey(key.name) }
                    .accessibilityLabel("Remove \(key.name)")
            }
            StructureOrderedColumnsEditor(title: "Columns in key order", options: model.draft.columns.filter { $0.generated == nil }.map(\.name),
                columns: Binding(get: { key.columns ?? [] }, set: { names in
                    model.editDuckDBCreateKey(key.name) { $0.columns = names }
                }))
            if key.kind == "foreign" {
                TextField("Referenced table in main", text: Binding(get: { key.reference?.table ?? "" }, set: { table in
                    model.editDuckDBCreateKey(key.name) { $0.reference?.table = table }
                })).textFieldStyle(.roundedBorder)
                StructureOrderedColumnsEditor(title: "Referenced key in matching order", options: nil,
                    columns: Binding(get: { key.referenceColumns ?? [] }, set: { names in
                        model.editDuckDBCreateKey(key.name) { $0.referenceColumns = names }
                    }))
            }
        }
    }

    private func duckDBCreateColumnFields(at index: Int) -> some View {
        let column = model.draft.columns[index]
        let typed = model.typedDuckDBCreateAvailable
        let label = typed ? "Column name" : (column.nullable ? "Nullable column name (BIGINT)" : "Primary key name (BIGINT)")
        return VStack(alignment: .leading, spacing: 8) {
            HStack {
                TextField(label, text: Binding(get: { column.name }, set: { model.setDuckDBCreateColumnName($0, at: index) }))
                    .textFieldStyle(.roundedBorder)
                if typed && model.draft.columns.count > 1 {
                    ControlIconButton(systemName: "minus.circle") { model.removeDuckDBCreateColumn(at: index) }
                        .accessibilityLabel("Remove column")
                }
            }
            if typed {
                HStack {
                    duckDBScalarTypeFields(column.type) { model.setDuckDBCreateColumnType($0, at: index) }
                    Toggle("Primary key", isOn: Binding(get: { model.duckDBCreatePrimaryKeyColumns.contains(index) }, set: {
                        model.setDuckDBCreatePrimaryKey($0, at: index)
                    })).controlHover().disabled(column.generated != nil)
                    Toggle("Allow NULL", isOn: Binding(get: { column.nullable }, set: {
                        model.setDuckDBCreateNullable($0, at: index)
                    })).controlHover().disabled(model.duckDBCreatePrimaryKeyColumns.contains(index) || column.generated != nil)
                }
                if model.duckDBColumnDefinitionsAvailable {
                    DuckDBColumnDefinitionFields(model: model, index: index, column: column)
                }
            }
        }
    }

    private var duckDBColumnEdits: some View {
        VStack(alignment: .leading, spacing: 8) {
            let existing = model.baseline?.columns ?? []
            ForEach(existing.indices, id: \.self) { index in
                duckDBExistingColumn(existing[index])
            }
            ForEach(model.draft.columns.indices, id: \.self) { index in
                if model.draft.columns.indices.contains(index) {
                    let column = model.draft.columns[index]
                    HStack {
                        TextField("New column name", text: Binding(get: { column.name }, set: { name in
                            model.editDuckDBRebuildColumn(at: index) { $0.name = name }
                        })).textFieldStyle(.roundedBorder)
                        Button("Remove", role: .destructive) { model.removeDuckDBRebuildColumn(at: index) }.controlHover()
                    }
                    duckDBScalarTypeFields(column.type) { type in
                        model.editDuckDBRebuildColumn(at: index) {
                            if $0.type.kind != type.kind { $0.default = .init(kind: "none") }
                            $0.type = type
                        }
                    }
                    if model.duckDBRebuildMetadataAvailable {
                        Toggle("Allow NULL", isOn: Binding(get: { column.nullable }, set: { value in
                            model.editDuckDBRebuildColumn(at: index) {
                                $0.nullable = value
                                if !value && $0.default.kind == "null" { $0.default = .init(kind: "none") }
                            }
                        })).controlHover()
                        DuckDBColumnDefinitionFields(model: model, index: index, column: column, updateDefault: { value in
                            model.editDuckDBRebuildColumn(at: index) { $0.default = value }
                        })
                        if !column.nullable && column.default.kind == "none" {
                            Text("Choose a default to fill existing rows.").font(.caption).appSecondaryText()
                        }
                    }
                }
            }
            Button(model.duckDBRebuildMetadataAvailable ? "Add column" : "Add nullable column") { model.appendDuckDBRebuildColumn() }
                .controlHover().disabled(!model.canAppendDuckDBRebuildColumn)
            ForEach(DuckDBReconstructionAdmission.risks(model.draft).dropFirst(), id: \.self) { warning in
                Text(warning).font(.caption).foregroundStyle(.orange)
            }
        }.disabled(!canEdit)
    }

    private func duckDBRebuildDefault(_ original: StructureColumn, change: StructureColumnChange) -> some View {
        var column = original
        column.type = change.type ?? original.type
        column.default = change.default ?? original.default
        column.nullable = change.nullable ?? original.nullable
        return DuckDBColumnDefinitionFields(model: model, index: 0, column: column, updateDefault: { value in
            model.editDuckDBColumn(original.name) { $0.default = value }
        })
    }

    private func duckDBExistingColumn(_ column: StructureObservedColumn) -> some View {
        let name = column.name
        let matches: (String) -> Bool = { $0.utf8.elementsEqual(name.utf8) }
        let change = model.duckDBChange(for: name)
        let keys = model.baseline?.keys ?? []
        let indexed = model.baseline?.indexes?.contains { $0.columns.contains(where: matches) } == true
        let protected = indexed || keys.contains { $0.columns.contains(where: matches) }
        let primary = keys.first(where: { $0.kind == "primary" })?.columns.contains(where: matches) == true
        let numeric = model.duckDBConversionColumns.contains { matches($0.name) }
        return DisclosureGroup {
            if !protected {
                Toggle("Drop column", isOn: Binding(get: { change.drop }, set: { drop in
                    model.editDuckDBColumn(name) { $0.drop = drop }
                })).controlHover()
            }
            if !change.drop {
                TextField("Column name", text: Binding(get: { change.renameTo ?? name }, set: { value in
                    model.editDuckDBColumn(name) { $0.renameTo = value }
                })).textFieldStyle(.roundedBorder)
                if let generated = column.duckDBGeneratedExpression {
                    Text("Calculated by DuckDB").font(.caption).appSecondaryText()
                    Text(generated).font(.system(.caption, design: .monospaced)).textSelection(.enabled)
                } else if model.duckDBRebuildMetadataAvailable, let recipe = DuckDBColumnDefinition.storedColumn(column) {
                    duckDBRebuildDefault(recipe, change: change)
                }
                if !primary && column.duckDBGeneratedExpression == nil {
                    Toggle("Allow NULL", isOn: Binding(get: { change.nullable ?? column.nullable }, set: { value in
                        model.editDuckDBColumn(name) { $0.nullable = value }
                    })).controlHover()
                }
                if numeric {
                    Toggle("Change numeric type", isOn: Binding(get: { change.type != nil }, set: { enabled in
                        let type: DuckDBAppendColumnType = column.nativeType == "BIGINT" ? .numeric : .bigint
                        model.editDuckDBColumn(name) { $0.type = enabled ? type.initialType : nil }
                    })).controlHover()
                    if let type = change.type {
                        duckDBScalarTypeFields(type, options: model.duckDBConversionTypes) { updated in
                            model.editDuckDBColumn(name) { $0.type = updated }
                        }
                    }
                }
            }
        } label: {
            HStack {
                Text(name).strikethrough(change.drop)
                Text(column.nativeType).font(.caption).appSecondaryText()
                if change.drop { Text("Drop").foregroundStyle(.red) }
                else if change != .init(name: name) { Text("Edited").foregroundStyle(.secondary) }
            }
        }
    }

    @ViewBuilder
    private func duckDBScalarTypeFields(_ type: StructureDataType, options: [DuckDBAppendColumnType] = DuckDBAppendColumnType.allCases,
                                        update: @escaping (StructureDataType) -> Void) -> some View {
        Picker("Type", selection: Binding(get: { DuckDBAppendColumnType(rawValue: type.kind) ?? .bigint }, set: {
            update($0.initialType)
        })) {
            ForEach(options, id: \.self) { option in Text(option.label).tag(option) }
        }.controlHover()
        if type.kind == DuckDBAppendColumnType.numeric.rawValue {
            HStack {
                TextField("Precision", value: Binding(get: { type.precision ?? 18 }, set: {
                    update(.init(kind: type.kind, precision: $0, scale: type.scale))
                }), format: .number.grouping(.never))
                TextField("Scale", value: Binding(get: { type.scale ?? 0 }, set: {
                    update(.init(kind: type.kind, precision: type.precision, scale: $0))
                }), format: .number.grouping(.never))
            }
        }
    }

    private func mariaDBVarcharWidenFields(_ change: StructureColumnChange) -> some View {
        GroupBox("Widen VARCHAR Without Rebuild") {
            VStack(alignment: .leading, spacing: 8) {
                HStack {
                    StructureExactNamePicker(title: "Column", placeholder: "Choose column", names: model.mariaDBVarcharWidenColumns.map(\.name),
                        selection: Binding(get: { change.name }, set: { model.selectMariaDBVarcharWidenColumn($0) }))
                    ControlIconButton(systemName: "minus.circle") { model.draft = StructureDraft(columns: []) }
                        .accessibilityLabel("Remove VARCHAR widening")
                }
                if let column = model.mariaDBVarcharWidenColumns.first(where: { StructureTarget.sameIdentifier($0.name, change.name) }),
                   let lengths = column.mariaDBVarcharWidenLengths {
                    TextField("New Length", value: Binding(get: { change.type?.length ?? lengths.lowerBound },
                                                           set: { model.draft.changes?[0].type?.length = $0 }),
                              format: .number.grouping(.never))
                    Text("Allowed length: \(lengths.lowerBound)–\(lengths.upperBound) characters")
                        .font(.caption).appSecondaryText()
                }
            }
        }
    }
    private func mariaDBDecimalNarrowingFields(_ change: StructureColumnChange) -> some View {
        GroupBox("Narrow DECIMAL") {
            VStack(alignment: .leading, spacing: 8) {
                HStack {
                    StructureExactNamePicker(title: "Column", placeholder: "Choose column", names: model.mariaDBDecimalNarrowingColumns.map(\.name),
                        selection: Binding(get: { change.name }, set: { model.selectMariaDBDecimalNarrowingColumn($0) }))
                    ControlIconButton(systemName: "minus.circle") { model.draft = StructureDraft(columns: []) }
                        .accessibilityLabel("Remove DECIMAL narrowing")
                }
                if let column = model.mariaDBDecimalNarrowingColumns.first(where: { StructureTarget.sameIdentifier($0.name, change.name) }) {
                    Text("Current type: \(column.nativeType)")
                        .font(.caption).appSecondaryText()
                }
                HStack {
                    TextField("Precision", value: Binding(get: { change.type?.precision ?? 1 },
                                                           set: { model.draft.changes?[0].type?.precision = $0 }),
                              format: .number.grouping(.never))
                    TextField("Scale", value: Binding(get: { change.type?.scale ?? 0 },
                                                       set: { model.draft.changes?[0].type?.scale = $0 }),
                              format: .number.grouping(.never))
                }
                Text("Reduce the integral range or fractional scale. Both limits must stay within the original type.")
                    .font(.caption).appSecondaryText()
                Toggle("Include column conversion in Preview", isOn: Binding(get: { model.draft.allowDestructive == true }, set: {
                    model.draft.allowDestructive = $0
                })).controlHover()
            }
        }
    }
    private func mariaDBVarcharNarrowingFields(_ change: StructureColumnChange) -> some View {
        GroupBox("Narrow VARCHAR") {
            VStack(alignment: .leading, spacing: 8) {
                HStack {
                    StructureExactNamePicker(title: "Column", placeholder: "Choose column", names: model.mariaDBVarcharNarrowingColumns.map(\.name),
                        selection: Binding(get: { change.name }, set: { model.selectMariaDBVarcharNarrowingColumn($0) }))
                    ControlIconButton(systemName: "minus.circle") { model.draft = StructureDraft(columns: []) }
                        .accessibilityLabel("Remove VARCHAR narrowing")
                }
                if let column = model.mariaDBVarcharNarrowingColumns.first(where: { StructureTarget.sameIdentifier($0.name, change.name) }),
                   let lengths = column.mariaDBVarcharNarrowingLengths {
                    TextField("New Length", value: Binding(get: { change.type?.length ?? lengths.upperBound },
                                                           set: { model.draft.changes?[0].type?.length = $0 }),
                              format: .number.grouping(.never))
                    Text("Allowed length: \(lengths.lowerBound)–\(lengths.upperBound) characters")
                        .font(.caption).appSecondaryText()
                }
                Toggle("Include column conversion in Preview", isOn: Binding(get: { model.draft.allowDestructive == true }, set: {
                    model.draft.allowDestructive = $0
                })).controlHover()
            }
        }
    }
    private func selectCharsetColumn(_ column: StructureObservedColumn) {
        guard let source = column.mariaDBCharset.flatMap(MariaDBStructureCharset.init(rawValue:)) else { return }
        model.draft = StructureDraft(columns: [], changes: [source.alternate.change(column: column.name)], authoringVersion: 4)
    }
    private func mariaDBCharsetFields(_ change: StructureColumnChange) -> some View {
        GroupBox("Convert Character Set") {
            VStack(alignment: .leading, spacing: 8) {
                HStack {
                    StructureExactNamePicker(title: "Column", placeholder: "Choose column", names: model.mariaDBCharsetColumns.map(\.name),
                        selection: Binding(get: { change.name }, set: { name in
                            guard canEdit, let column = model.mariaDBCharsetColumns.first(where: { StructureTarget.sameIdentifier($0.name, name) }) else { return }
                            selectCharsetColumn(column)
                        }))
                    ControlIconButton(systemName: "minus.circle") { model.draft = StructureDraft(columns: []) }
                        .accessibilityLabel("Remove character set conversion")
                }
                if let charset = change.charset, let collation = change.collation {
                    Text("Target character set: \(charset), collation: \(collation.name)").font(.caption).appSecondaryText()
                }
                Toggle("Include column conversion in Preview", isOn: Binding(get: { model.draft.allowDestructive == true }, set: {
                    model.draft.allowDestructive = $0
                })).controlHover()
            }
        }
    }
    private func selectIntegerNarrowingColumn(_ name: String) {
        model.draft = StructureDraft(columns: [], changes: [.init(name: name, type: .init(kind: "integer"))], authoringVersion: 4)
    }
    private func mariaDBIntegerNarrowingFields(_ change: StructureColumnChange) -> some View {
        GroupBox("Narrow BIGINT to INT") {
            VStack(alignment: .leading, spacing: 8) {
                HStack {
                    StructureExactNamePicker(title: "Column", placeholder: "Choose column", names: model.mariaDBIntegerNarrowingColumns.map(\.name),
                        selection: Binding(get: { change.name }, set: { name in
                            guard canEdit, model.mariaDBIntegerNarrowingColumns.contains(where: { StructureTarget.sameIdentifier($0.name, name) }) else { return }
                            selectIntegerNarrowingColumn(name)
                        }))
                    ControlIconButton(systemName: "minus.circle") { model.draft = StructureDraft(columns: []) }
                        .accessibilityLabel("Remove narrowing change")
                }
                Toggle("Include column conversion in Preview", isOn: Binding(get: { model.draft.allowDestructive == true }, set: {
                    model.draft.allowDestructive = $0
                })).controlHover()
                Text("Validate existing values against the signed INT range before rebuilding the table.")
                    .font(.caption).appSecondaryText()
            }
        }
    }
    private func selectCollationColumn(_ column: StructureObservedColumn) {
        guard let source = column.mariaDBCollation else { return }
        model.draft = StructureDraft(columns: [], changes: [.init(name: column.name, collation: .init(schema: "", name: source))])
    }
    private func mariaDBCollationFields(_ change: StructureColumnChange) -> some View {
        GroupBox("Collation") {
            VStack(alignment: .leading, spacing: 8) {
                HStack {
                    StructureExactNamePicker(title: "Column", placeholder: "Choose column", names: model.mariaDBCollationColumns.map(\.name),
                        selection: Binding(get: { change.name }, set: { name in
                            guard canEdit, model.draft.mariaDBCollationChange != nil,
                                  let column = model.mariaDBCollationColumns.first(where: { StructureTarget.sameIdentifier($0.name, name) }) else { return }
                            selectCollationColumn(column)
                        }))
                    ControlIconButton(systemName: "minus.circle") {
                        guard canEdit, model.draft.mariaDBCollationChange != nil else { return }
                        model.draft = StructureDraft(columns: [])
                    }.accessibilityLabel("Remove collation change")
                }
                Picker("Target collation", selection: Binding(get: { change.collation?.name ?? "" }, set: { name in
                    guard canEdit, var current = model.draft.mariaDBCollationChange,
                          MariaDBStructureCollation(rawValue: name) != nil else { return }
                    current.collation?.name = name
                    var draft = model.draft
                    draft.changes = [current]
                    draft.allowDestructive = nil
                    model.draft = draft
                })) {
                    ForEach(MariaDBStructureCollation.allCases, id: \.rawValue) { collation in
                        Text(collation.rawValue).tag(collation.rawValue)
                    }
                }.controlHover()
                Toggle("Include collation change in Preview", isOn: Binding(get: { model.draft.allowDestructive == true }, set: {
                    guard canEdit, model.draft.mariaDBCollationChange != nil else { return }
                    model.draft.allowDestructive = $0
                })).controlHover()
                Text("The collation changes string comparisons and sort order. The column keeps utf8mb4 and its stored bytes.")
                    .font(.caption).appSecondaryText()
            }
        }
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
    private var mariaDBTimestampHistoryAppendFields: some View {
        VStack(alignment: .leading, spacing: 8) {
            Text("The original session requires system_versioning_alter_history=KEEP. The appended nullable INT is visible as NULL in existing current and historical versions.")
                .font(.caption).appSecondaryText()
            if model.draft.hasMariaDBTimestampHistoryAppendIntent {
                HStack {
                    TextField("New INT column name", text: Binding(get: { model.draft.columns.first?.name ?? "" }, set: {
                        guard canEdit, model.draft.hasMariaDBTimestampHistoryAppendIntent else { return }
                        model.draft.columns[0].name = $0
                    })).textFieldStyle(.roundedBorder)
                    ControlIconButton(systemName: "minus.circle") { model.draft = .init(columns: []) }
                        .accessibilityLabel("Remove new column")
                }
            } else if !model.hasDraft {
                Button("Add Nullable INT Column") { model.beginMariaDBTimestampHistoryAppend() }
                    .controlHover().disabled((model.baseline?.columns.count ?? 128) >= 128)
            } else {
                Button("Clear Draft") { model.draft = .init(columns: []) }.controlHover()
            }
        }
    }
    private var mariaDBNativeStorageAppendFields: some View {
        VStack(alignment: .leading, spacing: 8) {
            if let engine = model.baseline?.mariaDBNativeStorageAppendEngine {
                Text("Append one nullable INT column to this \(engine) table. Apply rebuilds the table with an exclusive lock.")
                    .font(.caption).appSecondaryText()
            }
            if model.draft.isMariaDBNativeStorageAppend {
                HStack {
                    TextField("New INT column name", text: Binding(get: { model.draft.columns.first?.name ?? "" }, set: {
                        guard canEdit, model.draft.isMariaDBNativeStorageAppend else { return }
                        model.draft.columns[0].name = $0
                        model.draft.allowDestructive = nil
                    })).textFieldStyle(.roundedBorder)
                    ControlIconButton(systemName: "minus.circle") { model.draft = StructureDraft(columns: []) }.accessibilityLabel("Remove new column")
                }
                Toggle("Include table rebuild in Preview", isOn: Binding(get: { model.draft.allowDestructive == true }, set: { model.draft.allowDestructive = $0 })).controlHover()
            } else if model.draft == StructureDraft(columns: []) {
                Button("Add Nullable INT Column") {
                    let column = StructureColumn(name: "", type: .init(kind: "integer"), nullable: true, default: .init(kind: "null"))
                    model.draft = StructureDraft(columns: [column], authoringVersion: 4)
                }.controlHover().disabled((model.baseline?.columns.count ?? 128) >= 128)
            } else {
                Text("Remove other edits before previewing the native table rebuild.").font(.caption).appSecondaryText()
                Button("Clear Draft") { model.draft = StructureDraft(columns: []) }.controlHover()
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
                    mariaDBStoredAppendAvailable: model.mariaDBStoredAppendAvailable,
                    plainIntegerCreate: model.draft.mariaDBCreateEngine != nil || model.draft.mariaDBTimestampHistory, canRemove: !model.create || model.draft.columns.count > 1) {
                    guard canEdit, model.draft.columns.indices.contains(i) else { return }
                    let removed = model.draft.columns.remove(at: i)
                    let fills = (model.draft.backfills ?? []).filter { !StructureTarget.sameIdentifier($0.column, removed.name) }
                    model.draft.backfills = fills.isEmpty ? nil : fills
                    model.draft.columnOrder = model.draft.columnOrder?.filter { !StructureTarget.sameIdentifier($0, removed.name) }
                    if model.draft.destructive { model.draft.allowDestructive = nil }
                }
            }
            if !model.mariaDBColumnAuthoringPermitted {
                Text(model.mariaDBAutoIncrementCreateAvailable ? "A new MariaDB table supports nullable virtual and stored generated columns and one AUTO_INCREMENT with an explicit single-column primary key." : model.mariaDBStoredAppendAvailable ? "A STORED append requires one nullable signed integer column with a reviewed arithmetic expression and no other edits." : model.mariaDBGeneratedColumnsAvailable ? "Append supports nullable virtual generated columns. Remove stored generation, identity, and changes to existing generated columns." : "Remove generation and identity changes from this draft to use it with the connected MariaDB helper.")
                    .font(.caption).appSecondaryText()
            }
            if model.create {
                Button("Add Column") {
                    guard canEdit, model.draft.columns.count < 128 else { return }
                    model.draft.columns.append(TableStructureEditorModel.emptyColumn)
                }.controlHover().disabled(!canEdit || model.draft.columns.count >= 128)
            }
            if model.draft.mariaDBTimestampHistory {
                timestampHistoryPrimaryKey
            } else if model.draft.mariaDBCreateEngine == nil {
                TableStructureIntentEditors(model: model, allowCrossDatabase: allowCrossDatabase)
            }
            if !model.create && model.permitsAdvanced("reconstruction") { TableStructureReconstructionEditor(model: model) }
            }.disabled(model.draft.dropTable)
            if model.draft.dropTable {
                Toggle("Include table deletion in Preview", isOn: Binding(get: { model.draft.allowDestructive == true }, set: { model.draft.allowDestructive = $0 })).controlHover()
            }
        }
    }
    @ViewBuilder
    private var timestampHistoryPrimaryKey: some View {
        let keys = model.draft.keys ?? []
        if keys.isEmpty || (keys.count == 1 && keys[0].action == "add" && keys[0].kind == "primary" &&
                            keys[0].name == "PRIMARY" && keys[0].columns?.count == 1) {
            let names = model.draft.columns.filter { column in
                column.valid && !column.nullable && column.default.kind == "none" && ["integer", "bigint"].contains(column.type.kind)
            }.map(\.name)
            StructureExactNamePicker(title: "Primary key", placeholder: "Choose a required column", names: names,
                                     selection: Binding(get: { model.draft.keys?.first?.columns?.first ?? "" }, set: { name in
                guard canEdit else { return }
                model.draft.keys = name.isEmpty ? nil : [.init(action: "add", kind: "primary", name: "PRIMARY", columns: [name])]
            })).disabled(!canEdit)
        } else {
            Text("Turn off Keep row history to revise the other key edits.")
                .font(.caption).appSecondaryText()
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
