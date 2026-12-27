package s3

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	algorithm             = "AWS4-HMAC-SHA256"
	s3Service             = "s3"
	terminator            = "aws4_request"
	unsignedPayload       = "UNSIGNED-PAYLOAD"
	amzDateFormat         = "20060102T150405Z"
	scopeDateFormat       = "20060102"
	defaultPresignExpires = int64(900)
	maxPresignExpires     = int64(604800)
	maxClockSkew          = 15 * time.Minute
	maxObjectBytes        = int64(512 << 20)
)

type s3HTTPError struct {
	Status  int
	Code    string
	Message string
}

func (e *s3HTTPError) Error() string {
	return e.Code + ": " + e.Message
}

func newS3HTTPError(status int, code, message string) *s3HTTPError {
	return &s3HTTPError{Status: status, Code: code, Message: message}
}

func accessDenied(message string) *s3HTTPError {
	return newS3HTTPError(http.StatusForbidden, "AccessDenied", message)
}

func signatureMismatch() *s3HTTPError {
	return newS3HTTPError(http.StatusForbidden, "SignatureDoesNotMatch", "The request signature we calculated does not match the signature you provided.")
}

func invalidArgumentHTTP(message string) *s3HTTPError {
	return newS3HTTPError(http.StatusBadRequest, "InvalidArgument", message)
}

func missingContentSHA256() *s3HTTPError {
	return newS3HTTPError(http.StatusBadRequest, "InvalidRequest", "Missing required header for this request: x-amz-content-sha256.")
}

func isBodyBearingMethod(method string) bool {
	return method == http.MethodPut || method == http.MethodPost
}

func awsURIEncode(value string) string {
	const upperHex = "0123456789ABCDEF"
	var b strings.Builder
	for i := 0; i < len(value); i++ {
		c := value[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') ||
			c == '-' || c == '_' || c == '.' || c == '~' {
			b.WriteByte(c)
			continue
		}
		b.WriteByte('%')
		b.WriteByte(upperHex[c>>4])
		b.WriteByte(upperHex[c&0x0f])
	}
	return b.String()
}

func escapeKeyPath(key string) string {
	parts := strings.Split(key, "/")
	for i, part := range parts {
		parts[i] = awsURIEncode(part)
	}
	return strings.Join(parts, "/")
}

func canonicalObjectURI(bucket, key string) string {
	return "/s3/" + awsURIEncode(bucket) + "/" + escapeKeyPath(key)
}

func canonicalQuery(values url.Values, exclude map[string]struct{}) string {
	type pair struct {
		key   string
		value string
	}
	pairs := make([]pair, 0, len(values))
	for key, vals := range values {
		if exclude != nil {
			if _, skip := exclude[key]; skip {
				continue
			}
		}
		encodedKey := awsURIEncode(key)
		if len(vals) == 0 {
			pairs = append(pairs, pair{key: encodedKey})
			continue
		}
		for _, value := range vals {
			pairs = append(pairs, pair{key: encodedKey, value: awsURIEncode(value)})
		}
	}
	sort.Slice(pairs, func(i, j int) bool {
		if pairs[i].key != pairs[j].key {
			return pairs[i].key < pairs[j].key
		}
		return pairs[i].value < pairs[j].value
	})
	parts := make([]string, len(pairs))
	for i, p := range pairs {
		parts[i] = p.key + "=" + p.value
	}
	return strings.Join(parts, "&")
}

func normalizeHeaderValue(value string) string {
	return strings.Join(strings.Fields(strings.TrimSpace(value)), " ")
}

func parseSignedHeaders(raw string) (names []string, canonical string, err error) {
	if raw == "" {
		return nil, "", fmt.Errorf("signed headers are empty")
	}
	parts := strings.Split(raw, ";")
	names = make([]string, 0, len(parts))
	hasHost := false
	for _, part := range parts {
		name := strings.ToLower(strings.TrimSpace(part))
		if name == "" {
			return nil, "", fmt.Errorf("signed headers contain an empty name")
		}
		if name == "host" {
			hasHost = true
		}
		names = append(names, name)
	}
	if !hasHost {
		return nil, "", fmt.Errorf("host header must be signed")
	}
	return names, strings.Join(names, ";"), nil
}

func canonicalContentLength(r *http.Request) string {
	if values := r.Header.Values("Content-Length"); len(values) > 0 {
		normalized := make([]string, len(values))
		for i, value := range values {
			normalized[i] = normalizeHeaderValue(value)
		}
		return strings.Join(normalized, ",")
	}
	if r.ContentLength >= 0 {
		return strconv.FormatInt(r.ContentLength, 10)
	}
	return ""
}

func canonicalRequestHeaders(r *http.Request, signedHeaders []string) string {
	var b strings.Builder
	for _, name := range signedHeaders {
		b.WriteString(name)
		b.WriteByte(':')
		switch name {
		case "host":
			b.WriteString(r.Host)
		case "content-length":
			b.WriteString(canonicalContentLength(r))
		default:
			values := r.Header.Values(name)
			normalized := make([]string, len(values))
			for i, value := range values {
				normalized[i] = normalizeHeaderValue(value)
			}
			b.WriteString(strings.Join(normalized, ","))
		}
		b.WriteByte('\n')
	}
	return b.String()
}

func hmacSHA256(key []byte, data string) []byte {
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(data))
	return mac.Sum(nil)
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func signingKey(secret, date, region string) []byte {
	dateKey := hmacSHA256([]byte("AWS4"+secret), date)
	regionKey := hmacSHA256(dateKey, region)
	serviceKey := hmacSHA256(regionKey, s3Service)
	return hmacSHA256(serviceKey, terminator)
}

func buildSignature(method, canonicalURI, query, headers, signedHeaders, payloadHash, amzDate, date, region, secret string) string {
	canonicalRequest := strings.Join([]string{
		method,
		canonicalURI,
		query,
		headers,
		signedHeaders,
		payloadHash,
	}, "\n")
	scope := date + "/" + region + "/" + s3Service + "/" + terminator
	stringToSign := algorithm + "\n" + amzDate + "\n" + scope + "\n" + sha256Hex([]byte(canonicalRequest))
	mac := hmac.New(sha256.New, signingKey(secret, date, region))
	_, _ = mac.Write([]byte(stringToSign))
	return hex.EncodeToString(mac.Sum(nil))
}

type signedHeader struct {
	name  string
	value string
}

func (s *Service) presignURL(method, bucket, key string, expires int64, contentType string, contentLength int64, now time.Time) (string, time.Time) {
	now = now.UTC()
	canonicalURI := canonicalObjectURI(bucket, key)
	amzDate := now.Format(amzDateFormat)
	date := now.Format(scopeDateFormat)
	scope := date + "/" + s.region + "/" + s3Service + "/" + terminator

	headers := []signedHeader{{name: "host", value: s.baseHost}}
	if method == http.MethodPut {
		if contentType != "" {
			headers = append(headers, signedHeader{name: "content-type", value: normalizeHeaderValue(contentType)})
		}
		if contentLength > 0 {
			headers = append(headers, signedHeader{name: "content-length", value: strconv.FormatInt(contentLength, 10)})
		}
	}
	sort.Slice(headers, func(i, j int) bool { return headers[i].name < headers[j].name })
	names := make([]string, len(headers))
	var canonicalHeaders strings.Builder
	for i, header := range headers {
		names[i] = header.name
		canonicalHeaders.WriteString(header.name)
		canonicalHeaders.WriteByte(':')
		canonicalHeaders.WriteString(header.value)
		canonicalHeaders.WriteByte('\n')
	}
	signedHeaders := strings.Join(names, ";")

	values := url.Values{}
	values.Set("X-Amz-Algorithm", algorithm)
	values.Set("X-Amz-Credential", s.accessKey+"/"+scope)
	values.Set("X-Amz-Date", amzDate)
	values.Set("X-Amz-Expires", strconv.FormatInt(expires, 10))
	values.Set("X-Amz-SignedHeaders", signedHeaders)
	query := canonicalQuery(values, nil)
	signature := buildSignature(method, canonicalURI, query, canonicalHeaders.String(), signedHeaders, unsignedPayload, amzDate, date, s.region, s.secretKey)
	urlStr := s.baseURL + canonicalURI + "?" + query + "&X-Amz-Signature=" + signature
	return urlStr, now.Add(time.Duration(expires) * time.Second)
}

func rawRequestPath(r *http.Request) string {
	if raw := r.RequestURI; raw != "" {
		if idx := strings.IndexByte(raw, '?'); idx >= 0 {
			raw = raw[:idx]
		}
		if raw != "" {
			return raw
		}
	}
	path := r.URL.EscapedPath()
	if path == "" {
		return "/"
	}
	return path
}

func parseCredential(credential string) (accessKey, date, region string, ok bool) {
	parts := strings.Split(credential, "/")
	if len(parts) != 5 || parts[0] == "" || len(parts[1]) != 8 || parts[2] == "" || parts[3] != s3Service || parts[4] != terminator {
		return "", "", "", false
	}
	return parts[0], parts[1], parts[2], true
}

func (s *Service) verifyRequest(r *http.Request) (httpErr *s3HTTPError, cleanup func()) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return invalidArgumentHTTP("malformed query string"), nil
	}
	if query.Has("X-Amz-Algorithm") || query.Has("X-Amz-Signature") {
		return s.verifyPresigned(r, query)
	}
	if auth := r.Header.Get("Authorization"); auth != "" {
		return s.verifyHeaderAuth(r, query, auth)
	}
	return accessDenied("Access Denied"), nil
}

func (s *Service) verifyPresigned(r *http.Request, query url.Values) (httpErr *s3HTTPError, cleanup func()) {
	algorithmValue := query.Get("X-Amz-Algorithm")
	credential := query.Get("X-Amz-Credential")
	amzDate := query.Get("X-Amz-Date")
	expiresRaw := query.Get("X-Amz-Expires")
	signedHeadersRaw := query.Get("X-Amz-SignedHeaders")
	signature := query.Get("X-Amz-Signature")
	if algorithmValue != algorithm {
		return invalidArgumentHTTP("unsupported X-Amz-Algorithm"), nil
	}
	if credential == "" || amzDate == "" || expiresRaw == "" || signedHeadersRaw == "" || signature == "" {
		return accessDenied("missing query authentication parameters"), nil
	}
	accessKey, scopeDate, region, ok := parseCredential(credential)
	if !ok {
		return accessDenied("malformed credential scope"), nil
	}
	if accessKey != s.accessKey {
		return newS3HTTPError(http.StatusForbidden, "InvalidAccessKeyId", "The AWS Access Key Id you provided does not exist in our records."), nil
	}
	if region != s.region {
		return accessDenied("credential region does not match"), nil
	}
	requestTime, err := time.Parse(amzDateFormat, amzDate)
	if err != nil {
		return invalidArgumentHTTP("malformed X-Amz-Date"), nil
	}
	if requestTime.UTC().Format(scopeDateFormat) != scopeDate {
		return accessDenied("credential date does not match X-Amz-Date"), nil
	}
	signedHeaders, signedHeadersValue, err := parseSignedHeaders(signedHeadersRaw)
	if err != nil {
		return invalidArgumentHTTP(err.Error()), nil
	}
	if !validSignatureHex(signature) {
		return signatureMismatch(), nil
	}
	canonicalURI := rawRequestPath(r)
	canonicalQueryString := canonicalQuery(query, map[string]struct{}{"X-Amz-Signature": {}})
	headers := canonicalRequestHeaders(r, signedHeaders)
	expected := buildSignature(r.Method, canonicalURI, canonicalQueryString, headers, signedHeadersValue, unsignedPayload, amzDate, scopeDate, region, s.secretKey)
	if !hmac.Equal([]byte(expected), []byte(strings.ToLower(signature))) {
		return signatureMismatch(), nil
	}

	expires, err := strconv.ParseInt(expiresRaw, 10, 64)
	if err != nil || expires < 1 || expires > maxPresignExpires {
		return invalidArgumentHTTP("invalid X-Amz-Expires"), nil
	}
	now := s.now().UTC()
	if !now.Before(requestTime.UTC().Add(time.Duration(expires) * time.Second)) {
		return accessDenied("Request has expired"), nil
	}
	return s.finishVerifiedBody(r, "", false)
}

func validSignatureHex(signature string) bool {
	if len(signature) != 64 {
		return false
	}
	_, err := hex.DecodeString(signature)
	return err == nil
}

func (s *Service) verifyHeaderAuth(r *http.Request, query url.Values, header string) (httpErr *s3HTTPError, cleanup func()) {
	prefix := algorithm + " "
	if !strings.HasPrefix(header, prefix) {
		return accessDenied("unsupported authorization scheme"), nil
	}
	contentHash := strings.TrimSpace(r.Header.Get("X-Amz-Content-Sha256"))
	if isBodyBearingMethod(r.Method) && contentHash == "" {
		return missingContentSHA256(), nil
	}
	var credential, signedHeadersRaw, signature string
	for _, part := range strings.Split(strings.TrimPrefix(header, prefix), ",") {
		key, value, found := strings.Cut(strings.TrimSpace(part), "=")
		if !found {
			return accessDenied("malformed authorization header"), nil
		}
		switch strings.TrimSpace(key) {
		case "Credential":
			credential = strings.TrimSpace(value)
		case "SignedHeaders":
			signedHeadersRaw = strings.TrimSpace(value)
		case "Signature":
			signature = strings.TrimSpace(value)
		default:
			return accessDenied("unknown authorization header field"), nil
		}
	}
	if credential == "" || signedHeadersRaw == "" || signature == "" {
		return accessDenied("incomplete authorization header"), nil
	}
	accessKey, scopeDate, region, ok := parseCredential(credential)
	if !ok {
		return accessDenied("malformed credential scope"), nil
	}
	if accessKey != s.accessKey {
		return newS3HTTPError(http.StatusForbidden, "InvalidAccessKeyId", "The AWS Access Key Id you provided does not exist in our records."), nil
	}
	if region != s.region {
		return accessDenied("credential region does not match"), nil
	}
	amzDate := r.Header.Get("X-Amz-Date")
	if amzDate == "" {
		return accessDenied("missing X-Amz-Date"), nil
	}
	requestTime, err := time.Parse(amzDateFormat, amzDate)
	if err != nil {
		return invalidArgumentHTTP("malformed X-Amz-Date"), nil
	}
	if requestTime.UTC().Format(scopeDateFormat) != scopeDate {
		return accessDenied("credential date does not match X-Amz-Date"), nil
	}
	now := s.now().UTC()
	skew := now.Sub(requestTime.UTC())
	if skew < 0 {
		skew = -skew
	}
	if skew > maxClockSkew {
		return newS3HTTPError(http.StatusForbidden, "RequestTimeTooSkewed", "The difference between the request time and the current time is too large."), nil
	}
	signedHeaders, signedHeadersValue, err := parseSignedHeaders(signedHeadersRaw)
	if err != nil {
		return invalidArgumentHTTP(err.Error()), nil
	}
	if !validSignatureHex(signature) {
		return signatureMismatch(), nil
	}
	canonicalURI := rawRequestPath(r)
	canonicalQueryString := canonicalQuery(query, nil)
	headers := canonicalRequestHeaders(r, signedHeaders)

	if contentHash == "" {
		expected := buildSignature(r.Method, canonicalURI, canonicalQueryString, headers, signedHeadersValue, sha256Hex(nil), amzDate, scopeDate, region, s.secretKey)
		if !hmac.Equal([]byte(expected), []byte(strings.ToLower(signature))) {
			return signatureMismatch(), nil
		}
		return nil, nil
	}

	expected := buildSignature(r.Method, canonicalURI, canonicalQueryString, headers, signedHeadersValue, contentHash, amzDate, scopeDate, region, s.secretKey)
	if !hmac.Equal([]byte(expected), []byte(strings.ToLower(signature))) {
		return signatureMismatch(), nil
	}
	return s.finishVerifiedBody(r, contentHash, true)
}

func (s *Service) finishVerifiedBody(r *http.Request, expectedHash string, checkHash bool) (httpErr *s3HTTPError, cleanup func()) {
	if r.Method == http.MethodPut {
		spool, spoolErr := s.spoolBody(r)
		if spoolErr != nil {
			return spoolErr, nil
		}
		if checkHash && expectedHash != "" && expectedHash != unsignedPayload && !strings.EqualFold(expectedHash, spool.hash) {
			spool.discard()
			return contentSHA256Mismatch(), nil
		}
		cleanup, attachErr := spool.attach(r)
		return attachErr, cleanup
	}
	if checkHash && expectedHash != "" && expectedHash != unsignedPayload {
		gotHash, hashErr := s.hashRequestBody(r)
		if hashErr != nil {
			return hashErr, nil
		}
		if !strings.EqualFold(expectedHash, gotHash) {
			return contentSHA256Mismatch(), nil
		}
	}
	return nil, nil
}
