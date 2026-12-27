package s3

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sync"
)

type spooledBody struct {
	dir         string
	path        string
	size        int64
	hash        string
	release     func()
	releaseOnce sync.Once
}

func (b *spooledBody) releaseReservation() {
	if b == nil {
		return
	}
	b.releaseOnce.Do(func() {
		if b.release != nil {
			b.release()
		}
	})
}

func (b *spooledBody) discard() {
	if b == nil {
		return
	}
	if b.path != "" {
		_ = os.Remove(b.path)
		b.path = ""
	}
	b.releaseReservation()
}

func (b *spooledBody) attach(r *http.Request) (func(), *s3HTTPError) {
	path := filepath.Clean(b.path)
	base := filepath.Base(path)
	if base == "." || base == ".." || base == "" || filepath.Dir(path) != filepath.Clean(b.dir) {
		b.discard()
		return nil, newS3HTTPError(http.StatusInternalServerError, "InternalError", "We encountered an internal error. Please try again.")
	}
	root, err := os.OpenRoot(filepath.Clean(b.dir))
	if err != nil {
		b.discard()
		return nil, newS3HTTPError(http.StatusInternalServerError, "InternalError", "We encountered an internal error. Please try again.")
	}
	file, openErr := root.Open(base)
	_ = root.Close()
	if openErr != nil {
		b.discard()
		return nil, newS3HTTPError(http.StatusInternalServerError, "InternalError", "We encountered an internal error. Please try again.")
	}
	b.path = ""
	r.Body = file
	r.ContentLength = b.size
	release := b.releaseReservation
	return func() {
		_ = file.Close()
		_ = os.Remove(path)
		release()
	}, nil
}

func entityTooLarge() *s3HTTPError {
	return newS3HTTPError(http.StatusRequestEntityTooLarge, "EntityTooLarge", "Your proposed upload exceeds the maximum allowed object size.")
}

func contentSHA256Mismatch() *s3HTTPError {
	return newS3HTTPError(http.StatusBadRequest, "XAmzContentSHA256Mismatch", "The provided x-amz-content-sha256 header does not match the computed checksum.")
}

func (s *Service) reserveSpool(n int64) bool {
	if n <= 0 {
		return true
	}
	s.spoolMu.Lock()
	defer s.spoolMu.Unlock()
	if s.spoolBytes+n > s.maxSpoolBytes {
		return false
	}
	s.spoolBytes += n
	return true
}

func (s *Service) releaseSpool(n int64) {
	if n <= 0 {
		return
	}
	s.spoolMu.Lock()
	s.spoolBytes -= n
	if s.spoolBytes < 0 {
		s.spoolBytes = 0
	}
	s.spoolMu.Unlock()
}

func (s *Service) checkDiskSpace(needed int64) error {
	if s.freeSpace == nil {
		return nil
	}
	free, err := s.freeSpace(s.objectDir)
	if err != nil {
		return fmt.Errorf("%w: %w", errInsufficientStorage, err)
	}
	if free < s.minFreeDiskBytes || free-s.minFreeDiskBytes < needed {
		return errInsufficientStorage
	}
	return nil
}

func (s *Service) copyLimitedBody(dst io.Writer, src io.Reader, maxBytes int64, onChunk func(int64) error) (int64, error) {
	buf := make([]byte, 64<<10)
	var total int64
	for {
		readBuf := buf
		remaining := maxBytes - total + 1
		if remaining < 1 {
			remaining = 1
		}
		if int64(len(readBuf)) > remaining {
			readBuf = readBuf[:remaining]
		}
		n, readErr := src.Read(readBuf)
		if n > 0 {
			chunk := int64(n)
			if total+chunk > maxBytes {
				return total + chunk, errObjectTooLarge
			}
			if err := s.checkDiskSpace(chunk); err != nil {
				return total + chunk, err
			}
			if onChunk != nil {
				if err := onChunk(chunk); err != nil {
					return total + chunk, err
				}
			}
			if _, err := dst.Write(buf[:n]); err != nil {
				return total + chunk, fmt.Errorf("%w: %w", errWriteBody, err)
			}
			total += chunk
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				return total, nil
			}
			return total, fmt.Errorf("%w: %w", errReadBody, readErr)
		}
	}
}

func mapSpoolError(err error) *s3HTTPError {
	switch {
	case errors.Is(err, errObjectTooLarge):
		return entityTooLarge()
	case errors.Is(err, errInsufficientStorage), errors.Is(err, errSpoolCapacity):
		return newS3HTTPError(http.StatusInsufficientStorage, "InsufficientStorage", "Temporary upload capacity is unavailable.")
	case errors.Is(err, errReadBody):
		return newS3HTTPError(http.StatusBadRequest, "InvalidRequest", "failed to read request body")
	default:
		return newS3HTTPError(http.StatusInternalServerError, "InternalError", "We encountered an internal error. Please try again.")
	}
}

func (s *Service) spoolBody(r *http.Request) (*spooledBody, *s3HTTPError) {
	if r.ContentLength > s.maxObjectBytes {
		return nil, entityTooLarge()
	}
	if err := s.checkDiskSpace(0); err != nil {
		return nil, mapSpoolError(err)
	}
	if err := os.MkdirAll(s.objectDir, 0o750); err != nil {
		return nil, newS3HTTPError(http.StatusInternalServerError, "InternalError", "We encountered an internal error. Please try again.")
	}
	tmp, err := os.CreateTemp(s.objectDir, ".upload-*")
	if err != nil {
		return nil, newS3HTTPError(http.StatusInternalServerError, "InternalError", "We encountered an internal error. Please try again.")
	}
	path := tmp.Name()
	var reserved int64
	release := func() { s.releaseSpool(reserved) }
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(path)
		release()
	}
	hasher := sha256.New()
	var src io.Reader = http.NoBody
	if r.Body != nil {
		src = r.Body
	}
	written, copyErr := s.copyLimitedBody(io.MultiWriter(tmp, hasher), src, s.maxObjectBytes, func(n int64) error {
		if !s.reserveSpool(n) {
			return errSpoolCapacity
		}
		reserved += n
		return nil
	})
	if copyErr != nil {
		cleanup()
		return nil, mapSpoolError(copyErr)
	}
	if err := tmp.Chmod(0o640); err != nil {
		cleanup()
		return nil, newS3HTTPError(http.StatusInternalServerError, "InternalError", "We encountered an internal error. Please try again.")
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(path)
		release()
		return nil, newS3HTTPError(http.StatusInternalServerError, "InternalError", "We encountered an internal error. Please try again.")
	}
	return &spooledBody{
		dir:     s.objectDir,
		path:    path,
		size:    written,
		hash:    hex.EncodeToString(hasher.Sum(nil)),
		release: release,
	}, nil
}

func (s *Service) hashRequestBody(r *http.Request) (string, *s3HTTPError) {
	if r.ContentLength > s.maxObjectBytes {
		return "", entityTooLarge()
	}
	hasher := sha256.New()
	var src io.Reader = http.NoBody
	if r.Body != nil {
		src = r.Body
	}
	written, err := io.Copy(hasher, io.LimitReader(src, s.maxObjectBytes+1))
	if err != nil {
		return "", newS3HTTPError(http.StatusBadRequest, "InvalidRequest", "failed to read request body")
	}
	if written > s.maxObjectBytes {
		return "", entityTooLarge()
	}
	return hex.EncodeToString(hasher.Sum(nil)), nil
}
