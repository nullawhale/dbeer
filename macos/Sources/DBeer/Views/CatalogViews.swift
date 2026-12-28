import AppKit
import SwiftUI

struct ProfileCatalogRow: View {
    let profile: SavedConnection
    @ObservedObject var workspace: ApplicationWorkspace
    let edit: () -> Void
    let duplicate: () -> Void
    let delete: () -> Void
    private var expanded = SwiftUI.State(initialValue: false)
    private var isExpanding = SwiftUI.State(initialValue: false)

    init(profile: SavedConnection, workspace: ApplicationWorkspace, edit: @escaping () -> Void,
         duplicate: @escaping () -> Void, delete: @escaping () -> Void) {
        self.profile = profile
        self.workspace = workspace
        self.edit = edit
        self.duplicate = duplicate
        self.delete = delete
    }

    private var isConnected: Bool { workspace.services[profile.id]?.connectionState == .connected }

    @ViewBuilder var body: some View {
        if !workspace.canReadCatalog(profile.id) {
            row.accessibilityIdentifier("profile-\(profile.id.uuidString)")
        } else {
            disclosure
        }
    }

    private var disclosure: some View {
        DisclosureGroup(isExpanded: Binding(get: { expanded.wrappedValue }, set: { setExpanded($0) })) {
            catalog
        } label: {
            row.padding(.leading, 8)
        }
        .onChange(of: isConnected) { _, value in
            if !value { expanded.wrappedValue = false }
        }
        .accessibilityIdentifier("profile-\(profile.id.uuidString)")
    }

    private func setExpanded(_ value: Bool) {
        guard value else { expanded.wrappedValue = false; return }
        guard !isExpanding.wrappedValue else { return }
        isExpanding.wrappedValue = true
        Task { @MainActor in
            defer { isExpanding.wrappedValue = false }
            await workspace.connectProfile(profile.id)
            guard isConnected else { return }
            expanded.wrappedValue = true
            await workspace.loadSchemas(profile.id)
        }
    }

    private var catalog: some View {
        Group {
            if profile.engine == .cassandra && isConnected {
                Button { Task { await workspace.showClusterNodes(profile.id) } } label: {
                    Label("Cluster Nodes", systemImage: "server.rack")
                }
                .buttonStyle(.plain).controlHover()
                .help("Show discovered Cassandra nodes and driver status")
                .accessibilityIdentifier("showClusterNodes-\(profile.id.uuidString)")
            }
            if !workspace.catalogSearch.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
                if workspace.services[profile.id]?.connectionState != .connected {
                    Text("Connect to search this profile.").font(.caption).appSecondaryText()
                } else if let results = workspace.catalogSearchResults[profile.id] {
                    if results.isEmpty { Text("No matching objects").font(.caption).appSecondaryText() }
                    ForEach(results) { node in CatalogBranchView(node: node, workspace: workspace, showSchema: true) }
                } else { ProgressView().controlSize(.small) }
            } else if let roots = workspace.catalogRoots[profile.id] {
                ForEach(roots) { node in CatalogBranchView(node: node, workspace: workspace) }
            } else if workspace.catalogErrors[profile.id] == nil { ProgressView().controlSize(.small) }
            if let error = workspace.catalogErrors[profile.id] {
                Text(error).font(.caption).foregroundStyle(.orange).textSelection(.enabled)
                Button("Retry") { Task { await workspace.loadSchemas(profile.id, refresh: true) } }.controlHover()
            }
        }
    }

    private var row: some View {
        HStack(spacing: 8) {
            DatabaseEngineIcon(engine: profile.engine)
            HStack(alignment: .firstTextBaseline, spacing: 6) {
                Text(profile.name).lineLimit(1)
                if profile.policy.environment != .unspecified {
                    Text(profile.policy.environment.label)
                        .font(.caption2.weight(.regular))
                        .foregroundStyle(.tertiary)
                        .fixedSize()
                }
            }
            Spacer(minLength: 0)
            ZStack {
                if isConnected {
                    Circle().fill(.green).frame(width: 6, height: 6)
                } else if isExpanding.wrappedValue {
                    ProgressView().controlSize(.mini)
                }
            }
            .frame(width: 16, height: 16)
        }
        .contentShape(Rectangle())
        .onTapGesture(count: 2) {
            if workspace.canReadCatalog(profile.id) { setExpanded(!expanded.wrappedValue) }
            else { Task { await workspace.connectProfile(profile.id) } }
        }
        .onTapGesture { Task { await workspace.library.selectConnection(profile.id) } }
        .catalogRowHover()
        .catalogRowContextMenu { contextMenu }
        .help(workspace.services[profile.id]?.connectionProgress ?? "\(profile.endpointDescription)")
    }

    private var contextMenu: NSMenu {
        let menu = NSMenu()
        if isConnected {
            menu.addCatalogAction("Disconnect") { Task { await workspace.disconnectProfile(profile.id) } }
        } else if workspace.services[profile.id]?.isConnecting == true {
            menu.addCatalogAction("Cancel Connection") { workspace.services[profile.id]?.cancelConnection() }
        } else {
            menu.addCatalogAction("Connect", enabled: workspace.services[profile.id]?.isConnecting != true) {
                Task { await workspace.connectProfile(profile.id) }
            }
        }
        menu.addCatalogAction(profile.engine == .mongodb ? "New JSON Script" : "New SQL Tab") { workspace.newDocument(profileID: profile.id) }
        if workspace.supportsSchemaBundle(profile) {
            menu.addCatalogAction("Export Schema Bundle…", enabled: workspace.canManageWorkspace) { workspace.showSchemaBundle(profile) }
        }
        if DuckDBValueSearchAdmission.allows(profile) {
            menu.addCatalogAction("Find Data…", enabled: workspace.canManageWorkspace) { workspace.showDatabaseValueSearch(profile) }
        }
        if [.postgresql, .mysql, .mariadb].contains(profile.engine) {
            menu.addCatalogAction("Create Table from CSV…", enabled: workspace.canManageWorkspace) { workspace.showDataTransfer(profile) }
            menu.addCatalogAction("Copy Table to Connection…", enabled: workspace.canManageWorkspace) { workspace.showDataTransfer(profile, mode: "table") }
            menu.addCatalogAction("Backup Database…", enabled: workspace.canManageWorkspace) { workspace.showDatabaseTools(profile) }
            menu.addCatalogAction("Restore Database…", enabled: workspace.canManageWorkspace) { workspace.showDatabaseTools(profile, restore: true) }
            menu.addCatalogAction("Session Monitor…", enabled: workspace.canShowSessionMonitor(profile)) {
                workspace.showSessionMonitor(profile)
            }
        }
        if profile.engine == .duckdb {
            menu.addCatalogAction("Session Monitor…", enabled: workspace.canShowSessionMonitor(profile)) {
                workspace.showSessionMonitor(profile)
            }
            if DuckDBTransferTargetAdmission.allows(profile.settings(password: "")) {
                menu.addCatalogAction("Import CSV or TSV…", enabled: workspace.canManageWorkspace) { workspace.showDataTransfer(profile) }
                menu.addCatalogAction("Review Checkpoint…", enabled: workspace.canCheckpointDuckDB(profile)) {
                    Task { await workspace.reviewDuckDBCheckpoint(profile) }
                }
                menu.addCatalogAction("Import Parquet…", enabled: workspace.canManageWorkspace) { workspace.showDataTransfer(profile, mode: "parquet") }
            }
            if DuckDBTransferSourceAdmission.allows(profile.settings(password: "")) {
                menu.addCatalogAction("Copy Table to Connection…", enabled: workspace.canManageWorkspace) {
                    workspace.showDataTransfer(profile, mode: "table")
                }
            }
            menu.addCatalogAction("Backup Database…", enabled: workspace.canBackUpDuckDB(profile)) {
                workspace.showDuckDBBackup(profile)
            }
            menu.addCatalogAction("Export Logical Backup…", enabled: workspace.canBackUpDuckDB(profile, kind: .logical)) {
                workspace.showDuckDBBackup(profile, kind: .logical)
            }
        }
        if profile.engine == .cassandra {
            menu.addCatalogAction("Cluster Nodes…", enabled: isConnected) {
                Task { await workspace.showClusterNodes(profile.id) }
            }
        }
        if workspace.canReadCatalog(profile.id) {
            menu.addCatalogAction("Refresh") { Task { await workspace.loadSchemas(profile.id, refresh: true) } }
        }
        menu.addItem(.separator())
        menu.addCatalogAction("Export Connection…") { workspace.exportProfiles([profile]) }
        menu.addCatalogAction("Edit Connection…") { edit() }
        menu.addCatalogAction("Duplicate Connection…", enabled: !workspace.library.isSavingConnection,
            identifier: "duplicateConnection") { duplicate() }
        menu.addCatalogAction("Delete Connection…") { delete() }
        return menu
    }
}

struct CatalogBranchView: View {
    @ObservedObject var node: CatalogNode
    @ObservedObject var workspace: ApplicationWorkspace
    var showSchema = false

    var body: some View {
        Group {
            if node.isExpandable {
                DisclosureGroup(isExpanded: $node.isExpanded) {
                    if node.isLoading { ProgressView().controlSize(.mini) }
                    if let error = node.error {
                        Text(error).font(.caption).foregroundStyle(.orange).textSelection(.enabled)
                        Button("Retry") { Task { await workspace.expand(node, refresh: true) } }.controlHover()
                    }
                    if let children = node.children {
                        ForEach(children) { child in
                            AnyView(CatalogBranchView(node: child, workspace: workspace))
                        }
                        if children.isEmpty { Text("No objects").font(.caption).appSecondaryText() }
                    }
                } label: { row }
                .onChange(of: node.isExpanded) { _, value in
                    if value { Task { await workspace.expand(node) } }
                }
            } else { row }
        }
    }

    private var contextMenu: NSMenu {
        let menu = NSMenu()
        if workspace.canOpenERDiagram(node) {
            menu.addCatalogAction("Open ER Diagram…") { workspace.openERDiagram(node) }
        }
        if workspace.canCreateTableStructure(node) {
            menu.addCatalogAction("Create Table…") { Task { await workspace.openTableStructure(node, create: true) } }
            if let compared = workspace.comparedDuckDBTable(for: node) {
                menu.addCatalogAction("Review Table from Comparison…") {
                    Task { await workspace.reviewComparedDuckDBTable(node, expectedID: compared.id) }
                }
            }
            if workspace.canCreateDuckDBSequenceTable(node) {
                menu.addCatalogAction("Create Table with Sequence…") {
                    Task { await workspace.openTableStructure(node, create: true, duckDBEdit: .sequenceCreate) }
                }
            }
            if workspace.canCreateDuckDBEnumTable(node) {
                menu.addCatalogAction("Create Table with ENUM…") {
                    Task { await workspace.openTableStructure(node, create: true, duckDBEdit: .enumCreate) }
                }
            }
        } else if workspace.canCreateDuckDBARTIndex(node) {
            if workspace.canReviewDuckDBTuningProposal(node) {
                menu.addCatalogAction("Review Tested ART Index…") {
                    Task { await workspace.reviewDuckDBTuningProposal(node) }
                }
            }
            menu.addCatalogAction("Create ART Index…") {
                Task { await workspace.openTableStructure(node, create: false, duckDBEdit: .artIndex) }
            }
        } else if node.kind == .object, workspace.canEditTableStructure(node) {
            menu.addCatalogAction("Edit Structure…") { Task { await workspace.openTableStructure(node, create: false) } }
        }
        if workspace.canRemoveDuckDBARTIndex(node) {
            menu.addCatalogAction("Remove ART Index…") {
                Task { await workspace.openTableStructure(node, create: false, duckDBEdit: .artIndexDrop) }
            }
        }
        if workspace.canWidenDuckDBPayload(node) {
            menu.addCatalogAction("Widen BIGINT to DECIMAL…") {
                Task { await workspace.openTableStructure(node, create: false, duckDBEdit: .payloadWiden) }
            }
        }
        if workspace.canInspectDuckDBStorage(node) {
            menu.addCatalogAction("Inspect Storage…") { Task { await workspace.inspectDuckDBStorage(node) } }
        }
        if workspace.canAppendDuckDBColumn(node) {
            menu.addCatalogAction("Append Column…") {
                Task { await workspace.openTableStructure(node, create: false, duckDBEdit: .columnAppend) }
            }
        }
        if workspace.canRenameDuckDBColumn(node) {
            menu.addCatalogAction("Rename Payload Column…") {
                Task { await workspace.openTableStructure(node, create: false, duckDBEdit: .columnRename) }
            }
        }
        if workspace.canChangeDuckDBTable(node) {
            menu.addCatalogAction("Rename or Drop Table…") {
                Task { await workspace.openTableStructure(node, create: false, duckDBEdit: .tableActions) }
            }
        }
        if workspace.canReconstructDuckDBTable(node) {
            menu.addCatalogAction("Rebuild Table…") {
                Task { await workspace.openTableStructure(node, create: false, duckDBEdit: .reconstruction) }
            }
        }
        if workspace.canManagePhysicalStructure(node) {
            menu.addCatalogAction(PhysicalOperationLabels.title(for: workspace.services[node.profileID]?.engine) + "…") { workspace.openPhysicalStructure(node) }
        }
        if workspace.canComposeMigration(node) {
            menu.addCatalogAction("Compose Migration…") { workspace.openMigration(node) }
        }
        if workspace.canImportTableData(node) {
            menu.addCatalogAction("Import CSV/TSV…", identifier: "importTableData") { Task { await workspace.openTableImport(node) } }
        }
        if node.kind == .object {
            menu.addCatalogAction(node.isPostgresType ? "Inspect Type…" : "Structure and Definition…") {
                Task { await workspace.inspect(node) }
            }
            if ["table", "view"].contains(node.objectKind) {
                if [.postgresql, .mysql, .mariadb, .sqlite].contains(node.engine) ||
                    node.engine == .duckdb && node.objectKind == "table" &&
                    workspace.library.savedConnections.contains(where: {
                        $0.id == node.profileID && DuckDBSchemaComparisonAdmission.ordinary($0.settings(password: ""))
                    }) {
                    menu.addCatalogAction("New Local Relationship…") {
                        workspace.editLogicalRelationship(sourceProfileID: node.profileID,
                            reference: .init(schema: node.schema, name: node.name, kind: node.objectKind))
                    }
                }
                if workspace.canBrowseCatalogData(node.profileID) {
                    menu.addCatalogAction("Open Data") { Task { await workspace.openData(node) } }
                    menu.addCatalogAction("Open in New Tab") { Task { await workspace.openData(node, inNewTab: true) } }
                }
                menu.addCatalogAction(node.engine == .mongodb ? "Generate Find Request" : "Generate SELECT") {
                    Task { await workspace.openGeneratedSelect(node) }
                }
            }
            menu.addCatalogAction("Copy Name") { Task { await workspace.copyName(node) } }
            if node.isPostgresType {
                menu.addCatalogAction("Refresh") { Task { await workspace.inspect(node) } }
            }
        }
        if node.isExpandable {
            menu.addCatalogAction("Refresh") { Task { await workspace.expand(node, refresh: true) } }
        }
        return menu
    }

    private var row: some View {
        Group {
            if node.isPostgresType {
                Button { Task { await workspace.inspect(node) } } label: { rowLabel }
                    .buttonStyle(.plain)
                    .focusable()
                    .accessibilityLabel("Inspect \(node.objectKind == "enum" ? "enum" : "type") \(node.schema).\(node.name)")
                    .accessibilityIdentifier("catalogObject-\(node.id.uuidString)")
            } else {
                rowLabel
                    .onTapGesture(count: 2) {
                        if node.isExpandable { node.isExpanded.toggle() }
                        else if node.kind == .object { Task { await workspace.inspect(node) } }
                    }
            }
        }
        .catalogRowHover()
        .catalogRowContextMenu { contextMenu }
        .help(node.detail ?? node.name)
    }

    private var rowLabel: some View {
        HStack(spacing: 6) {
            Image(systemName: node.symbol).appSecondaryText()
            Text(node.name).lineLimit(1)
            if showSchema { Text(node.schema).font(.caption2).appSecondaryText() }
        }
        .font(.callout)
        .padding(.leading, 8)
        .frame(maxWidth: .infinity, alignment: .leading)
        .contentShape(Rectangle())
    }
}

struct CatalogInspectionView: View {
    let inspection: CatalogInspection
    let close: () -> Void

    var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            HStack {
                Text(inspection.title).font(.title2)
                Spacer()
                Button("Done", action: close).controlHover().keyboardShortcut(.cancelAction)
            }.padding(.horizontal, 20).padding(.top, 20)
            if inspection.isLoading { ProgressView().padding(.horizontal, 20) }
            if let error = inspection.error {
                Text(error).foregroundStyle(.orange).textSelection(.enabled).padding(.horizontal, 20)
            }
            if let result = inspection.structure {
                Text(inspection.showsStorageInfo ? "Storage Segments" : "Columns").font(.headline).padding(.horizontal, 20)
                if inspection.showsStorageInfo, let summary = DuckDBStorageInfoAdmission.summary(result) {
                    Text(summary).font(.caption).foregroundStyle(.secondary).textSelection(.enabled).padding(.horizontal, 20)
                }
                ResultTableView(columns: inspection.showsStorageInfo ? DuckDBStorageInfoAdmission.displayColumns : result.columns ?? [],
                    rows: result.rows ?? [], sqliteValues: result.sqliteValues, nativeValues: result.nativeValues).frame(minHeight: 180)
                if inspection.showsStorageInfo, let notice = result.displayNotice {
                    Text(notice).foregroundStyle(.secondary).padding(.horizontal, 20)
                }
            }
            if let definition = inspection.definition {
                Text("Definition").font(.headline).padding(.horizontal, 20)
                ScrollView([.vertical, .horizontal]) {
                    Text(definition).font(.system(.callout, design: .monospaced)).textSelection(.enabled)
                        .frame(maxWidth: .infinity, alignment: .leading).padding(20)
                }.frame(minHeight: 180)
            }
        }
        .frame(minWidth: 760, minHeight: 500)
        .tint(AppPalette.accent)
        .focusEffectDisabled()
    }
}
