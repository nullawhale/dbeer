import AppKit
import SwiftUI

@main
struct DBeerApp: App {
    @NSApplicationDelegateAdaptor(AppDelegate.self) private var appDelegate

    var body: some Scene {
        Window("DBeer", id: "workspace") {
            Group {
                if let workspace = appDelegate.workspace {
                    ApplicationWorkspaceView(workspace: workspace)
                } else { WorkspaceView(model: appDelegate.model, editorThemes: appDelegate.editorThemes,
                    appearance: appDelegate.appearance) }
            }
                .frame(minWidth: 900, minHeight: 620)
                .task { await appDelegate.start() }
        }
        .defaultSize(width: 1120, height: 760)
        .windowStyle(.hiddenTitleBar)
        .windowToolbarStyle(.unifiedCompact)
        .commands {
            if let workspace = appDelegate.workspace {
                WorkspaceCommands(workspace: workspace)
            } else { ConnectionCommands(model: appDelegate.model) }
        }

        Settings {
            // Theme the panels so toolbar symbols retain native template rendering.
            TabView {
                AppearanceSettingsView(appearance: appDelegate.appearance, editorThemes: appDelegate.editorThemes)
                    .tabItem { Label("Appearance", systemImage: "paintpalette") }
                EditorSettingsView()
                    .applicationTheme(appearance: appDelegate.appearance)
                    .tabItem { Label("Editor", systemImage: "text.cursor") }
                if let workspace = appDelegate.workspace {
                    if let agents = appDelegate.agents {
                        AgentAccessSettingsView(coordinator: agents, brokerError: appDelegate.agentBrokerError,
                            revoke: { await appDelegate.revokeAgent($0) })
                            .applicationTheme(appearance: appDelegate.appearance)
                            .tabItem { Label("Agents", systemImage: "person.badge.key") }
                    }
                    ResultCopySettingsView(settings: workspace.copySettings)
                        .applicationTheme(appearance: appDelegate.appearance)
                        .tabItem { Label("Copying", systemImage: "doc.on.doc") }
                    ShortcutSettingsView(store: workspace.commandShortcuts)
                        .applicationTheme(appearance: appDelegate.appearance)
                        .tabItem { Label("Shortcuts", systemImage: "keyboard") }
                }
            }
        }
    }
}

private struct ConnectionCommands: Commands {
    @ObservedObject var model: WorkspaceModel
    var workspace: ApplicationWorkspace?

    var body: some Commands {
        CommandGroup(replacing: .newItem) {
            Button("New Connection…") { model.isConnectionEditorPresented = true }
                .keyboardShortcut("n", modifiers: .command)
                .disabled(model.isConnectionEditorPresented || model.isSavingConnection)
            Button("New SQL Tab") { workspace?.newDocument() }
                .keyboardShortcut("t", modifiers: .command)
                .disabled(workspace == nil)
        }
    }
}

private struct WorkspaceCommands: Commands {
    @ObservedObject var workspace: ApplicationWorkspace
    @ObservedObject private var commands: AppCommandRegistry

    init(workspace: ApplicationWorkspace) {
        self.workspace = workspace
        self.commands = workspace.commands
    }

    var body: some Commands {
        CommandGroup(replacing: .newItem) {
            commandItem(.newConnection)
            commandItem(.newSQLTab)
            commandItem(.closeTab)
            commandItem(.reopenClosedTab)
            commandItem(.openSQL)
            Button("Preview Parquet…") { workspace.showDuckDBParquetPreview() }
                .disabled(!workspace.canManageWorkspace || workspace.duckDBParquetPreview != nil || workspace.duckDBLogicalRestore != nil)
            commandItem(.attachSQLFolder)
            commandItem(.checkSQLFiles)
        }
        CommandGroup(replacing: .saveItem) {
            commandItem(.saveSQL)
            commandItem(.saveSQLAs)
        }
        CommandGroup(after: .textEditing) {
            commandItem(.findInConnections)
        }
        CommandGroup(after: .pasteboard) {
            commandItem(.copyAsJSON)
            commandItem(.copyAsMarkdown)
            commandItem(.copyAsSQLInsert)
        }
        CommandGroup(after: .sidebar) {
            commandItem(.toggleConnectionsPanel)
            commandItem(.toggleFilesPanel)
            commandItem(.toggleSQLLibraryPanel)
            commandItem(.toggleInvestigationsPanel)
        }
        CommandMenu("Editor") {
            ForEach(SQLToolCommand.allCases) { tool in
                commandItem(tool.commandID)
            }
        }
        CommandMenu("Query") {
            commandItem(.runCurrent)
            commandItem(.runScript)
            commandItem(.explain)
            commandItem(.explainAnalyze)
            commandItem(.explainOnWorkingCopy)
            commandItem(.analyzeOnWorkingCopy)
            Menu("DuckDB Raw Plan") {
                ForEach(AppCommandID.duckDBRawExplainCommands, id: \.self) { commandItem($0) }
            }
            Menu("Run to File") {
                commandItem(.runToJSON)
                commandItem(.runToCSV)
                commandItem(.runToParquet)
            }
            commandItem(.stop)
            Divider()
            commandItem(.showSQLHistory)
            Button("Result Snapshots…") { workspace.isSnapshotsPresented = true }
                .disabled(!workspace.canManageWorkspace)
            Button("Saved Execution Plans…") { workspace.isPlansPresented = true }
            Button("Saved Operation Evidence…") { workspace.isSavedEvidencePresented = true }
                .disabled(!workspace.canManageWorkspace)
            Button("Local Relationships…") { workspace.presentLogicalRelationships() }
                .disabled(!workspace.canManageWorkspace)
                .disabled(!workspace.canManageWorkspace)
        }
        CommandMenu("Connections") {
            Button("Compare Table Data…") { workspace.showDataComparison() }
                .disabled(!workspace.canManageWorkspace)
            Button("Compare Schema Structure…") { workspace.showSchemaComparison() }
                .disabled(!workspace.canManageWorkspace)
            Divider()
            Button("Restore DuckDB Logical Backup…") { workspace.showDuckDBLogicalRestore() }
                .disabled(!workspace.canShowDuckDBLogicalRestore)
            commandItem(.importConnections)
            commandItem(.exportConnections)
        }
        CommandGroup(after: .windowArrangement) {
            commandItem(.splitRight)
            commandItem(.splitLeft)
            commandItem(.splitUp)
            commandItem(.splitDown)
            commandItem(.unsplitCurrent)
            commandItem(.unsplitAll)
            Divider()
            commandItem(.previousTab)
            commandItem(.nextTab)
        }
    }

    private func commandItem(_ command: AppCommandID) -> some View {
        let shortcut = commands.shortcuts.shortcut(for: command)
        return Button(commands.title(for: command)) { commands.perform(command) }
            .keyboardShortcut(shortcut.map { KeyboardShortcut($0.keyEquivalent, modifiers: $0.eventModifiers) })
            .disabled(!commands.canPerform(command))
    }
}

@MainActor
final class AppDelegate: NSObject, NSApplicationDelegate, ObservableObject {
    let appearance: AppAppearance
    let editorThemes: EditorThemeStore
    let buttonFocusPolicy = NativeButtonFocusPolicy()
    let model: WorkspaceModel
    let workspace: ApplicationWorkspace?
    let agents: AgentAccessCoordinator?
    @Published private(set) var agentBrokerError: String?
    private var agentBroker: AgentSocketBroker?
    private let terminationReply: (@MainActor (Bool) -> Void)?
    private var hasStarted = false
    private var isTerminating = false

    override convenience init() {
        let workspace = ApplicationWorkspace(documentStore: FileSQLDocumentStore())
        self.init(model: workspace.library, workspace: workspace)
    }

    init(model: WorkspaceModel,
         workspace: ApplicationWorkspace? = nil,
         terminationReply: (@MainActor (Bool) -> Void)? = nil) {
        self.model = model
        self.workspace = workspace
        self.editorThemes = workspace?.editorThemes ?? EditorThemeStore()
        self.appearance = workspace?.appearance ?? AppAppearance(editorThemes: self.editorThemes)
        self.terminationReply = terminationReply
        if let workspace {
            self.agents = AgentAccessCoordinator(profiles: { [weak workspace] in workspace?.library.savedConnections ?? [] },
                settings: { [weak workspace] profile in try await workspace?.agentConnectionSettings(profile) },
                approve: { name, profiles in await AgentAccessApproval.present(clientName: name, profiles: profiles) },
                confirm: AgentAccessApproval.confirm)
        } else { self.agents = nil }
        super.init()
    }

    func applicationDidFinishLaunching(_ notification: Notification) {
        buttonFocusPolicy.start()
        appearance.start()
    }

    func start() async {
        guard !hasStarted else { return }
        hasStarted = true
        let settings = await StartupConnection.load(arguments: CommandLine.arguments)
        if let workspace { await workspace.start(startupConnection: settings) }
        else { await model.start(startupConnection: settings) }
        if let agents, !isTerminating {
            let broker = AgentSocketBroker(onRequest: { [weak agents] id, request in
                guard let agents else { return AgentResponse(id: request.id, ok: false, error: "DBeer is shutting down.") }
                return await agents.handle(clientID: id, request: request)
            }, onDisconnect: { [weak agents] id in await agents?.disconnect(clientID: id) })
            do { try broker.start(); agentBroker = broker }
            catch { agentBrokerError = "Local agent access could not start. Close other DBeer instances and restart the app." }
        }
    }

    func applicationShouldTerminateAfterLastWindowClosed(_ sender: NSApplication) -> Bool {
        true
    }

    func revokeAgent(_ id: UUID) async {
        agentBroker?.disconnect(clientID: id)
        await agents?.revoke(clientID: id)
    }

    func applicationShouldTerminate(_ sender: NSApplication) -> NSApplication.TerminateReply {
        guard !isTerminating else { return .terminateLater }
        isTerminating = true
        Task {
            if let workspace {
                guard await workspace.prepareToClose(.application) else {
                    isTerminating = false
                    if let terminationReply { terminationReply(false) }
                    else { sender.reply(toApplicationShouldTerminate: false) }
                    return
                }
                agentBroker?.stop(); agentBroker = nil
                await agents?.shutdown()
                await workspace.shutdown()
            }
            else { await model.shutdown() }
            if let terminationReply { terminationReply(true) }
            else { sender.reply(toApplicationShouldTerminate: true) }
        }
        return .terminateLater
    }
}

