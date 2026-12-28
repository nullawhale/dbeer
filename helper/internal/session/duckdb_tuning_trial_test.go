package session

import (
	"testing"

	"dbeer/helper/internal/tableedit"
)

func TestDuckDBTuningProposalWireDigestIsOptIn(t *testing.T) {
	content := tableedit.Fingerprint("contents")
	b := tableedit.Baseline{Engine: "duckdb", NativeTargetID: tableedit.Fingerprint("native"), DuckDBARTIndexCreate: true, DuckDBARTContentDigest: content}
	target := tableedit.Target{Schema: "main", Table: "sample"}
	retained := tableedit.Reply{Baseline: &b}
	for _, asked := range []bool{false, true, false} {
		reply := structureWireReply(retained, tableedit.Request{Target: &target, ObserveDuckDBARTContent: asked})
		if reply.Baseline == nil || (reply.Baseline.DuckDBARTContentDigest == content) != asked ||
			reply.Baseline.DuckDBARTIndexTableIdentity != b.NativeTargetID || b.DuckDBARTContentDigest != content {
			t.Fatal("ART content request changed retained facts or leaked to an ordinary load")
		}
	}
}
