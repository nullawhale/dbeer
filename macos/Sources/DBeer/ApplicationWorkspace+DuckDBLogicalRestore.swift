import AppKit
import UniformTypeIdentifiers

extension ApplicationWorkspace {
    var canShowDuckDBLogicalRestore: Bool {
        canManageWorkspace && duckDBLogicalRestore == nil && duckDBBackup == nil && duckDBParquetPreview == nil
    }

    func showDuckDBLogicalRestore(choosePackage: (() -> URL?)? = nil,
                                  executableURL: URL = BackendClient.bundledExecutableURL()) {
        guard canShowDuckDBLogicalRestore else { return }
        let selection = if let choosePackage { choosePackage() } else { chooseDuckDBLogicalPackage() }
        guard let selection, canShowDuckDBLogicalRestore else { return }
        duckDBLogicalRestore = DuckDBLogicalRestoreModel(package: selection, executableURL: executableURL)
    }

    func saveDuckDBLogicalRestore(_ model: DuckDBLogicalRestoreModel, chooseDestination: (() -> URL?)? = nil) async {
        guard canManageWorkspace, duckDBLogicalRestore === model, model.canApply else { return }
        let destination = if let chooseDestination { chooseDestination() } else { chooseDuckDBRestoreDestination() }
        guard let destination, canManageWorkspace, duckDBLogicalRestore === model else { return }
        await model.apply(to: destination)
    }

    func dismissDuckDBLogicalRestore() {
        guard let model = duckDBLogicalRestore, !model.isApplying else { return }
        duckDBLogicalRestore = nil
        Task { await model.close() }
    }

    private func chooseDuckDBLogicalPackage() -> URL? {
        let panel = NSOpenPanel()
        panel.canChooseFiles = false
        panel.canChooseDirectories = true
        panel.allowsMultipleSelection = false
        panel.prompt = "Review Backup"
        panel.message = "Select the folder created by DBeer’s DuckDB Logical Backup."
        return panel.runModal() == .OK ? panel.url : nil
    }

    private func chooseDuckDBRestoreDestination() -> URL? {
        let panel = NSSavePanel()
        if let fileType = UTType(filenameExtension: "duckdb") { panel.allowedContentTypes = [fileType] }
        panel.nameFieldStringValue = "restored.duckdb"
        panel.message = "Restore to a new local file. Existing files are kept."
        return panel.runModal() == .OK ? panel.url : nil
    }
}
