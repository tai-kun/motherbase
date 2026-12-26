package configspec

import (
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strconv"
	"strings"
)

const (
	// ChangeKindAdded marks a map entry that was added.
	ChangeKindAdded = "added"
	// ChangeKindRemoved marks a map entry that was removed.
	ChangeKindRemoved = "removed"
	// ChangeKindChanged marks a value that was modified.
	ChangeKindChanged = "changed"
)

// Change describes one semantic difference between two canonical specs.
type Change struct {
	Kind    string
	Path    string
	Summary string
	Before  string
	After   string
}

// DiffResult is the result of diffing two specs.
type DiffResult struct {
	Changes []Change
	Text    string
}

var egressPolicyType = reflect.TypeOf(EgressPolicy{})

// Diff computes a deterministic semantic diff between two specs after
// canonicalizing both.
func Diff(old, newSpec *Spec) DiffResult {
	oldCanonical := Canonicalize(old)
	newCanonical := Canonicalize(newSpec)

	var changes []Change
	diffValue(reflect.ValueOf(oldCanonical).Elem(), reflect.ValueOf(newCanonical).Elem(), "", &changes)
	if len(changes) == 0 {
		return DiffResult{}
	}
	sort.Slice(changes, func(i, j int) bool {
		if changes[i].Path != changes[j].Path {
			return changes[i].Path < changes[j].Path
		}
		if changes[i].Kind != changes[j].Kind {
			return changes[i].Kind < changes[j].Kind
		}
		return changes[i].Summary < changes[j].Summary
	})
	lines := make([]string, len(changes))
	for i, change := range changes {
		lines[i] = change.Summary
	}
	return DiffResult{Changes: changes, Text: strings.Join(lines, "\n")}
}

func diffValue(oldValue, newValue reflect.Value, path string, changes *[]Change) {
	if oldValue.Type() == egressPolicyType {
		oldPolicy := oldValue.Interface().(EgressPolicy)
		newPolicy := newValue.Interface().(EgressPolicy)
		if reflect.DeepEqual(oldPolicy, newPolicy) {
			return
		}
		appendChange(changes, ChangeKindChanged, path, formatEgress(oldPolicy), formatEgress(newPolicy))
		return
	}

	switch oldValue.Kind() {
	case reflect.Struct:
		typ := oldValue.Type()
		for i := 0; i < typ.NumField(); i++ {
			field := typ.Field(i)
			if !field.IsExported() {
				continue
			}
			name := yamlFieldName(&field)
			if name == "" || name == "-" {
				continue
			}
			diffValue(oldValue.Field(i), newValue.Field(i), joinPath(path, name), changes)
		}
	case reflect.Map:
		diffMap(oldValue, newValue, path, changes)
	case reflect.Slice, reflect.Array:
		if reflect.DeepEqual(oldValue.Interface(), newValue.Interface()) {
			return
		}
		appendChange(changes, ChangeKindChanged, path, formatValue(oldValue), formatValue(newValue))
	default:
		if reflect.DeepEqual(oldValue.Interface(), newValue.Interface()) {
			return
		}
		appendChange(changes, ChangeKindChanged, path, formatValue(oldValue), formatValue(newValue))
	}
}

func diffMap(oldMap, newMap reflect.Value, path string, changes *[]Change) {
	keySet := make(map[string]struct{})
	for _, key := range oldMap.MapKeys() {
		keySet[key.String()] = struct{}{}
	}
	for _, key := range newMap.MapKeys() {
		keySet[key.String()] = struct{}{}
	}
	keys := make([]string, 0, len(keySet))
	for key := range keySet {
		keys = append(keys, key)
	}
	sort.Strings(keys)

	for _, key := range keys {
		keyValue := reflect.ValueOf(key).Convert(oldMap.Type().Key())
		oldElem := oldMap.MapIndex(keyValue)
		newElem := newMap.MapIndex(keyValue)
		childPath := joinPath(path, key)
		switch {
		case !oldElem.IsValid():
			appendChange(changes, ChangeKindAdded, childPath, "", formatValue(newElem))
		case !newElem.IsValid():
			appendChange(changes, ChangeKindRemoved, childPath, formatValue(oldElem), "")
		default:
			diffValue(oldElem, newElem, childPath, changes)
		}
	}
}

func appendChange(changes *[]Change, kind, path, before, after string) {
	var summary string
	switch kind {
	case ChangeKindAdded:
		if after == "" {
			summary = "add " + path
		} else {
			summary = fmt.Sprintf("add %s: %s", path, after)
		}
	case ChangeKindRemoved:
		if before == "" {
			summary = "remove " + path
		} else {
			summary = fmt.Sprintf("remove %s: %s", path, before)
		}
	default:
		summary = fmt.Sprintf("%s: %s -> %s", path, before, after)
	}
	*changes = append(*changes, Change{
		Kind:    kind,
		Path:    path,
		Summary: summary,
		Before:  before,
		After:   after,
	})
}

func joinPath(parent, child string) string {
	if parent == "" {
		return child
	}
	return parent + "." + child
}

func yamlFieldName(field *reflect.StructField) string {
	tag := field.Tag.Get("yaml")
	if comma := strings.IndexByte(tag, ','); comma >= 0 {
		tag = tag[:comma]
	}
	if tag == "" {
		return strings.ToLower(field.Name)
	}
	return tag
}

func formatValue(value reflect.Value) string {
	if !value.IsValid() {
		return ""
	}
	switch value.Kind() {
	case reflect.String:
		return value.String()
	case reflect.Bool:
		return strconv.FormatBool(value.Bool())
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return strconv.FormatInt(value.Int(), 10)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return strconv.FormatUint(value.Uint(), 10)
	case reflect.Float32, reflect.Float64:
		return strconv.FormatFloat(value.Float(), 'g', -1, 64)
	case reflect.Slice, reflect.Array:
		if value.Kind() == reflect.Slice && value.IsNil() {
			return "[]"
		}
		data, err := json.Marshal(value.Interface())
		if err != nil {
			return fmt.Sprint(value.Interface())
		}
		return string(data)
	case reflect.Map:
		if value.IsNil() {
			return "{}"
		}
		data, err := json.Marshal(value.Interface())
		if err != nil {
			return fmt.Sprint(value.Interface())
		}
		return string(data)
	case reflect.Struct:
		if value.Type() == egressPolicyType {
			return formatEgress(value.Interface().(EgressPolicy))
		}
		data, err := json.Marshal(value.Interface())
		if err != nil {
			return fmt.Sprint(value.Interface())
		}
		return string(data)
	default:
		return fmt.Sprint(value.Interface())
	}
}

func formatEgress(e EgressPolicy) string {
	switch e.Mode {
	case "", EgressModeDeny:
		return string(EgressModeDeny)
	case EgressModeAllow:
		return string(EgressModeAllow)
	case EgressModeAllowlist:
		if len(e.Allowed) == 0 {
			return "[]"
		}
		data, err := json.Marshal(e.Allowed)
		if err != nil {
			return fmt.Sprint(e.Allowed)
		}
		return string(data)
	default:
		return string(e.Mode)
	}
}
