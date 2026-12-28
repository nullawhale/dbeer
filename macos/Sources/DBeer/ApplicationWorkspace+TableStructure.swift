import Foundation

@MainActor
private final class TableStructureSessionLease {
    var client: BackendClient?
    var supportsTypedDuckDBCreate = false
    var supportsMariaDBDropTable = false
    var supportsMariaDBAutoIncrementRemoval = false
    var supportsMariaDBAutoIncrementEnable = false
    var mariaDBExplicitCreateSupported = false
    var mariaDBTimestampHistorySupported = false
    var mariaDBTimestampHistoryAppendSupported = false
    var mariaDBStoredAppendSupported = false
    var supportsMariaDBNumericReorder = false
    var supportsMariaDBNumericRebuild = false
    var supportsMariaDBMixedRebuild = false
    var supportsMariaDBMixedReorder = false
    var supportsMariaDBVirtualExpression = false
    var supportsMariaDBCollation = false
    var supportsMariaDBNativeStorageAppend = false
    var supportsMariaDBIntegerNarrowing = false
    var supportsMariaDBCharset = false
    var supportsMariaDBVarcharWiden = false
    var supportsMariaDBDecimalNarrowing = false
    var supportsMariaDBVarcharNarrowing = false
}

extension ApplicationWorkspace {
    func canEditTableStructure(_ node: CatalogNode) -> Bool {
        guard tableImporter == nil, migrationComposer == nil, physicalStructure == nil, canStartTableStructure(node.profileID), let service = services[node.profileID], service.connectionState == .connected,
              [.postgresql, .mysql, .mariadb, .sqlite].contains(service.engine),
              service.permitsOperation("structure.preview", legacyAllowed: service.capabilities.contains("tableStructureEditorV1")) else { return false }
        return node.kind == .schema || node.kind == .group && node.objectKind == "table" || node.kind == .object && node.objectKind == "table"
    }
    func canCreateTableStructure(_ node: CatalogNode) -> Bool {
        guard node.kind == .schema || node.kind == .group && node.objectKind == "table" else { return false }
        guard let service = services[node.profileID], service.engine == .duckdb else { return canEditTableStructure(node) }
        return canStartDuckDBStructure(node, scope: .table)
    }

    func canCreateDuckDBARTIndex(_ node: CatalogNode) -> Bool {
        node.kind == .object && node.objectKind == "table" && DuckDBARTIndexAdmission.identifier(node.name) &&
            canStartDuckDBStructure(node, scope: .artIndex)
    }

    func canRemoveDuckDBARTIndex(_ node: CatalogNode) -> Bool {
        node.kind == .object && node.objectKind == "table" && DuckDBARTIndexAdmission.identifier(node.name) &&
            canStartDuckDBStructure(node, scope: .artIndexDrop)
    }

    func canWidenDuckDBPayload(_ node: CatalogNode) -> Bool {
        node.kind == .object && node.objectKind == "table" && DuckDBARTIndexAdmission.identifier(node.name) &&
            canStartDuckDBStructure(node, scope: .payloadWiden)
    }

    func canAppendDuckDBColumn(_ node: CatalogNode) -> Bool {
        node.kind == .object && node.objectKind == "table" && StructureTarget.identifier(node.name) &&
            canStartDuckDBStructure(node, scope: .columnAppend)
    }

    func canRenameDuckDBColumn(_ node: CatalogNode) -> Bool {
        node.kind == .object && node.objectKind == "table" && StructureTarget.identifier(node.name) &&
            canStartDuckDBStructure(node, scope: .columnRename)
    }

    func canChangeDuckDBTable(_ node: CatalogNode) -> Bool {
        node.kind == .object && node.objectKind == "table" && StructureTarget.identifier(node.name) &&
            canStartDuckDBStructure(node, scope: .tableActions)
    }

    func canCreateDuckDBSequenceTable(_ node: CatalogNode) -> Bool {
        canCreateTableStructure(node) && canStartDuckDBStructure(node, scope: .sequenceCreate)
    }

    func canCreateDuckDBEnumTable(_ node: CatalogNode) -> Bool {
        canCreateTableStructure(node) && canStartDuckDBStructure(node, scope: .enumCreate)
    }

    func comparedDuckDBTable(for node: CatalogNode) -> DuckDBComparedTable? {
        guard schemaComparison == nil, let pendingDuckDBTable, node.schema == "main", canCreateTableStructure(node),
              let profile = library.savedConnections.first(where: { $0.id == node.profileID }),
              pendingDuckDBTable.matchesManagedTarget(profile) else { return nil }
        return pendingDuckDBTable
    }

    func reviewComparedDuckDBTable(_ node: CatalogNode, expectedID: UUID) async {
        guard let compared = comparedDuckDBTable(for: node), compared.id == expectedID else { return }
        await openTableStructure(node, create: true)
        guard let editor = structureEditor, editor.profile.id == node.profileID, pendingDuckDBTable?.id == expectedID else { return }
        pendingDuckDBTable = nil
        let profiles = [compared.source, compared.target.id == node.profileID ? nil : compared.target].compactMap { $0 }
        await editor.loadComparedTable(compared, profilesCurrent: { [weak self] in
            self?.schemaComparisonBindingsAreCurrent(profiles) == true
        })
    }

    func canReconstructDuckDBTable(_ node: CatalogNode) -> Bool {
        node.kind == .object && node.objectKind == "table" && StructureTarget.identifier(node.name) &&
            canStartDuckDBStructure(node, scope: .reconstruction)
    }

    private func canStartDuckDBStructure(_ node: CatalogNode, scope: DuckDBStructureScope) -> Bool {
        guard let service = services[node.profileID], service.engine == .duckdb else { return false }
        return canManageWorkspace && structureEditor == nil && tableImporter == nil && migrationComposer == nil &&
            physicalStructure == nil && canStartTableStructure(node.profileID) && service.connectionState == .connected &&
            service.duckdb?.reviewedWrites == true && !service.policy.readOnly && node.schema == "main" &&
            service.capabilities.contains(scope.capability)
    }

    func openTableStructure(_ node: CatalogNode, create: Bool, duckDBEdit: DuckDBStructureScope? = nil, bindingIsCurrent: @escaping () -> Bool = { true },
                            initialDraft: StructureDraft? = nil, changed: @escaping (TableStructureExecutionReview) -> Void = { _ in }) async {
        let admitted: Bool
        switch duckDBEdit {
        case .artIndex: admitted = !create && canCreateDuckDBARTIndex(node)
        case .artIndexDrop: admitted = !create && canRemoveDuckDBARTIndex(node)
        case .payloadWiden: admitted = !create && canWidenDuckDBPayload(node)
        case .columnAppend: admitted = !create && canAppendDuckDBColumn(node)
        case .columnRename: admitted = !create && canRenameDuckDBColumn(node)
        case .tableActions: admitted = !create && canChangeDuckDBTable(node)
        case .sequenceCreate: admitted = create && canCreateDuckDBSequenceTable(node)
        case .enumCreate: admitted = create && canCreateDuckDBEnumTable(node)
        case .reconstruction: admitted = !create && canReconstructDuckDBTable(node)
        case .table: admitted = false
        case nil: admitted = create ? canCreateTableStructure(node) : canEditTableStructure(node)
        }
        guard structureEditor == nil, admitted, duckDBEdit == nil || duckDBEdit == .reconstruction || initialDraft == nil,
              let profile = library.savedConnections.first(where: { $0.id == node.profileID }),
              let service = services[profile.id], let originSession = service.sessionId else { return }
        let duckDBScope: DuckDBStructureScope? = profile.engine == .duckdb ? (duckDBEdit ?? .table) : nil
        let encoder = JSONEncoder()
        encoder.outputFormatting = .sortedKeys
        var profileIdentity = profile; profileIdentity.name = ""
        let profileBytes = try? encoder.encode(profileIdentity)
        let sshSnapshot = service.ssh
        let current: @MainActor () -> Bool = { [weak self, weak service] in
            guard bindingIsCurrent(), let self, let service, self.services[profile.id] === service, service.connectionState == .connected,
                  profile.engine != .duckdb || self.canManageWorkspace,
                  service.sessionId == originSession,
                  let saved = self.library.savedConnections.first(where: { $0.id == profile.id }) else { return false }
            var savedIdentity = saved; savedIdentity.name = ""
            guard (try? encoder.encode(savedIdentity)) == profileBytes else { return false }
            let live = ConnectionSettings(host: service.host, port: Int(service.port) ?? -1,
                database: service.database, user: service.user, password: "", sslMode: service.sslMode,
                sslRootCert: service.sslRootCert.isEmpty ? nil : service.sslRootCert,
                engine: service.engine, policy: service.policy, contactPoints: service.contactPoints,
                localDatacenter: service.localDatacenter, consistency: service.consistency,
                ssh: service.ssh, passwordCommand: service.passwordCommand, mongodb: service.mongodb, sqlite: service.sqlite, duckdb: service.duckdb)
            return (try? encoder.encode(SavedConnection(id: profile.id, name: "", settings: live))) == profileBytes
        }
        guard current() else { return }
        let lease = TableStructureSessionLease()
        let targetName = create ? "" : node.name
        let model = TableStructureEditorModel(profile: profile, schema: node.schema, table: targetName, create: create, duckDBScope: duckDBScope,
            supportsTypedDuckDBCreate: { [weak service] in
                lease.supportsTypedDuckDBCreate && service?.capabilities.contains(DuckDBStructureCreateAdmission.typedCapability) == true
            },
            supportsDuckDBColumnDefinitions: { [weak service] in
                service?.capabilities.contains(DuckDBColumnDefinition.capability) == true
            }, supportsDuckDBRebuildMetadata: { [weak service] in
                service?.capabilities.contains(DuckDBReconstructionAdmission.metadataCapability) == true
            }, supportsDuckDBRebuildChecks: { [weak service] in
                service?.capabilities.contains(DuckDBReconstructionAdmission.checksCapability) == true
            },
            supportsDuckDBARTExpressions: { [weak service] in
                service?.capabilities.contains(DuckDBARTIndexAdmission.expressionCapability) == true
            },
            historyReviews: structureOutcomeReports.filter { $0.profileID == profile.id && $0.matchesTable(schema: node.schema, table: targetName) }.map(\.review),
            connect: { [weak self] in
                guard let self, current(), let password = await self.library.passwordForConnection(profile.id), current() else {
                    throw ExecutionPolicyError(message: "The profile changed or its credentials are unavailable.")
                }
                let client = try await self.ensureHelper()
                guard current() else { throw ExecutionPolicyError(message: "The profile changed.") }
                var settings = profile.settings(password: password)
                guard sshSnapshot?.configuration == profile.ssh else { throw ExecutionPolicyError(message: "The SSH configuration changed. Reconnect the profile.") }
                settings.ssh = sshSnapshot
                settings.sessionPurpose = duckDBScope?.rawValue ?? "structure"
                try await SSHConnectionReview.prepare(settings, client: client)
                guard current() else { throw ExecutionPolicyError(message: "The connection changed during SSH preparation.") }
                let response = try await client.request(.connect(settings))
                guard let session = response.sessionId else { throw BackendTransportError(.invalidMessage) }
                guard current(), response.operationSupport?.permits("structure.preview", legacyAllowed: response.capabilities?.contains("tableStructureEditorV1") == true) ?? (response.capabilities?.contains("tableStructureEditorV1") == true) else {
                    _ = try? await client.request(.disconnect(sessionId: session))
                    throw ExecutionPolicyError(message: "The connection changed or the helper does not support structure editing.")
                }
                if let duckDBScope {
                    guard response.capabilities?.contains(duckDBScope.capability) == true else {
                        _ = try? await client.request(.disconnect(sessionId: session))
                        throw ExecutionPolicyError(message: "The helper cannot open the selected reviewed DuckDB structure operation.")
                    }
                    lease.supportsTypedDuckDBCreate = duckDBScope == .sequenceCreate || duckDBScope == .enumCreate || duckDBScope == .table &&
                        response.capabilities?.contains(DuckDBStructureCreateAdmission.typedCapability) == true
                    lease.client = client
                    return session
                }
                let supportsExplicitCreate = await client.supportsMariaDBExplicitCreate(sessionId: session)
                let supportsHistoryAppend = await client.supportsMariaDBTimestampHistoryAppend(sessionId: session)
                let supportsTimestampHistory = await client.supportsMariaDBTimestampHistory(sessionId: session)
                let supportsStoredAppend = await client.supportsMariaDBStoredAppend(sessionId: session)
                let supportsReorder = await client.supportsMariaDBNumericReorder(sessionId: session)
                let supportsRebuild = await client.supportsMariaDBNumericRebuild(sessionId: session)
                let supportsMixedRebuild = await client.supportsMariaDBMixedRebuild(sessionId: session)
                let supportsMixedReorder = await client.supportsMariaDBMixedReorder(sessionId: session)
                let supportsDropTable = await client.supportsMariaDBDropTable(sessionId: session)
                let supportsVirtual = await client.supportsMariaDBVirtualExpression(sessionId: session)
                let supportsAutoIncrementRemoval = await client.supportsMariaDBAutoIncrementRemoval(sessionId: session)
                let supportsAutoIncrementEnable = await client.supportsMariaDBAutoIncrementEnable(sessionId: session)
                let supportsCollation = await client.supportsMariaDBCollation(sessionId: session)
                let supportsStorageAppend = await client.supportsMariaDBNativeStorageAppend(sessionId: session)
                let supportsIntegerNarrowing = await client.supportsMariaDBIntegerNarrowing(sessionId: session)
                let supportsCharset = await client.supportsMariaDBCharset(sessionId: session)
                let supportsDecimalNarrowing = await client.supportsMariaDBDecimalNarrowing(sessionId: session)
                let supportsVarcharNarrowing = await client.supportsMariaDBVarcharNarrowing(sessionId: session)
                let supportsVarcharWiden = await client.supportsMariaDBVarcharWiden(sessionId: session)
                guard current() else {
                    _ = try? await client.request(.disconnect(sessionId: session))
                    throw ExecutionPolicyError(message: "The connection changed.")
                }
                lease.mariaDBExplicitCreateSupported = supportsExplicitCreate
                lease.mariaDBTimestampHistorySupported = supportsTimestampHistory
                lease.mariaDBTimestampHistoryAppendSupported = supportsHistoryAppend
                lease.mariaDBStoredAppendSupported = supportsStoredAppend
                lease.client = client
                lease.supportsMariaDBNumericReorder = supportsReorder
                lease.supportsMariaDBNumericRebuild = supportsRebuild
                lease.supportsMariaDBMixedRebuild = supportsMixedRebuild
                lease.supportsMariaDBMixedReorder = supportsMixedReorder
                lease.supportsMariaDBDropTable = supportsDropTable
                lease.supportsMariaDBVirtualExpression = supportsVirtual
                lease.supportsMariaDBAutoIncrementRemoval = supportsAutoIncrementRemoval
                lease.supportsMariaDBAutoIncrementEnable = supportsAutoIncrementEnable
                lease.supportsMariaDBCollation = supportsCollation
                lease.supportsMariaDBNativeStorageAppend = supportsStorageAppend
                lease.supportsMariaDBIntegerNarrowing = supportsIntegerNarrowing
                lease.supportsMariaDBCharset = supportsCharset
                lease.supportsMariaDBVarcharWiden = supportsVarcharWiden
                lease.supportsMariaDBDecimalNarrowing = supportsDecimalNarrowing
                lease.supportsMariaDBVarcharNarrowing = supportsVarcharNarrowing
                return session
            }, send: { [weak self] command in
                guard self != nil, let client = lease.client else { throw BackendTransportError(.notReady) }
                return try await client.request(command)
            }, authorize: { [weak self] apply, plan, session in
                guard let self, current() else { throw ExecutionPolicyError(message: "The connection changed.") }
                guard let client = lease.client else { throw BackendTransportError(.notReady) }
                guard current() else { throw ExecutionPolicyError(message: "The connection changed.") }
                return try await self.authorizeOperations([.init(type: "structure.apply", structure: apply)],
                    sessionID: session, profile: profile, client: client,
                    generatedPreview: plan.sql.joined(separator: "\n") + "\n\n" + plan.risks.joined(separator: "\n"))
            }, bindingIsCurrent: current, authoringSupported: { [weak service] in service?.capabilities.contains("tableStructureAuthoringV2") == true }, indexAuthoringSupported: { [weak service] in service?.capabilities.contains("tableStructureIndexAuthoringV1") == true }, destructiveSupported: { [weak service] in service?.capabilities.contains("tableStructureDestructiveV1") == true }, reconstructionSupported: { [weak service] in service?.capabilities.contains("tableStructureReconstructionV1") == true }, mariaDBGeneratedColumnsSupported: { [weak service] in
                service?.capabilities.contains(structureMariaDBGeneratedColumnsCapability) == true
            }, mariaDBAutoIncrementCreateSupported: { [weak service] in
                service?.capabilities.contains(structureMariaDBAutoIncrementCreateCapability) == true
            }, mariaDBDropColumnSupported: { [weak service] in
                service?.capabilities.contains(structureMariaDBDropColumnCapability) == true
            }, mariaDBDropTableSupported: { [weak service] in
                lease.supportsMariaDBDropTable && service?.capabilities.contains(structureMariaDBDropTableCapability) == true
            }, mariaDBAutoIncrementRemovalSupported: { [weak service] in
                lease.supportsMariaDBAutoIncrementRemoval && service?.capabilities.contains(structureMariaDBAutoIncrementRemovalCapability) == true
            }, mariaDBAutoIncrementEnableSupported: { [weak service] in
                lease.supportsMariaDBAutoIncrementEnable && service?.capabilities.contains(structureMariaDBAutoIncrementEnableCapability) == true
            }, mariaDBSignednessSupported: { [weak service] in
                service?.capabilities.contains(structureMariaDBSignednessCapability) == true
            }, mariaDBRequiredBackfillSupported: { [weak service] in
                service?.capabilities.contains(structureMariaDBRequiredBackfillCapability) == true
            }, mariaDBExplicitCreateSupported: { [weak service] in
                lease.mariaDBExplicitCreateSupported && service?.capabilities.contains(structureMariaDBExplicitCreateEngineCapability) == true
            }, mariaDBNumericReorderSupported: { [weak service] in
                lease.supportsMariaDBNumericReorder && service?.capabilities.contains(structureMariaDBNumericReorderCapability) == true
            }, mariaDBNumericRebuildSupported: { [weak service] in
                lease.supportsMariaDBNumericRebuild && service?.capabilities.contains(structureMariaDBNumericRebuildCapability) == true
            }, mariaDBMixedRebuildSupported: {
                lease.supportsMariaDBMixedRebuild
            }, mariaDBMixedReorderSupported: {
                lease.supportsMariaDBMixedReorder
            }, mariaDBVirtualExpressionSupported: { [weak service] in
                lease.supportsMariaDBVirtualExpression && service?.capabilities.contains(structureMariaDBVirtualExpressionCapability) == true
            }, mariaDBCollationSupported: { [weak service] in
                lease.supportsMariaDBCollation && service?.capabilities.contains(structureMariaDBCollationCapability) == true
            }, mariaDBNativeStorageAppendSupported: {
                lease.supportsMariaDBNativeStorageAppend
            }, mariaDBIntegerNarrowingSupported: {
                lease.supportsMariaDBIntegerNarrowing
            }, mariaDBCharsetSupported: {
                lease.supportsMariaDBCharset
            }, mariaDBVarcharWidenSupported: {
                lease.supportsMariaDBVarcharWiden
            }, mariaDBDecimalNarrowingSupported: {
                lease.supportsMariaDBDecimalNarrowing
            }, mariaDBVarcharNarrowingSupported: {
                lease.supportsMariaDBVarcharNarrowing
            }, mariaDBStoredAppendSupported: {
                lease.mariaDBStoredAppendSupported
            }, mariaDBTimestampHistoryAppendSupported: {
                lease.mariaDBTimestampHistoryAppendSupported
            }, mariaDBTimestampHistorySupported: { [weak service] in
                lease.mariaDBTimestampHistorySupported && service?.capabilities.contains(structureMariaDBTimestampHistoryCapability) == true
            }, confirmPlan: { [weak self] plan, draft in
                guard let self, current() else { return false }
                let consequences = plan.consequences.map { $0.object + ": " + $0.message }
                let review = ["Apply this exact reviewed structure plan?", "Plan: " + plan.id, "Digest: " + plan.digest,
                    "Target: " + plan.target.schema + "." + plan.target.table,
                    plan.sql.joined(separator: "\n\n"), (plan.risks + consequences).joined(separator: "\n"),
                    profile.engine == .duckdb || draft.mariaDBTimestampHistory || draft.mariaDBTimestampHistoryAppend ? "" : "Data validation is a separate observation and cannot guarantee later writes or conversions will succeed."].filter { !$0.isEmpty }.joined(separator: "\n\n")
                return await self.executionDecision(.standalone(profile: profile, preview: review))
            }, authorizeValidation: { [weak self] validation, plan, session in
                guard let self, current(), let client = lease.client else { throw ExecutionPolicyError(message: "The connection changed.") }
                let checks = plan.validationChecks.map { check in
                    check.summary + "\n" + (check.sql ?? check.unavailableReason ?? "No executable validation check") + "\n" + check.risks.joined(separator: "\n")
                }.joined(separator: "\n\n")
                return try await self.authorizeOperations([.init(type: "structure.validate", structure: validation)],
                    sessionID: session, profile: profile, client: client,
                    generatedPreview: "Validate data for plan " + plan.id + "\nDigest: " + plan.digest + "\n\n" + checks +
                        "\n\nThese reads can scan the table and evaluate the disclosed builtin conversion expressions. They do not execute DDL or authorize Apply; unavailable checks are not evaluated.", forceConfirmation: true)
            }, operationsAllowed: { [weak self] in self?.canStartTableStructure(profile.id) == true }, sessionIsKnownClosed: {
                guard let client = lease.client else { return false }
                return await client.hasExited()
            }, changed: { [weak self] review in
                guard let self else { return }
                let removedTable = duckDBScope == .tableActions && review.outcome.droppedTarget &&
                    review.outcome.refreshError == nil && review.plan.droppedTarget
                let observedDuckDB = review.outcome.state == "applied" && current() &&
                    (removedTable || review.outcome.observed.map { duckDBScope?.observes($0, target: review.plan.target, draft: review.draft) == true } == true)
                let refresh = duckDBScope == nil || observedDuckDB
                if refresh {
                    for document in self.documents where document.profileID == profile.id { document.markQueryResultStale() }
                } else if duckDBScope == .reconstruction || duckDBScope == .tableActions, current(),
                          ["applying", "applied", "outcomeUnknown"].contains(review.outcome.state) {
                    let target = review.plan.target
                    for document in self.documents where document.profileID == profile.id {
                        guard let table = document.table, table.kind == "table",
                              StructureTarget.sameIdentifier(table.schema, target.schema),
                              StructureTarget.sameIdentifier(table.name, target.table) ||
                                review.plan.resultTarget.map({ StructureTarget.sameIdentifier(table.name, $0.table) }) == true else { continue }
                        document.markQueryResultStale()
                    }
                }
                self.recordStructureOutcome(profile.id, schema: review.plan.target.schema, table: review.plan.target.table,
                    review: review, refreshMetadata: refresh, preserveSchemaObservation: observedDuckDB)
                if observedDuckDB {
                    Task { @MainActor [weak self] in
                        guard current() else { return }
                        await self?.loadSchemas(profile.id)
                    }
                }
                changed(review)
            })
        structureEditor = model
        if !create {
            await model.load()
            if current(), structureEditor === model, model.baseline != nil, !model.invalidated, let initialDraft {
                model.draft = initialDraft
            }
        }
    }
    func closeTableStructure() async {
        guard let model = structureEditor, !model.isBusy, model.beginClosing() else { return }
        guard await model.close() else { model.cancelClosing(); return }
        if structureEditor === model { structureEditor = nil }
    }
}
