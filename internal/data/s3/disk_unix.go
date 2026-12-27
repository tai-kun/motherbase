//go:build unix

package s3

import (
	"errors"
	"math"
	"syscall"
)

func freeDiskBytes(path string) (int64, error) {
	var stat syscall.Statfs_t
	if err := syscall.Statfs(path, &stat); err != nil {
		return 0, err
	}
	if stat.Bsize <= 0 {
		return 0, errors.New("s3: invalid filesystem block size")
	}
	blocks := uint64(stat.Bavail)   //nolint:gosec // Bavail is non-negative on supported filesystems.
	blockSize := uint64(stat.Bsize) //nolint:gosec // Bsize is positive after the check above.
	if blocks > uint64(math.MaxInt64)/blockSize {
		return math.MaxInt64, nil
	}
	return int64(blocks * blockSize), nil //nolint:gosec // Product is bounded by math.MaxInt64 above.
}
