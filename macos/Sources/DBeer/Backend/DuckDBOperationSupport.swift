import Foundation

/// Session descriptors narrow the checks for this exact connection. They
/// cannot authorize reviewed edits or supply capabilities missing at connect.
enum DuckDBOperationSupport {
    static let capability = "duckdbOperationSupportV1"

    static func eligible(_ settings: ConnectionSettings) -> Bool {
        settings.engine == .duckdb && settings.hasValidNativeFields &&
            settings.sessionPurpose == nil && settings.duckdbFileIdentity == nil &&
            settings.duckdbSearchMatchOpen == nil && settings.duckdbLinkOwner == nil
    }

    static func admits(_ command: BackendCommand) -> Bool {
        guard command.duckdbOperationSupport == true, let settings = command.connection, eligible(settings) else { return false }
        return command == .init(type: "connect", requestId: command.requestId, connection: settings, duckdbOperationSupport: true)
    }

    static func accepts(_ response: BackendMessage, for command: BackendCommand, advertised: Bool) -> Bool {
        let flags = Set(response.capabilities ?? [])
        if command.duckdbOperationSupport == nil {
            return response.operationSupport == nil && !flags.contains(capability)
        }
        guard advertised, admits(command), response.type == "connect.result", response.engine == .duckdb,
              response.transactionStatus == .idle, let settings = command.connection,
              flags.contains(capability), flags.count == response.capabilities?.count,
              let report = response.operationSupport, report.valid, report.engine == .duckdb, report.scope == .session else { return false }
        let readonly = settings.policy.readOnly && flags.contains(duckDBReadOnlyCapability) && flags.contains("serverReadOnly")
        let managed = !settings.policy.readOnly && flags.contains(DuckDBReviewedWriteAdmission.capability)
        guard readonly != managed else { return false }

        var expected: [String: OperationAvailability.State] = [:]
        func check(_ operation: String, _ available: Bool, afterMetadata: Bool = false) {
            expected[operation] = available ? (afterMetadata ? .requiresMetadata : .available) : .unavailable
        }
        check("execute", flags.contains("execute"))
        check("cancel", flags.contains("cancel"))
        check("catalog", flags.contains("catalog") && flags.contains(DuckDBCatalogAdmission.catalogCapability))
        check(DuckDBQueryParameters.queryCapability, readonly && flags.contains(DuckDBQueryParameters.queryCapability))
        check("gridEditing", managed && flags.contains("gridEditing") && flags.contains(DuckDBReviewedWriteAdmission.rowsCapability),
              afterMetadata: true)
        for operation in ["tableImportV1", "structure.preview", "structure.apply", "structure.physical.preview", "structure.physical.apply"] {
            check(operation, false)
        }
        check("session.monitor", flags.contains(DuckDBLocalMonitor.capability))
        for mode in [ExplainMode.plan, .analyze] {
            let explain = readonly && flags.contains(DuckDBExplainAdmission.capability) && flags.contains("visualExplainV1") &&
                response.explainSupport?.valid == true && response.explainSupport?.modes.contains(mode) == true
            check("explain." + mode.rawValue, explain)
        }
        check("explain.selection", readonly && flags.contains(DuckDBExplainAdmission.capability) &&
            flags.contains("visualExplainV1") && response.explainSupport?.valid == true)
        for name in [DuckDBRunToFileAdmission.capability, DuckDBBackupRequest.capability] {
            check(name, readonly && flags.contains(name))
        }
        let logical = DuckDBBackupKind.logical.capability
        check(logical, readonly && flags.contains(logical), afterMetadata: true)
        check(DuckDBCheckpoint.capability, managed && flags.contains(DuckDBCheckpoint.capability), afterMetadata: true)
        check("tuning.inspect", readonly && flags.contains(TuningInspectRequest.duckDBCapability), afterMetadata: true)
        return expected.count == report.operations.count && report.operations.allSatisfy { expected[$0.operation] == $0.state }
    }
}
