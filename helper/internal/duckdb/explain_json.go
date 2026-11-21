package duckdb

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"

	"dbeer/helper/internal/jsoncheck"
	"dbeer/helper/internal/protocol"
)

type nativeExplainNode struct {
	Name     string                     `json:"name"`
	Type     string                     `json:"type"`
	Details  map[string]json.RawMessage `json:"extra_info"`
	Children []nativeExplainNode        `json:"children"`
	Rows     json.RawMessage            `json:"intermediate_rows"`
	Scanned  json.RawMessage            `json:"rows_scanned"`
	Timing   json.RawMessage            `json:"timing"`
}

var errDuckDBExplainJSON = errors.New("DuckDB returned an unsupported native Explain JSON shape.")

// normalizeExplainJSON is pinned to the DuckDB 2.0.0 physical and analyzed
// envelopes. The shared caller retains the original JSON if normalization fails.
func normalizeExplainJSON(ctx context.Context, raw, mode string) ([]protocol.ExplainNode, []string, map[string]protocol.ExplainMetric, error) {
	fail := func() ([]protocol.ExplainNode, []string, map[string]protocol.ExplainMetric, error) {
		return nil, nil, nil, errDuckDBExplainJSON
	}
	if len(raw) > protocol.MaxExplainRawBytes {
		return fail()
	}
	data := []byte(raw)
	if !jsoncheck.UnicodeValid(data) || !jsoncheck.UniqueObjectKeys(data) {
		return fail()
	}
	var tree []nativeExplainNode
	metrics := map[string]protocol.ExplainMetric{}
	switch mode {
	case "plan":
		if json.Unmarshal(data, &tree) != nil {
			return fail()
		}
	case "analyze":
		var analyzed struct {
			Operators []nativeExplainNode `json:"operator"`
			Query     struct {
				Elapsed json.RawMessage `json:"total_time"`
				Work    json.RawMessage `json:"cpu_time"`
				Scanned json.RawMessage `json:"total_rows_scanned"`
			} `json:"query"`
			IO struct {
				Read json.RawMessage `json:"total_bytes_read"`
			} `json:"io"`
		}
		if json.Unmarshal(data, &analyzed) != nil ||
			!setDuckDBExplainMetric(metrics, "queryElapsedTime", "ms", analyzed.Query.Elapsed) ||
			!setDuckDBExplainMetric(metrics, "queryOperatorTime", "ms", analyzed.Query.Work) ||
			!setDuckDBExplainMetric(metrics, "rowsScanned", "rows", analyzed.Query.Scanned) ||
			!setDuckDBExplainMetric(metrics, "bytesRead", "bytes", analyzed.IO.Read) {
			return fail()
		}
		tree = analyzed.Operators
	default:
		return fail()
	}
	if len(tree) == 0 {
		return fail()
	}
	nodes := []protocol.ExplainNode{}
	var visit func(nativeExplainNode, int) (string, bool)
	visit = func(native nativeExplainNode, depth int) (string, bool) {
		if ctx.Err() != nil || depth > protocol.MaxExplainDepth || len(nodes) == protocol.MaxExplainNodes || len(native.Details) > 128 {
			return "", false
		}
		node := protocol.ExplainNode{ID: strconv.Itoa(len(nodes) + 1), Operation: native.Name, Execution: "estimated",
			Details: map[string]string{}, Metrics: map[string]protocol.ExplainMetric{}, Children: []string{}}
		if mode == "plan" {
			if native.Type != "" || native.Children == nil || native.Details == nil ||
				len(native.Timing)+len(native.Rows)+len(native.Scanned) != 0 {
				return "", false
			}
		} else {
			if native.Name != "" ||
				!setDuckDBExplainMetric(node.Metrics, "operatorRows", "rows", native.Rows) ||
				!setDuckDBExplainMetric(node.Metrics, "rowsScanned", "rows", native.Scanned) ||
				!setDuckDBExplainMetric(node.Metrics, "operatorTime", "ms", native.Timing) {
				return "", false
			}
			node.Operation, node.Execution = native.Type, "unknown"
			timing := node.Metrics["operatorTime"].Value
			positiveTime := false
			if timing != nil {
				significand, _, _ := strings.Cut(*timing, "e")
				positiveTime = strings.ContainsAny(significand, "123456789")
			}
			if positiveTime || len(native.Rows) != 0 && string(native.Rows) != "0" {
				node.Execution = "executed"
			}
		}
		if node.Operation == "" || len(node.Operation) > 65536 {
			return "", false
		}
		for key, rawDetail := range native.Details {
			var detail string
			if len(rawDetail) > 0 && rawDetail[0] == '"' {
				if json.Unmarshal(rawDetail, &detail) != nil {
					return "", false
				}
			} else {
				var compact bytes.Buffer
				if json.Compact(&compact, rawDetail) != nil {
					return "", false
				}
				detail = compact.String()
			}
			if len(key) > 1024 || len(detail) > 65536 {
				return "", false
			}
			if key == "Estimated Cardinality" && setDuckDBExplainMetric(node.Metrics, "estimatedCardinality", "rows", json.RawMessage(detail)) {
				continue
			}
			node.Details[key] = detail
		}
		index := len(nodes)
		nodes = append(nodes, node)
		for _, child := range native.Children {
			id, ok := visit(child, depth+1)
			if !ok {
				return "", false
			}
			nodes[index].Children = append(nodes[index].Children, id)
		}
		return node.ID, true
	}
	roots := make([]string, 0, len(tree))
	for _, root := range tree {
		id, ok := visit(root, 1)
		if !ok {
			return fail()
		}
		roots = append(roots, id)
	}
	return nodes, roots, metrics, nil
}

func setDuckDBExplainMetric(metrics map[string]protocol.ExplainMetric, key, unit string, native json.RawMessage) bool {
	if len(native) == 0 {
		return true
	}
	value := string(native)
	if unit == "ms" {
		if !protocol.ValidExplainDecimal(value) {
			return false
		}
		// Scale the emitted decimal seconds exactly, without parsing a float.
		exponent := 3
		if index := strings.IndexAny(value, "eE"); index >= 0 {
			original, err := strconv.Atoi(value[index+1:])
			if err != nil || original < -324 || original > 308 {
				return false
			}
			exponent += original
			value = value[:index]
		}
		value += "e" + strconv.Itoa(exponent)
	} else {
		count, err := strconv.ParseUint(value, 10, 64)
		if err != nil || strconv.FormatUint(count, 10) != value {
			return false
		}
	}
	metric := protocol.ExplainMetric{Value: &value, Unit: unit, Basis: "total"}
	if !metric.Valid() {
		return false
	}
	metrics[key] = metric
	return true
}
