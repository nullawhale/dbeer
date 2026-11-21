import SwiftUI

struct ProfileImportView: View {
    @ObservedObject var workspace: ApplicationWorkspace

    var body: some View {
        VStack(alignment: .leading, spacing: 14) {
            Text("Import Connections").font(.title2)
            Text("Choose the connections to import. Each selected profile becomes a new connection. Enter your own password in Edit Connection after importing.")
                .font(.callout).appSecondaryText()
            HStack {
                Button("Select All") { workspace.selectAllImportProfiles(true) }.controlHover()
                    .accessibilityIdentifier("selectAllImportProfiles")
                Button("Deselect All") { workspace.selectAllImportProfiles(false) }.controlHover()
                    .accessibilityIdentifier("deselectAllImportProfiles")
                Spacer()
                Text("\(workspace.selectedImportProfiles.count) of \(workspace.importPreview?.count ?? 0) selected")
                    .font(.callout).appSecondaryText()
            }.disabled(workspace.isImportingProfiles)
            List(workspace.importPreview ?? []) { imported in
                HStack(alignment: .top, spacing: 10) {
                    Toggle("Import \(imported.profile.name)", isOn: Binding(
                        get: { imported.isSelected },
                        set: { workspace.selectImportProfile(imported.id, selected: $0) })).controlHover()
                        .toggleStyle(.checkbox).labelsHidden()
                        .accessibilityIdentifier("import-profile-\(imported.id.uuidString)")
                    VStack(alignment: .leading, spacing: 6) {
                        Text(imported.profile.name).font(.headline)
                        if imported.profile.engine.usesLocalDatabaseFile {
                            Text(imported.profile.localDatabaseFile.flatMap { $0.path.isEmpty ? nil : $0.path } ?? imported.localDatabaseFileNameHint ?? imported.profile.engine.displayName + " database")
                                .font(.callout).textSelection(.enabled)
                            Button(imported.requiresLocalDatabaseSelection ? "Choose Local Database…" : "Change Database…") {
                                workspace.chooseImportedLocalDatabaseFile(imported.id)
                            }.controlHover().disabled(!imported.isSelected)
                            if imported.requiresLocalDatabaseSelection {
                                Text("Choose a database on this Mac before importing.").font(.caption).foregroundStyle(.orange)
                            }
                        } else {
                        Text("\(imported.profile.engine.displayName) · \(imported.profile.user)@\(imported.profile.host):\(imported.profile.port)/\(imported.profile.database)")
                            .font(.callout).textSelection(.enabled)
                        HStack {
                            Text("TLS: \(imported.profile.sslMode)").font(.caption).appSecondaryText()
                            if imported.profile.sslRootCert != nil {
                                Button(imported.requiresCASelection ? "Choose Missing CA File…" : "Change CA File…") {
                                    workspace.chooseImportedCA(imported.id)
                                }.controlHover()
                                .disabled(!imported.isSelected)
                            }
                        }
                        }
                        if let ssh = imported.profile.ssh {
                            Text("SSH: \(ssh.user)@\(ssh.host):\(ssh.port) · \(ssh.authMethod.label)").font(.caption).appSecondaryText()
                            if ssh.authMethod == .privateKey {
                                Button(imported.requiresSSHKeySelection ? "Choose Local SSH Key…" : "Change SSH Key…") {
                                    workspace.chooseImportedSSHKey(imported.id)
                                }.controlHover().disabled(!imported.isSelected)
                            }
                            if imported.requiresSSHKeySelection {
                                Text("Select a private key on this Mac before importing.").font(.caption).foregroundStyle(.orange)
                            }
                        }
                        if imported.requiresCASelection {
                            Text("The CA file is unavailable on this Mac.").font(.caption).foregroundStyle(.orange)
                        }
                    }
                }.padding(.vertical, 6)
            }.disabled(workspace.isImportingProfiles)
            if let error = workspace.importError { Text(error).foregroundStyle(.orange).textSelection(.enabled) }
            HStack {
                Button("Cancel") { workspace.importPreview = nil }.controlHover().keyboardShortcut(.cancelAction)
                    .disabled(workspace.isImportingProfiles)
                Spacer()
                Button("Import Selected") { Task { await workspace.importProfiles() } }.controlHover()
                    .buttonStyle(.borderedProminent).keyboardShortcut(.defaultAction)
                    .disabled(!workspace.canImportProfiles)
                    .accessibilityIdentifier("importSelectedProfiles")
            }
        }.padding(20).frame(width: 720, height: 520)
            .tint(AppPalette.accent)
            .focusEffectDisabled()
            .interactiveDismissDisabled(workspace.isImportingProfiles)
    }
}
