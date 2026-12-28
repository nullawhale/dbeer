import Foundation

struct MigrationOutcomeRecord {
    let profileID: UUID
    var report: MigrationExecutionDocument
}

@MainActor
private final class MigrationSessionLease {
    var client: BackendClient?
    var supportsTypedDuckDBCreate: Bool?
    var supportsDuckDBCreateGroup: Bool?
    var supportsDuckDBCreateAppend: Bool?
}

extension ApplicationWorkspace {
    func canComposeMigration(_ node: CatalogNode) -> Bool {
        guard migrationComposer == nil, let service = services[node.profileID] else { return false }
        if service.engine == .duckdb {
            return canManageWorkspace && canStartTableStructure(node.profileID) &&
                structureEditor == nil && tableImporter == nil && physicalStructure == nil &&
                service.connectionState == .connected && service.transactionStatus == .idle &&
                service.duckdb?.reviewedWrites == true && !service.policy.readOnly &&
                node.schema == "main" && (node.kind == .schema || node.kind == .group && node.objectKind == "table") &&
                service.capabilities.contains(DuckDBAtomicCreateMigrationAdmission.capability)
        }
        return canEditTableStructure(node) && service.capabilities.contains(structureMigrationsCapability)
    }
    func openMigration(_ node: CatalogNode) {
        guard canComposeMigration(node), structureEditor == nil, tableImporter == nil,
              let profile = library.savedConnections.first(where: { $0.id == node.profileID }),
              let service = services[profile.id], let originSession = service.sessionId else { return }
        let duckDB = profile.engine == .duckdb
        let capability = duckDB ? DuckDBAtomicCreateMigrationAdmission.capability : structureMigrationsCapability
        let encoder = JSONEncoder(); encoder.outputFormatting = .sortedKeys
        var identity = profile; identity.name = ""
        let bytes = try? encoder.encode(identity)
        let sshSnapshot = service.ssh
        let current: @MainActor () -> Bool = { [weak self, weak service] in
            guard let self, let service, self.services[profile.id] === service, service.connectionState == .connected,
                  service.sessionId == originSession,
                  !duckDB || service.capabilities.contains(capability),
                  let saved = self.library.savedConnections.first(where: { $0.id == profile.id }) else { return false }
            var savedIdentity = saved; savedIdentity.name = ""
            guard (try? encoder.encode(savedIdentity)) == bytes else { return false }
            let live = ConnectionSettings(host: service.host, port: Int(service.port) ?? -1, database: service.database, user: service.user,
                password: "", sslMode: service.sslMode, sslRootCert: service.sslRootCert.isEmpty ? nil : service.sslRootCert,
                engine: service.engine, policy: service.policy, contactPoints: service.contactPoints, localDatacenter: service.localDatacenter,
                consistency: service.consistency, ssh: service.ssh, passwordCommand: service.passwordCommand, mongodb: service.mongodb,
                sqlite: service.sqlite, duckdb: service.duckdb)
            return (try? encoder.encode(SavedConnection(id: profile.id, name: "", settings: live))) == bytes
        }
        guard current() else { return }
        let lease = MigrationSessionLease()
        let initial = StructureTarget(schema: node.schema, table: node.kind == .object ? node.name : "", create: duckDB)
        migrationComposer = MigrationComposerModel(profile: profile, initialTarget: initial,
            history: migrationOutcomeReports.filter { $0.profileID == profile.id }.map(\.report), connect: { [weak self] in
                guard let self, current(), let password = await self.library.passwordForConnection(profile.id), current() else {
                    throw ExecutionPolicyError(message: "The profile changed or its credentials are unavailable.")
                }
                let client = try await self.ensureHelper()
                guard current() else { throw ExecutionPolicyError(message: "The profile changed.") }
                var settings = profile.settings(password: password)
                guard sshSnapshot?.configuration == profile.ssh else { throw ExecutionPolicyError(message: "The SSH configuration changed. Reconnect the profile.") }
                settings.ssh = sshSnapshot
                settings.sessionPurpose = duckDB ? DuckDBAtomicCreateMigrationAdmission.purpose : "structure"
                try await SSHConnectionReview.prepare(settings, client: client)
                guard current() else { throw ExecutionPolicyError(message: "The connection changed during SSH preparation.") }
                let response = try await client.request(.connect(settings))
                guard let session = response.sessionId else { throw BackendTransportError(.invalidMessage) }
                guard current(), response.capabilities?.contains(capability) == true,
                      !duckDB || response.transactionStatus == .idle else {
                    _ = try? await client.request(.disconnect(sessionId: session))
                    throw ExecutionPolicyError(message: "The connection changed or the helper does not support migrations.")
                }
                lease.client = client
                lease.supportsTypedDuckDBCreate = response.capabilities?.contains(DuckDBStructureCreateAdmission.typedCapability) == true
                lease.supportsDuckDBCreateGroup = response.capabilities?.contains(DuckDBAtomicCreateMigrationAdmission.groupCapability) == true
                lease.supportsDuckDBCreateAppend = response.capabilities?.contains(DuckDBAtomicCreateMigrationAdmission.createAppendCapability) == true
                return session
            }, send: { command in
                guard let client = lease.client else { throw BackendTransportError(.notReady) }
                return try await client.request(command)
            }, authorize: { [weak self] apply, plan, session in
                guard let self, current(), let client = lease.client else { throw ExecutionPolicyError(message: "The connection changed.") }
                return try await self.authorizeOperations([.init(type: "structure.migration.apply", structure: apply)],
                    sessionID: session, profile: profile, client: client, generatedPreview: MigrationReviewText.confirmation(plan), forceConfirmation: true)
            }, bindingIsCurrent: current, operationsAllowed: { [weak self] in self?.canStartTableStructure(profile.id) == true },
            helperIsClosed: { guard let client = lease.client else { return false }; return await client.hasExited() },
            allowsMariaDBSupportingIndex: service.capabilities.contains(structureMariaDBSupportingIndexMigrationCapability),
            allowsMariaDBOrdinaryMigration: service.capabilities.contains(structureMariaDBOrdinaryMigrationCapability),
            allowsMariaDBMigrationCreate: service.capabilities.contains(structureMariaDBMigrationCreateCapability),
            supportsTypedDuckDBCreate: { [weak service] in
                duckDB && service?.capabilities.contains(DuckDBStructureCreateAdmission.typedCapability) == true &&
                    lease.supportsTypedDuckDBCreate != false
            },
            supportsDuckDBCreateGroup: { [weak service] in
                duckDB && service?.capabilities.contains(DuckDBAtomicCreateMigrationAdmission.groupCapability) == true &&
                    lease.supportsDuckDBCreateGroup != false
            },
            supportsDuckDBCreateAppend: { [weak service] in
                duckDB && service?.capabilities.contains(DuckDBAtomicCreateMigrationAdmission.createAppendCapability) == true &&
                    lease.supportsDuckDBCreateAppend != false
            },
            supportsDuckDBCreateAppendGroup: { [weak service] in
                duckDB && service?.capabilities.contains(DuckDBAtomicCreateMigrationAdmission.createAppendGroupCapability) == true
            },
            supportsDuckDBMigrationAfter: { [weak service] in
                duckDB && service?.capabilities.contains(DuckDBAtomicCreateMigrationAdmission.afterCapability) == true
            },
            supportsDuckDBMigrationColumns: { [weak service] in
                duckDB && service?.capabilities.contains(DuckDBAtomicCreateMigrationAdmission.columnsCapability) == true
            },
            changed: { [weak self] report in self?.recordMigrationOutcome(profile.id, report: report) })
    }
    func closeMigration() async {
        guard let model = migrationComposer, !model.isBusy, model.beginClosing() else { return }
        guard await model.close() else { model.cancelClosing(); return }
        if migrationComposer === model { migrationComposer = nil }
    }
}
