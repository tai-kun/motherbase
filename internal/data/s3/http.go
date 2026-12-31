package s3

import (
	"encoding/xml"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

type s3ErrorXML struct {
	XMLName xml.Name `xml:"Error"`
	Code    string   `xml:"Code"`
	Message string   `xml:"Message"`
}

type listBucketResultXML struct {
	XMLName               xml.Name        `xml:"ListBucketResult"`
	Xmlns                 string          `xml:"xmlns,attr"`
	Name                  string          `xml:"Name"`
	Prefix                string          `xml:"Prefix"`
	KeyCount              int             `xml:"KeyCount"`
	MaxKeys               int             `xml:"MaxKeys"`
	IsTruncated           bool            `xml:"IsTruncated"`
	ContinuationToken     string          `xml:"ContinuationToken,omitempty"`
	NextContinuationToken string          `xml:"NextContinuationToken,omitempty"`
	StartAfter            string          `xml:"StartAfter,omitempty"`
	Contents              []listObjectXML `xml:"Contents"`
}

type listObjectXML struct {
	Key          string `xml:"Key"`
	LastModified string `xml:"LastModified"`
	ETag         string `xml:"ETag"`
	Size         int64  `xml:"Size"`
}

func writeS3Error(w http.ResponseWriter, r *http.Request, status int, code, message string) {
	w.Header().Set("Content-Type", "application/xml")
	w.WriteHeader(status)
	if r.Method == http.MethodHead {
		return
	}
	body, err := xml.Marshal(s3ErrorXML{Code: code, Message: message})
	if err != nil {
		return
	}
	_, _ = w.Write([]byte(xml.Header))
	_, _ = w.Write(body)
}

func writeS3HTTPError(w http.ResponseWriter, r *http.Request, httpErr *s3HTTPError) {
	writeS3Error(w, r, httpErr.Status, httpErr.Code, httpErr.Message)
}

// HTTPHandler returns the path-style S3 HTTP handler rooted at /s3/.
func (s *Service) HTTPHandler() http.Handler {
	return http.HandlerFunc(s.serveHTTP)
}

func (s *Service) serveHTTP(w http.ResponseWriter, r *http.Request) {
	rawPath := rawRequestPath(r)
	if !strings.HasPrefix(rawPath, "/s3/") {
		writeS3Error(w, r, http.StatusNotFound, "NoSuchBucket", "The specified bucket does not exist.")
		return
	}
	authErr, cleanup := s.verifyRequest(r)
	if cleanup != nil {
		defer cleanup()
	}
	if authErr != nil {
		writeS3HTTPError(w, r, authErr)
		return
	}
	rest := strings.TrimPrefix(rawPath, "/s3/")
	var bucketRaw, keyRaw string
	if idx := strings.IndexByte(rest, '/'); idx >= 0 {
		bucketRaw = rest[:idx]
		keyRaw = rest[idx+1:]
	} else {
		bucketRaw = rest
	}
	bucket, err := url.PathUnescape(bucketRaw)
	if err != nil || bucket == "" {
		writeS3Error(w, r, http.StatusBadRequest, "InvalidURI", "Could not parse the specified URI.")
		return
	}
	key, err := url.PathUnescape(keyRaw)
	if err != nil {
		writeS3Error(w, r, http.StatusBadRequest, "InvalidURI", "Could not parse the specified URI.")
		return
	}
	if key != "" {
		if keyErr := validateObjectKey(key); keyErr != nil {
			writeS3Error(w, r, http.StatusBadRequest, "InvalidArgument", "The specified key is invalid.")
			return
		}
	}
	if !s.bucketExists(bucket) {
		if r.Method == http.MethodPut && key != "" && s.bucketPurged(bucket) && s.bucketDeclared(bucket) {
			s.clearPurgedBucket(bucket)
		} else {
			writeS3Error(w, r, http.StatusNotFound, "NoSuchBucket", "The specified bucket does not exist.")
			return
		}
	}

	switch r.Method {
	case http.MethodGet:
		if key == "" {
			s.handleListObjects(w, r, bucket)
			return
		}
		s.handleGetObject(w, r, bucket, key, false)
	case http.MethodHead:
		if key == "" {
			w.WriteHeader(http.StatusOK)
			return
		}
		s.handleGetObject(w, r, bucket, key, true)
	case http.MethodPut:
		if key == "" {
			writeS3Error(w, r, http.StatusMethodNotAllowed, "MethodNotAllowed", "The specified method is not allowed against this resource.")
			return
		}
		s.handlePutObject(w, r, bucket, key)
	case http.MethodDelete:
		if key == "" {
			writeS3Error(w, r, http.StatusMethodNotAllowed, "MethodNotAllowed", "The specified method is not allowed against this resource.")
			return
		}
		s.handleDeleteObject(w, r, bucket, key)
	default:
		writeS3Error(w, r, http.StatusMethodNotAllowed, "MethodNotAllowed", "The specified method is not allowed against this resource.")
	}
}

func (s *Service) handleListObjects(w http.ResponseWriter, r *http.Request, bucket string) {
	query := r.URL.Query()
	prefix := query.Get("prefix")
	maxKeys := maxListKeys
	if rawMax := query.Get("max-keys"); rawMax != "" {
		parsed, err := strconv.Atoi(rawMax)
		if err != nil || parsed < 0 {
			writeS3Error(w, r, http.StatusBadRequest, "InvalidArgument", "max-keys must be a non-negative integer.")
			return
		}
		if parsed > maxListKeys {
			maxKeys = maxListKeys
		} else {
			maxKeys = parsed
		}
	}
	token := query.Get("continuation-token")
	afterKey, err := decodeContinuationToken(token)
	if err != nil {
		writeS3Error(w, r, http.StatusBadRequest, "InvalidArgument", "The continuation token provided is incorrect.")
		return
	}
	startAfter := query.Get("start-after")
	if token == "" && startAfter != "" {
		afterKey = startAfter
	}
	metas, hasMore, err := s.storeListPage(bucket, prefix, afterKey, maxKeys)
	if err != nil {
		s.logger.Error("s3 list objects failed", "bucket", bucket, "error", err)
		writeS3Error(w, r, http.StatusInternalServerError, "InternalError", "We encountered an internal error. Please try again.")
		return
	}
	result := listBucketResultXML{
		Xmlns:             "http://s3.amazonaws.com/doc/2006-03-01/",
		Name:              bucket,
		Prefix:            prefix,
		KeyCount:          len(metas),
		MaxKeys:           maxKeys,
		IsTruncated:       hasMore,
		ContinuationToken: token,
		StartAfter:        startAfter,
		Contents:          make([]listObjectXML, 0, len(metas)),
	}
	if hasMore && len(metas) > 0 {
		result.NextContinuationToken = encodeContinuationToken(metas[len(metas)-1].Key)
	}
	for _, meta := range metas {
		result.Contents = append(result.Contents, listObjectXML{
			Key:          meta.Key,
			LastModified: meta.LastModified.UTC().Format(time.RFC3339Nano),
			ETag:         meta.ETag,
			Size:         meta.Size,
		})
	}
	body, err := xml.Marshal(result)
	if err != nil {
		writeS3Error(w, r, http.StatusInternalServerError, "InternalError", "We encountered an internal error. Please try again.")
		return
	}
	w.Header().Set("Content-Type", "application/xml")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(xml.Header))
	_, _ = w.Write(body)
}

func serveContentType(contentType string) (string, bool) {
	mediaType, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		return "application/octet-stream", true
	}
	mediaType = strings.ToLower(mediaType)
	switch mediaType {
	case "text/html", "application/xhtml+xml", "image/svg+xml",
		"text/javascript", "application/javascript", "application/x-javascript",
		"text/ecmascript", "application/ecmascript", "application/x-ecmascript",
		"text/xml", "application/xml":
		return "application/octet-stream", true
	}
	if strings.HasSuffix(mediaType, "+xml") || strings.Contains(mediaType, "script") {
		return "application/octet-stream", true
	}
	return contentType, false
}

func isPresignedRequest(r *http.Request) bool {
	query := r.URL.Query()
	return query.Has("X-Amz-Algorithm") || query.Has("X-Amz-Signature")
}

func (s *Service) handleGetObject(w http.ResponseWriter, r *http.Request, bucket, key string, headOnly bool) {
	meta, file, err := s.storeOpen(bucket, key)
	if errors.Is(err, errObjectNotFound) {
		writeS3Error(w, r, http.StatusNotFound, "NoSuchKey", "The specified key does not exist.")
		return
	}
	if err != nil {
		s.logger.Error("s3 get object failed", "bucket", bucket, "key", key, "error", err)
		writeS3Error(w, r, http.StatusInternalServerError, "InternalError", "We encountered an internal error. Please try again.")
		return
	}
	defer func() { _ = file.Close() }()
	contentType, scriptCapable := serveContentType(meta.ContentType)
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Length", strconv.FormatInt(meta.Size, 10))
	w.Header().Set("ETag", meta.ETag)
	w.Header().Set("Last-Modified", meta.LastModified.UTC().Format(http.TimeFormat))
	w.Header().Set("Content-Security-Policy", "sandbox; default-src 'none'")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, no-store")
	if scriptCapable || isPresignedRequest(r) {
		w.Header().Set("Content-Disposition", "attachment")
	}
	w.WriteHeader(http.StatusOK)
	if headOnly {
		return
	}
	if _, err := io.Copy(w, file); err != nil {
		s.logger.Debug("s3 stream object failed", "bucket", bucket, "key", key, "error", err)
	}
}

func (s *Service) handlePutObject(w http.ResponseWriter, r *http.Request, bucket, key string) {
	if r.ContentLength > s.maxObjectBytes {
		writeS3HTTPError(w, r, entityTooLarge())
		return
	}
	meta, err := s.storePutStream(bucket, key, r.Body, r.Header.Get("Content-Type"), s.now())
	if err != nil {
		switch {
		case errors.Is(err, errObjectTooLarge):
			writeS3HTTPError(w, r, entityTooLarge())
		case errors.Is(err, errBucketQuotaExceeded), errors.Is(err, errTotalQuotaExceeded):
			writeS3Error(w, r, http.StatusInsufficientStorage, "InsufficientStorage", "The storage quota has been exceeded.")
		case errors.Is(err, errInsufficientStorage), errors.Is(err, errSpoolCapacity):
			writeS3Error(w, r, http.StatusInsufficientStorage, "InsufficientStorage", "Insufficient storage capacity.")
		case errors.Is(err, errInvalidContentType):
			writeS3Error(w, r, http.StatusBadRequest, "InvalidArgument", "The specified content type is invalid.")
		default:
			s.logger.Error("s3 put object failed", "bucket", bucket, "key", key, "error", err)
			writeS3Error(w, r, http.StatusInternalServerError, "InternalError", "We encountered an internal error. Please try again.")
		}
		return
	}
	w.Header().Set("ETag", meta.ETag)
	w.WriteHeader(http.StatusOK)
}

func (s *Service) handleDeleteObject(w http.ResponseWriter, r *http.Request, bucket, key string) {
	if err := s.storeDelete(bucket, key); err != nil {
		s.logger.Error("s3 delete object failed", "bucket", bucket, "key", key, "error", err)
		writeS3Error(w, r, http.StatusInternalServerError, "InternalError", "We encountered an internal error. Please try again.")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
