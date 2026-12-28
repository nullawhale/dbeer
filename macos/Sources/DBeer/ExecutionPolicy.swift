import AppKit
import Foundation
import SwiftUI

enum ConnectionEnvironment: String, CaseIterable, Codable, Identifiable, Sendable {
    case unspecified, development, staging, production
    var id: String { rawValue }
    var label: String {
        switch self {
        case .unspecified: "Not specified"
        case .development: "dev"
        case .staging: "stag"
        case .production: "prod"
        }
    }
    var color: Color {
        switch self {
        case .unspecified: .secondary
        case .development: .green
        case .staging: .orange
        case .production: .red
        }
    }
    var nativeColor: NSColor {
        switch self {
        case .unspecified: .secondaryLabelColor
        case .development: .systemGreen
        case .staging: .systemOrange
        case .production: .systemRed
        }
    }
}

struct ExecutionPolicy: Codable, Equatable, Sendable {
    var environment: ConnectionEnvironment = .unspecified
    var readOnly = false
    var label: String { environment.label + (readOnly ? " · Readonly" : "") }
}

struct OperationRequest: Codable, Equatable, Sendable {
    var type: String
    var sql: String?
    var export: ExportRequest?
    var changes: ChangesRequest?
    var explain: ExplainRequest?
    var structure: StructureApply?
    var parameters: [QueryParameterBinding]?
    var tableImport: TableImportRequest?
    @OptionalTransportPayload var duckdbCheckpointReview: String? = nil
    var nativeCommand: NativeCommand? = nil
    var queryId: String? = nil
    @OptionalTransportPayload var tuningValidation: TuningValidationRequest? = nil
    @OptionalTransportPayload var tuningSetting: TuningSettingRequest? = nil
}

struct StatementAssessment: Codable, Equatable, Sendable {
    var start: Int
    var end: Int
    var kind: String
    var reason: String
}

struct AssessedOperation: Codable, Equatable, Sendable {
    var kind: String
    var statements: [StatementAssessment]
    var explain: ExplainPreview?
    var tuningSetting: TuningSettingPreview? = nil
}

struct OperationAssessment: Codable, Equatable, Sendable {
    var sqliteFiles: [String]? = nil
    var decision: String
    var policy: ExecutionPolicy
    var operations: [AssessedOperation]
    var authorization: String?
    var valid: Bool {
        (sqliteFiles.map { $0.count <= 11 && $0.allSatisfy { $0.hasPrefix("/") && $0.utf8.count <= 32768 && !$0.contains("\0") } } ?? true) &&
        ["allow", "confirm", "deny"].contains(decision) && !operations.isEmpty && operations.count <= 1024 &&
            operations.allSatisfy { operation in
                ["read", "write", "destructive", "unknown"].contains(operation.kind) &&
                (operation.explain == nil || operation.explain?.valid == true) &&
                (operation.tuningSetting == nil || operation.tuningSetting?.valid == true) &&
                operation.statements.allSatisfy { $0.start >= 0 && $0.end >= $0.start &&
                    ["read", "write", "destructive", "unknown"].contains($0.kind) }
            } && (decision == "deny" ? authorization == nil : authorization.map(BackendMessage.validID) == true)
    }
}

struct OperationConfirmation: Sendable {
    let profile: SavedConnection
    let operations: [OperationRequest]
    let assessment: OperationAssessment
    let isScript: Bool
    var sourceSQL: String? = nil
    var generatedPreview: String? = nil

    static func standalone(profile: SavedConnection, database: String? = nil, preview: String) -> Self {
        var destination = profile
        if let database { destination.database = database }
        return Self(profile: destination, operations: [.init(type: "execute")],
            assessment: .init(decision: "confirm", policy: profile.policy,
                operations: [.init(kind: "write", statements: [])], authorization: nil),
            isScript: false, generatedPreview: preview)
    }
}

/// The displayed SQL is the exact batch evaluated by the helper. No execution
/// command is submitted until the modal has returned Execute.
enum ExecutionConfirmation {
    @MainActor static func present(_ confirmation: OperationConfirmation) async -> Bool {
        runModal(makeAlert(confirmation)) == .alertFirstButtonReturn
    }

    /// Cancel owns Return as the safe default. Route both cancellation keys
    /// here even when AppKit initially focuses the selectable SQL preview.
    @MainActor static func runModal(_ alert: NSAlert) -> NSApplication.ModalResponse {
        let monitor = NSEvent.addLocalMonitorForEvents(matching: .keyDown) { event in
            let consumed = MainActor.assumeIsolated {
                guard NSApp.modalWindow === alert.window, [36, 53, 76].contains(event.keyCode),
                      event.modifierFlags.intersection([.command, .control, .option, .shift]).isEmpty else { return false }
                alert.buttons[1].performClick(nil)
                return true
            }
            return consumed ? nil : event
        }
        defer { if let monitor { NSEvent.removeMonitor(monitor) } }
        return alert.runModal()
    }

    @MainActor static func makeAlert(_ confirmation: OperationConfirmation) -> NSAlert {
        let alert = NSAlert()
        alert.alertStyle = confirmation.assessment.decision == "confirm" ? .warning : .informational
        let isAnalyze = confirmation.operations.contains { $0.explain?.mode == .analyze }
        let isWorkingCopy = confirmation.operations.contains { $0.explain?.duckDBWorkingCopy == true }
        let isDMLAnalyze = confirmation.operations.contains { $0.explain?.writeIntent != nil }
        let suppressesTarget = confirmation.assessment.operations.contains { $0.explain?.support.dml?.analyzeTargetExecution == "suppresses" }
        let profile = confirmation.profile
        alert.messageText = isAnalyze ? "Run " + ExplainMode.analyze.title(engine: profile.engine) + "?" : confirmation.isScript ? "Review Entire SQL Script" : "Confirm Database Operation"
        alert.informativeText = "\(profile.name) · \(profile.engine.displayName) · \(profile.endpointDescription)\n\(profile.policy.label)\nDestructive and unknown commands require confirmation. Production confirms every evaluated write. Functions and database objects can hide side effects; use restricted database privileges for strict protection."
        if let files = confirmation.assessment.sqliteFiles { alert.informativeText += "\nSQLite files in this session:\n" + files.joined(separator: "\n") }
        if isWorkingCopy {
            alert.messageText = isAnalyze ? "Analyze on a DuckDB Working Copy?" : "Explain on a DuckDB Working Copy?"
            alert.informativeText = "\(profile.name) · \(profile.endpointDescription)\n" +
                "DBeer creates a temporary private copy of the DuckDB file and its write-ahead log. " +
                (isAnalyze ? "Analyze executes the selected statement inside that copy and rolls back its changes. " :
                    "Explain estimates the selected statement inside that copy. ") +
                "The original session stays read-only. Copying and planning are limited to 256 MiB and 30 seconds."
        } else if isAnalyze {
            alert.informativeText += "\n" + ExplainMode.analyze.title(engine: profile.engine) + " executes this query, consumes server resources, and may have side effects. It is not automatically rolled back."
            if profile.engine == .cassandra {
                alert.informativeText += "\nOnly the first server page (200 rows) is requested. Trace metadata is collected at consistency ONE; your selected read retains the saved consistency. Trace events are eventual and the bounded observation is incomplete."
            }
        }
        if isDMLAnalyze {
            let transactions = confirmation.operations.compactMap { $0.explain?.writeIntent?.expectedTransactionStatus }
            if suppressesTarget {
                alert.informativeText += "\n" + ExplainDMLResult.suppressedEffectsCaveat +
                    " The diagnostic uses the chosen SQL tab's current physical session and transaction context. Session state after execution is reported separately."
            } else {
                alert.informativeText += "\nDML Analyze performs real database writes in the chosen SQL tab's current physical session. " +
                    (transactions.contains("transaction") ? "Changes join the existing transaction and remain uncommitted until you commit it. " :
                        "The server's current transaction/autocommit settings decide whether changes commit or remain pending. ") +
                    ExplainDMLResult.effectsCaveat
            }
        }
        alert.addButton(withTitle: isWorkingCopy ? "Run on Working Copy" :
            isDMLAnalyze ? (suppressesTarget ? "Run DML Diagnostic" : "Execute DML Analyze") : "Execute")
        alert.addButton(withTitle: "Cancel")
        // Cancel is the default key action; Return must not accidentally approve.
        alert.buttons[0].keyEquivalent = ""
        alert.buttons[1].keyEquivalent = "\r"
        let scroll = NSScrollView(frame: NSRect(x: 0, y: 0, width: 680, height: 340))
        scroll.hasVerticalScroller = true
        scroll.hasHorizontalScroller = true
        let text = NSTextView(frame: NSRect(x: 0, y: 0, width: 660, height: 340))
        text.isEditable = false
        text.isSelectable = true
        text.isRichText = true
        text.isVerticallyResizable = true
        text.isHorizontallyResizable = false
        text.minSize = NSSize(width: 660, height: 340)
        text.maxSize = NSSize(width: 660, height: CGFloat.greatestFiniteMagnitude)
        text.textContainer?.widthTracksTextView = true
        text.textContainer?.containerSize = NSSize(width: 660, height: CGFloat.greatestFiniteMagnitude)
        text.textContainerInset = NSSize(width: 8, height: 8)
        text.autoresizingMask = [.width]
        let content = NSMutableAttributedString(string: "")
        content.append(NSAttributedString(string: profile.policy.label + "\n\n",
            attributes: [.font: NSFont.boldSystemFont(ofSize: 14), .foregroundColor: profile.policy.environment.nativeColor]))
        if let source = confirmation.sourceSQL {
            let destination = isWorkingCopy ? "Commands run on the private copy follow below." : "Commands sent to the server follow below."
            content.append(NSAttributedString(string: (confirmation.isScript ? "Entire script source\n" : profile.engine.hasEngineDiagnostics ? "Original query source\n" : "Original SQL source\n") + source + "\n\n" + destination + "\n",
                attributes: [.font: NSFont.monospacedSystemFont(ofSize: 12, weight: .regular), .foregroundColor: NSColor.labelColor]))
        }
        if let preview = confirmation.generatedPreview {
            content.append(NSAttributedString(string: "Generated SQL and bound parameters\n" + preview + "\n",
                attributes: [.font: NSFont.monospacedSystemFont(ofSize: 12, weight: .regular), .foregroundColor: NSColor.labelColor]))
        }
        for (index, operation) in confirmation.operations.enumerated() {
            let assessed = confirmation.assessment.operations[index]
            content.append(NSAttributedString(string: "\nCommand \(index + 1) · \(assessed.kind.uppercased())\n",
                attributes: [.font: NSFont.boldSystemFont(ofSize: 12), .foregroundColor: assessed.kind == "read" ? NSColor.secondaryLabelColor : NSColor.systemRed]))
            let encoder = JSONEncoder()
            encoder.outputFormatting = [.prettyPrinted, .sortedKeys]
            let payload = operation.nativeCommand.flatMap { try? encoder.encode($0) } ?? operation.tableImport.flatMap { try? encoder.encode($0) } ?? operation.changes.flatMap { try? encoder.encode($0) }
            let sql = assessed.explain?.sql ?? operation.sql ?? (payload.flatMap { String(data: $0, encoding: .utf8) } ?? "")
            let displayed = NSMutableAttributedString(string: sql, attributes: [.font: NSFont.monospacedSystemFont(ofSize: 12, weight: .regular), .foregroundColor: NSColor.labelColor])
            if operation.sql != nil {
                let bytes = Array(sql.utf8)
                for statement in assessed.statements where statement.kind != "read" && statement.end <= bytes.count {
                    if let prefix = String(bytes: bytes[..<statement.start], encoding: .utf8),
                       let fragment = String(bytes: bytes[statement.start..<statement.end], encoding: .utf8) {
                        displayed.addAttribute(.backgroundColor, value: NSColor.systemRed.withAlphaComponent(0.14),
                            range: NSRange(location: prefix.utf16.count, length: fragment.utf16.count))
                    }
                }
            }
            content.append(displayed)
            if let setting = assessed.tuningSetting {
                content.append(NSAttributedString(string: "\n" + setting.sql + "\nSeparate restore candidate: " + setting.restoreSQL + "\n" + setting.risks.joined(separator: "\n") + "\n",
                    attributes: [.font: NSFont.monospacedSystemFont(ofSize: 12, weight: .regular), .foregroundColor: NSColor.labelColor]))
            }
            content.append(NSAttributedString(string: "\n"))
            if let context = operation.explain?.context, operation.explain?.writeIntent != nil {
                content.append(NSAttributedString(string: "\nPhysical SQL tab: " + context.targetDocumentId +
                    "\nTransaction before execution: " + context.transactionStatus + "\n",
                    attributes: [.font: NSFont.monospacedSystemFont(ofSize: 12, weight: .regular), .foregroundColor: NSColor.systemRed]))
            }
            if let parameters = operation.tuningValidation?.original.parameters ?? operation.explain?.parameters ?? operation.parameters, !parameters.isEmpty,
               let data = try? encoder.encode(parameters), let preview = String(data: data, encoding: .utf8) {
                content.append(NSAttributedString(string: "Bound parameters\n" + preview + "\n",
                    attributes: [.font: NSFont.monospacedSystemFont(ofSize: 12, weight: .regular), .foregroundColor: NSColor.labelColor]))
            }
        }
        text.textStorage?.setAttributedString(content)
        text.setAccessibilityLabel("Entire operation preview")
        text.setAccessibilityIdentifier("executionSQLPreview")
        scroll.documentView = text
        alert.accessoryView = scroll
        return alert
    }
}
