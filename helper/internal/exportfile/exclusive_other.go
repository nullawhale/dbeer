//go:build !darwin

package exportfile

import (
	"os"

	"dbeer/helper/internal/protocol"
)

type exclusiveExport struct{}

func newExclusiveExport(protocol.ExportRequest) (*exclusiveExport, *os.File, error) {
	return nil, nil, ErrIO
}

func (*exclusiveExport) publish(os.FileInfo) error { return ErrIO }
func (*exclusiveExport) close()                    {}
