package sqlitedb

import (
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/ncruces/go-sqlite3"
)

var errRowTooLarge = errors.New("sqlitedb: row exceeds maximum size")

func validateStatement(conn *sql.Conn, query string, guard *pragmaGuard) error {
	trimmed, err := validateLeadingSQL(query)
	if err != nil {
		return err
	}
	if guard != nil {
		guard.clear()
	}
	if err := validateStatementKeywords(trimmed); err != nil {
		return err
	}
	if err := validatePragmaStatement(trimmed, guard); err != nil {
		return err
	}
	return conn.Raw(func(dc any) error {
		provider, ok := dc.(interface{ Raw() *sqlite3.Conn })
		if !ok {
			return errors.New("sqlitedb: unexpected driver connection")
		}
		stmt, tail, err := provider.Raw().Prepare(trimmed)
		if err != nil {
			return err
		}
		if stmt == nil {
			return errors.New("sqlitedb: sql must contain a single statement")
		}
		closeErr := stmt.Close()
		if closeErr != nil {
			return closeErr
		}
		if tailHasContent(tail) {
			return errors.New("sqlitedb: multiple statements are not allowed")
		}
		return nil
	})
}

func tailHasContent(tail string) bool {
	for i := 0; i < len(tail); {
		c := tail[i]
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\v' || c == '\f':
			i++
		case c == '-' && i+1 < len(tail) && tail[i+1] == '-':
			i += 2
			for i < len(tail) && tail[i] != '\n' {
				i++
			}
		case c == '/' && i+1 < len(tail) && tail[i+1] == '*':
			i += 2
			closed := false
			for i+1 < len(tail) {
				if tail[i] == '*' && tail[i+1] == '/' {
					i += 2
					closed = true
					break
				}
				i++
			}
			if !closed {
				return false
			}
		default:
			return true
		}
	}
	return false
}

func decodeParams(raw string) ([]any, error) {
	if len(raw) > maxParamsJSONBytes {
		return nil, fmt.Errorf("params_json exceeds %d bytes", maxParamsJSONBytes)
	}
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	var decoded any
	if err := dec.Decode(&decoded); err != nil {
		return nil, fmt.Errorf("invalid params_json: %w", err)
	}
	var trailing any
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		if err == nil {
			return nil, errors.New("params_json must contain a single JSON array")
		}
		return nil, fmt.Errorf("invalid params_json: %w", err)
	}
	items, ok := decoded.([]any)
	if !ok {
		return nil, errors.New("params_json must be a JSON array")
	}
	if len(items) > maxParamsCount {
		return nil, fmt.Errorf("params_json exceeds %d parameters", maxParamsCount)
	}
	args := make([]any, len(items))
	for i, item := range items {
		value, err := decodeParam(item)
		if err != nil {
			return nil, fmt.Errorf("params_json[%d]: %w", i, err)
		}
		args[i] = value
	}
	return args, nil
}

func decodeParam(value any) (any, error) {
	switch v := value.(type) {
	case nil:
		//nolint:nilnil // SQL NULL is a valid parameter value.
		return nil, nil
	case string:
		return v, nil
	case bool:
		if v {
			return int64(1), nil
		}
		return int64(0), nil
	case json.Number:
		raw := v.String()
		if strings.ContainsAny(raw, ".eE") {
			f, err := strconv.ParseFloat(raw, 64)
			if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
				return nil, fmt.Errorf("invalid number %q", raw)
			}
			return f, nil
		}
		i, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("invalid number %q", raw)
		}
		return i, nil
	case map[string]any:
		if len(v) != 1 {
			return nil, errors.New(`object parameter must be {"$base64":"..."}`)
		}
		encoded, ok := v["$base64"]
		if !ok {
			return nil, errors.New(`object parameter must be {"$base64":"..."}`)
		}
		text, ok := encoded.(string)
		if !ok {
			return nil, errors.New("$base64 value must be a string")
		}
		data, err := base64.StdEncoding.DecodeString(text)
		if err != nil {
			return nil, fmt.Errorf("invalid base64: %w", err)
		}
		if data == nil {
			data = []byte{}
		}
		return data, nil
	default:
		return nil, fmt.Errorf("unsupported parameter type %T", value)
	}
}

func cellExceedsLimit(value any, limit int64) bool {
	if limit <= 0 {
		return false
	}
	switch v := value.(type) {
	case string:
		return int64(len(v)) > limit
	case []byte:
		return int64(base64.StdEncoding.EncodedLen(len(v)))+16 > limit
	default:
		return false
	}
}

func marshalRowBounded(values []any, maxRowBytes int64) ([]byte, error) {
	buf := make([]byte, 0, 64)
	buf = append(buf, '[')
	for i, value := range values {
		if i > 0 {
			buf = append(buf, ',')
		}
		if maxRowBytes > 0 && int64(len(buf)) >= maxRowBytes {
			return nil, errRowTooLarge
		}
		if cellExceedsLimit(value, maxRowBytes) {
			return nil, errRowTooLarge
		}
		encoded, err := marshalValue(value)
		if err != nil {
			return nil, fmt.Errorf("column %d: %w", i, err)
		}
		if maxRowBytes > 0 && int64(len(buf))+int64(len(encoded))+1 > maxRowBytes {
			return nil, errRowTooLarge
		}
		buf = append(buf, encoded...)
	}
	if maxRowBytes > 0 && int64(len(buf))+1 > maxRowBytes {
		return nil, errRowTooLarge
	}
	buf = append(buf, ']')
	return buf, nil
}

func marshalValue(value any) ([]byte, error) {
	switch v := value.(type) {
	case nil:
		return []byte("null"), nil
	case int64:
		return strconv.AppendInt(nil, v, 10), nil
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return nil, errors.New("non-finite float value")
		}
		return json.Marshal(v)
	case bool:
		if v {
			return []byte("true"), nil
		}
		return []byte("false"), nil
	case string:
		return json.Marshal(v)
	case []byte:
		return []byte(`{"$base64":"` + base64.StdEncoding.EncodeToString(v) + `"}`), nil
	case time.Time:
		return json.Marshal(v.UTC().Format(time.RFC3339Nano))
	default:
		return json.Marshal(v)
	}
}
