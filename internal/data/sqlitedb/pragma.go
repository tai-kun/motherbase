package sqlitedb

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"

	"github.com/ncruces/go-sqlite3"
)

const (
	maxBusyTimeoutMS    = 60000
	maxCacheSizeSetting = 20000
)

var pragmaReadableNames = map[string]struct{}{
	"busy_timeout":     {},
	"cache_size":       {},
	"mmap_size":        {},
	"synchronous":      {},
	"foreign_keys":     {},
	"application_id":   {},
	"user_version":     {},
	"journal_mode":     {},
	"query_only":       {},
	"locking_mode":     {},
	"table_info":       {},
	"table_xinfo":      {},
	"table_list":       {},
	"index_list":       {},
	"index_info":       {},
	"index_xinfo":      {},
	"foreign_key_list": {},
	"database_list":    {},
	"collation_list":   {},
	"function_list":    {},
	"module_list":      {},
	"pragma_list":      {},
	"compile_options":  {},
	"page_count":       {},
	"freelist_count":   {},
	"page_size":        {},
	"encoding":         {},
	"schema_version":   {},
	"data_version":     {},
	"integrity_check":  {},
	"quick_check":      {},
}

var pragmaArgumentReadOnly = map[string]struct{}{
	"table_info":       {},
	"table_xinfo":      {},
	"table_list":       {},
	"index_list":       {},
	"index_info":       {},
	"index_xinfo":      {},
	"foreign_key_list": {},
	"database_list":    {},
	"collation_list":   {},
	"function_list":    {},
	"module_list":      {},
	"pragma_list":      {},
	"integrity_check":  {},
	"quick_check":      {},
}

func unquotePragmaArg(raw string) string {
	value := strings.TrimSpace(raw)
	if len(value) < 2 {
		return value
	}
	first := value[0]
	last := value[len(value)-1]
	if (first == '\'' && last == '\'') || (first == '"' && last == '"') || (first == '`' && last == '`') || (first == '[' && last == ']') {
		inner := value[1 : len(value)-1]
		if first == '\'' || first == '"' || first == '`' {
			inner = strings.ReplaceAll(inner, string([]byte{first, first}), string(first))
		}
		return inner
	}
	return value
}

func pragmaReadable(name string) bool {
	_, ok := pragmaReadableNames[strings.ToLower(name)]
	return ok
}

func pragmaArgumentAllowed(name, rawArg string) bool {
	name = strings.ToLower(name)
	arg := unquotePragmaArg(rawArg)
	if _, ok := pragmaArgumentReadOnly[name]; ok {
		return true
	}
	switch name {
	case "busy_timeout":
		value, err := strconv.ParseInt(arg, 10, 64)
		return err == nil && value >= 1 && value <= maxBusyTimeoutMS
	case "cache_size":
		value, err := strconv.ParseInt(arg, 10, 64)
		return err == nil && value != 0 && value >= -maxCacheSizeSetting && value <= maxCacheSizeSetting
	case "mmap_size":
		return arg == "0"
	case "synchronous":
		switch strings.ToUpper(arg) {
		case "NORMAL", "FULL", "1", "2":
			return true
		default:
			return false
		}
	case "foreign_keys":
		switch strings.ToUpper(arg) {
		case "1", "ON", "TRUE":
			return true
		default:
			return false
		}
	case "application_id", "user_version":
		value, err := strconv.ParseInt(arg, 10, 32)
		if err != nil {
			return false
		}
		_ = value
		return true
	default:
		return false
	}
}

type pragmaGuard struct {
	mu        sync.Mutex
	noArgName string
}

func (g *pragmaGuard) allowNoArg(name string) {
	g.mu.Lock()
	g.noArgName = strings.ToLower(name)
	g.mu.Unlock()
}

func (g *pragmaGuard) clear() {
	g.mu.Lock()
	g.noArgName = ""
	g.mu.Unlock()
}

func (g *pragmaGuard) allowsNoArg(name string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.noArgName != "" && strings.EqualFold(g.noArgName, name)
}

func authorizer(guard *pragmaGuard) func(sqlite3.AuthorizerActionCode, string, string, string, string) sqlite3.AuthorizerReturnCode {
	return func(action sqlite3.AuthorizerActionCode, name3rd, name4th, _, _ string) sqlite3.AuthorizerReturnCode {
		switch action {
		case sqlite3.AUTH_ATTACH, sqlite3.AUTH_DETACH, sqlite3.AUTH_TRANSACTION, sqlite3.AUTH_SAVEPOINT:
			return sqlite3.AUTH_DENY
		case sqlite3.AUTH_FUNCTION:
			if strings.EqualFold(name4th, "load_extension") {
				return sqlite3.AUTH_DENY
			}
		case sqlite3.AUTH_PRAGMA:
			name := strings.ToLower(name3rd)
			if name4th == "" {
				if name == "data_version" || (guard != nil && guard.allowsNoArg(name)) {
					return sqlite3.AUTH_OK
				}
				return sqlite3.AUTH_DENY
			}
			if pragmaArgumentAllowed(name, name4th) {
				return sqlite3.AUTH_OK
			}
			return sqlite3.AUTH_DENY
		}
		return sqlite3.AUTH_OK
	}
}

func skipSQLSpaceComments(s string) string {
	for {
		s = strings.TrimSpace(s)
		if strings.HasPrefix(s, "--") {
			idx := strings.IndexByte(s, '\n')
			if idx < 0 {
				return ""
			}
			s = s[idx+1:]
			continue
		}
		if strings.HasPrefix(s, "/*") {
			idx := strings.Index(s[2:], "*/")
			if idx < 0 {
				return ""
			}
			s = s[2+idx+2:]
			continue
		}
		return s
	}
}

func scanPragmaIdent(s string) (ident, rest string, ok bool) {
	s = skipSQLSpaceComments(s)
	if s == "" {
		return "", "", false
	}
	switch s[0] {
	case '"', '`', '[':
		open := s[0]
		closing := open
		if open == '[' {
			closing = ']'
		}
		for i := 1; i < len(s); i++ {
			if s[i] == closing {
				next := i + 1
				if open != '[' && next < len(s) && s[next] == closing {
					i++
					continue
				}
				return s[1:i], s[next:], true
			}
		}
		return "", "", false
	default:
		end := 0
		for end < len(s) {
			c := s[end]
			if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '$' {
				end++
				continue
			}
			break
		}
		if end == 0 {
			return "", "", false
		}
		return s[:end], s[end:], true
	}
}

func scanPragmaValue(s string, paren bool) (value, rest string, ok bool) {
	s = skipSQLSpaceComments(s)
	if s == "" {
		return "", s, paren
	}
	if s[0] == '\'' || s[0] == '"' || s[0] == '`' {
		quote := s[0]
		var b strings.Builder
		for i := 1; i < len(s); i++ {
			if s[i] == quote {
				if i+1 < len(s) && s[i+1] == quote {
					b.WriteByte(quote)
					i++
					continue
				}
				return b.String(), s[i+1:], true
			}
			b.WriteByte(s[i])
		}
		return "", "", false
	}
	end := 0
	for end < len(s) {
		c := s[end]
		if c == ')' && paren {
			break
		}
		if c == ';' && !paren {
			break
		}
		if c == '-' && end+1 < len(s) && s[end+1] == '-' {
			break
		}
		if c == '/' && end+1 < len(s) && s[end+1] == '*' {
			break
		}
		end++
	}
	return strings.TrimSpace(s[:end]), s[end:], true
}

func validatePragmaStatement(query string, guard *pragmaGuard) error {
	s := skipSQLSpaceComments(query)
	if len(s) < 6 || !strings.EqualFold(s[:6], "PRAGMA") {
		return nil
	}
	if len(s) > 6 {
		c := s[6]
		if !strings.ContainsRune(" \t\n\r\v\f/-", rune(c)) {
			return nil
		}
	} else {
		return nil
	}
	rest := s[6:]
	name, next, ok := scanPragmaIdent(rest)
	if !ok {
		return nil
	}
	rest = next
	rest = skipSQLSpaceComments(rest)
	if strings.HasPrefix(rest, ".") {
		name, next, ok = scanPragmaIdent(rest[1:])
		if !ok {
			return nil
		}
		rest = skipSQLSpaceComments(next)
	}
	name = strings.ToLower(name)
	if rest == "" || strings.HasPrefix(rest, ";") {
		if !pragmaReadable(name) {
			return fmt.Errorf("sqlitedb: PRAGMA %s is not allowed", name)
		}
		guard.allowNoArg(name)
		return nil
	}
	var rawValue string
	switch rest[0] {
	case '=':
		value, tail, valid := scanPragmaValue(rest[1:], false)
		if !valid {
			return fmt.Errorf("sqlitedb: invalid PRAGMA %s value", name)
		}
		rawValue = value
		rest = skipSQLSpaceComments(tail)
		if rest != "" && !strings.HasPrefix(rest, ";") {
			return fmt.Errorf("sqlitedb: invalid PRAGMA %s value", name)
		}
	case '(':
		value, tail, valid := scanPragmaValue(rest[1:], true)
		if !valid {
			return fmt.Errorf("sqlitedb: invalid PRAGMA %s value", name)
		}
		rawValue = value
		rest = skipSQLSpaceComments(tail)
		if !strings.HasPrefix(rest, ")") {
			return fmt.Errorf("sqlitedb: invalid PRAGMA %s value", name)
		}
		rest = skipSQLSpaceComments(rest[1:])
		if rest != "" && !strings.HasPrefix(rest, ";") {
			return fmt.Errorf("sqlitedb: invalid PRAGMA %s value", name)
		}
	default:
		return fmt.Errorf("sqlitedb: invalid PRAGMA %s syntax", name)
	}
	if _, readOnly := pragmaArgumentReadOnly[name]; readOnly {
		return nil
	}
	if !pragmaArgumentAllowed(name, rawValue) {
		return fmt.Errorf("sqlitedb: PRAGMA %s with value %q is not allowed", name, unquotePragmaArg(rawValue))
	}
	return nil
}

func validateLeadingSQL(query string) (string, error) {
	trimmed := strings.TrimLeft(query, " \t\n\r\v\f")
	if trimmed == "" {
		return "", errors.New("sqlitedb: sql must contain a single statement")
	}
	if strings.HasPrefix(trimmed, ";") {
		return "", errors.New("sqlitedb: leading empty statements are not allowed")
	}
	if strings.HasPrefix(trimmed, "--") || strings.HasPrefix(trimmed, "/*") {
		return "", errors.New("sqlitedb: leading comments are not allowed")
	}
	return trimmed, nil
}

var errDisallowedStatement = errors.New("sqlitedb: statement is not allowed")

func validateStatementKeywords(query string) error {
	s := skipSQLSpaceComments(query)
	keyword := func(input string) (string, string) {
		ident, rest, ok := scanPragmaIdent(input)
		if !ok {
			return "", input
		}
		return strings.ToUpper(ident), rest
	}
	kw, rest := keyword(s)
	if kw == "EXPLAIN" {
		rest = skipSQLSpaceComments(rest)
		next, remaining := keyword(rest)
		if next == "QUERY" {
			rest = skipSQLSpaceComments(remaining)
			plan, afterPlan := keyword(rest)
			if plan == "PLAN" {
				rest = skipSQLSpaceComments(afterPlan)
			}
		}
		kw, _ = keyword(rest)
	}
	switch kw {
	case "BEGIN", "COMMIT", "END", "ROLLBACK", "SAVEPOINT", "RELEASE", "VACUUM", "REINDEX", "ANALYZE", "ATTACH", "DETACH":
		return fmt.Errorf("%w: %s", errDisallowedStatement, kw)
	default:
		return nil
	}
}
