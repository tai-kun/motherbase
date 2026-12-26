//go:build !unix

package s3

import "errors"

func freeDiskBytes(string) (int64, error) {
	return 0, errors.New("s3: free disk space checks are unsupported on this platform")
}
