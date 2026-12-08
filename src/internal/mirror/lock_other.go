//go:build !linux && !darwin && !freebsd

package mirror

import (
	"errors"
	"os"
)

func lockFile(_ *os.File) error {
	return errors.New("directory synchronization currently requires Linux, macOS or FreeBSD with local filesystem locking and atomic file replacement")
}
