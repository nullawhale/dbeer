package datatransfer

import (
	"context"
	"regexp"
	"strings"
	"time"

	"dbeer/helper/internal/duckscalar"
	"dbeer/helper/internal/protocol"
)

// Each adapter sees only its own endpoint. Carry the negotiated transfer
// dialect across the describe, capture and append calls on the job context.
type duckDBScalarsKey struct{}

func withDuckDBScalars(ctx context.Context) context.Context {
	return context.WithValue(ctx, duckDBScalarsKey{}, true)
}

func DuckDBScalars(ctx context.Context) bool {
	return ctx.Value(duckDBScalarsKey{}) == true
}

var duckDBInstant = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]{1,6})?(Z|[+-]([01][0-9]|2[0-3]):[0-5][0-9])$`)

func duckDBScalarText(t, value string) (string, bool) {
	switch t {
	case "FLOAT":
		return value, protocol.NativeScalar("float32", value).Valid()
	case "DOUBLE":
		return value, protocol.NativeScalar("float64", value).Valid()
	case "TIMESTAMP WITH TIME ZONE":
		if !duckDBInstant.MatchString(value) || strings.HasSuffix(value, "-00:00") {
			return "", false
		}
		instant, err := time.Parse(time.RFC3339Nano, value)
		utc := instant.UTC()
		return utc.Format(time.RFC3339Nano), err == nil && instant.Year() > 0 && utc.Year() > 0 && utc.Year() <= 9999
	case "TIMESTAMP":
		value = strings.Replace(value, "T", " ", 1)
	}
	return duckscalar.Canonical(t, value)
}
