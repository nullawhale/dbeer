package session

import (
	"context"
	"encoding/json"
	"slices"

	"dbeer/helper/internal/adapter"
	"dbeer/helper/internal/protocol"
	"dbeer/helper/internal/tableedit"
)

func (owner *owner) runMigration(ctx context.Context, physical adapter.Session, c protocol.Command) protocol.Response {
	reject := func(category, message string) protocol.Response {
		r := rejectedCommand(c, category, message)
		r.TransactionStatus = physical.TransactionStatus()
		r.Connected = r.TransactionStatus != "unknown"
		return r
	}
	if !owner.structureOnly || c.Structure == nil || !c.Structure.Valid(c.Type) {
		return reject("policy", "Use the original dedicated structure session and a valid migration request.")
	}
	if c.Type != "structure.migration.status" && c.Type != "structure.migration.close" && physical.TransactionStatus() != "idle" {
		return reject("policy", "The original migration session is not idle. Retained status remains available; do not reconnect or replay uncertain writes.")
	}
	request := c.Structure.Migration
	var reply tableedit.MigrationReply
	var err error
	if request.DuckDBInspection != nil {
		inspector, ok := physical.(interface {
			InspectDuckDBStructure(context.Context, tableedit.DuckDBInspection) (*tableedit.DuckDBInspectionResult, error)
		})
		if !ok || !duckDBAllowsCommand(physical, c) {
			return reject("capability", "This owner cannot inspect current DuckDB structures.")
		}
		reply.DuckDBInspection, err = inspector.InspectDuckDBStructure(ctx, *request.DuckDBInspection)
	} else if atomic, ok := physical.(duckDBAtomicCreateMigrationOwner); ok && atomic.DuckDBAtomicCreateMigrationOwner() {
		mixedPreview := duckDBAllowsAtomicCreateAppend(physical) && c.Structure.ValidDuckDBAtomicCreateAppend(c.Type)
		if !mixedPreview && !c.Structure.ValidDuckDBAtomicCreateMigration(c.Type) {
			return reject("capability", "Use the dedicated DuckDB atomic migration workflow.")
		}
		a, ok := physical.(tableedit.DuckDBAtomicCreateMigrationAdapter)
		if !ok {
			return reject("capability", "This owner cannot run the reviewed DuckDB CREATE group.")
		}
		switch c.Type {
		case "structure.migration.preview":
			owner.invalidateGrant()
			owner.structure.Close()
			if mixedPreview {
				reply, err = owner.migration.PreviewDuckDBAtomicCreateAppend(ctx, a, *request.Draft)
			} else {
				reply, err = owner.migration.PreviewDuckDBAtomicCreate(ctx, a, *request.Draft)
			}
		case "structure.migration.apply":
			reply, err = owner.migration.ApplyDuckDBAtomicCreate(ctx, a, *request.Apply)
		case "structure.migration.close":
			owner.invalidateGrant()
			owner.migration.Close()
			reply = owner.migration.Status()
		default:
			reply = owner.migration.Status()
		}
	} else {
		a, ok := physical.(tableedit.MigrationAdapter)
		if !ok {
			return reject("capability", "This adapter does not support guarded migrations.")
		}
		switch c.Type {
		case "structure.migration.preview":
			owner.invalidateGrant()
			owner.structure.Close()
			reply, err = owner.migration.Preview(ctx, a, *request.Draft)
		case "structure.migration.apply":
			reply, err = owner.migration.Apply(ctx, a, *request.Apply)
		case "structure.migration.export":
			reply, err = owner.migration.Export(*request.Apply)
		case "structure.migration.reconcile":
			owner.invalidateGrant()
			reply, err = owner.migration.Reconcile(ctx, a)
		case "structure.migration.status":
			reply = owner.migration.Status()
		case "structure.migration.close":
			owner.invalidateGrant()
			owner.migration.Close()
			reply = owner.migration.Status()
		default:
			return reject("protocol", "Unknown migration request.")
		}
	}
	if err != nil {
		return reject("validation", err.Error())
	}
	if reply.Plan != nil && reply.Plan.DuckDBAtomicCreateAppend {
		plan := *reply.Plan
		plan.Baselines = slices.Clone(plan.Baselines)
		for i := range plan.Baselines {
			baseline := &plan.Baselines[i]
			if baseline.DuckDBColumnAppend {
				projected := structureWireReply(tableedit.Reply{Baseline: baseline}, tableedit.Request{})
				plan.Baselines[i] = *projected.Baseline
			}
		}
		reply.Plan = &plan
	}
	r := protocol.Response{Type: c.Type + ".result", Connected: physical.TransactionStatus() != "unknown", TransactionStatus: physical.TransactionStatus(), Structure: &tableedit.Reply{Migration: &reply}}
	raw, encodeErr := json.Marshal(r)
	if encodeErr != nil || len(raw) > 8<<20 {
		return reject("limit", "Migration metadata exceeds the response limit. Retained status remains authoritative; reconcile explicitly.")
	}
	return r
}
