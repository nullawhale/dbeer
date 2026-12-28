import Foundation

// An in-memory proposal survives an explicit disconnect. It contains no SQL,
// credentials, native session, baseline, authorization or executable plan.
struct DuckDBTuningProposal: Equatable, Sendable {
    let target: StructureTarget
    let column: String
    let contentDigest: String

    init?(inspection: TuningInspection, validation: TuningValidation, estimateQueryId: String) {
        guard inspection.engine == "duckdb", inspection.valid, validation.valid,
              let advice = inspection.duckDBART, let result = validation.duckDBTrial,
              result.trial.estimateQueryId == estimateQueryId, result.trial.column == advice.column,
              result.trial.estimatedRows == advice.estimatedRows,
              let digest = result.draftDigest, DuckDBARTIndexAdmission.target(inspection.target) else { return nil }
        target = inspection.target
        column = advice.column
        contentDigest = digest
    }

    func draft(for baseline: StructureBaseline) -> StructureDraft? {
        guard baseline.valid, baseline.target == target, baseline.duckDBARTContentDigest == contentDigest,
              DuckDBStructureScope.artIndex.admitsLoad(baseline),
              baseline.columns.contains(where: { $0.name.utf8.elementsEqual(column.utf8) }),
              baseline.keys?.allSatisfy({ !$0.columns.contains(column) }) == true,
              baseline.indexes?.allSatisfy({ $0.definition == nil && !$0.columns.contains(column) }) == true else { return nil }
        let name = String(("idx_" + target.table + "_" + column).prefix(60))
        for suffix in 0...16 {
            let candidate = suffix == 0 ? name : name + "_\(suffix)"
            let draft = DuckDBARTIndexAdmission.typedDraft(name: candidate, columns: [column])
            if DuckDBARTIndexAdmission.validTypedDraft(draft, for: baseline) { return draft }
        }
        return nil
    }
}

extension ApplicationWorkspace {
    func canReviewDuckDBTuningProposal(_ node: CatalogNode) -> Bool {
        guard let proposal = duckDBTuningProposal, canCreateDuckDBARTIndex(node),
              let service = services[node.profileID], service.activeConnectionId == node.profileID,
              service.transactionStatus == .idle, service.sessionId != nil,
              proposal.target.schema == node.schema, proposal.target.table.utf8.elementsEqual(node.name.utf8),
              node.object.isEmpty || node.object == node.name else { return false }
        return true
    }

    func reviewDuckDBTuningProposal(_ node: CatalogNode) async {
        guard canReviewDuckDBTuningProposal(node), let proposal = duckDBTuningProposal,
              let service = services[node.profileID], let selected = service.sessionId else { return }
        let current: @MainActor () -> Bool = { [weak self, weak service] in
            guard let self, let service else { return false }
            return self.services[node.profileID] === service && service.sessionId == selected &&
                service.activeConnectionId == node.profileID && service.connectionState == .connected && service.engine == .duckdb &&
                service.transactionStatus == .idle && service.duckdb?.reviewedWrites == true &&
                !service.policy.readOnly && service.capabilities.contains(DuckDBARTIndexAdmission.capability)
        }
        await openTableStructure(node, create: false, duckDBEdit: .artIndex, bindingIsCurrent: current)
        guard current(), proposal == duckDBTuningProposal, let editor = structureEditor,
              editor.profile.id == node.profileID, editor.isDuckDBARTIndex,
              editor.schema == node.schema, editor.table == node.name else { return }
        if editor.adoptDuckDBTuningProposal(proposal) { duckDBTuningProposal = nil }
    }
}
