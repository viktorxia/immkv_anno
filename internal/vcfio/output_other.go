//go:build !linux

package vcfio

import (
	"context"
	"errors"
	"io"
	"os"
)

const supportsFIFO = false

// openDirect 打开字符设备，并核对它仍是预检时看到的设备。
func (t Target) openDirect(_ context.Context) (*os.File, io.Writer, error) {
	f, err := os.OpenFile(t.Path, os.O_WRONLY, 0)
	if err != nil {
		return nil, nil, err
	}
	if err := t.checkDirect(f); err != nil {
		return nil, nil, errors.Join(err, f.Close())
	}
	return f, f, nil
}
