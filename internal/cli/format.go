package cli

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"

	"connectrpc.com/connect"

	"github.com/tai-kun/motherbase/gen/go/motherbase/v1"
	"github.com/tai-kun/motherbase/internal/configspec"
)

var (
	errEmptyAPIURL = errors.New("API URL is required: pass --api-url or set MOTHERBASE_API_URL")
	errEmptyToken  = errors.New("token is required: pass --token or set MOTHERBASE_TOKEN")
)

type silentExit struct {
	code int
}

func (e silentExit) Error() string {
	return fmt.Sprintf("exit %d", e.code)
}

func writeError(w io.Writer, err error) {
	var validationErrs configspec.ValidationErrors
	if errors.As(err, &validationErrs) {
		for _, line := range strings.Split(validationErrs.Error(), "\n") {
			if line != "" {
				_, _ = fmt.Fprintf(w, "error: %s\n", line)
			}
		}
		return
	}
	var connectErr *connect.Error
	if errors.As(err, &connectErr) {
		if connectErr.Message() == "" {
			_, _ = fmt.Fprintf(w, "error: %s\n", connectErr.Error())
			return
		}
		_, _ = fmt.Fprintf(w, "error: %s: %s\n", connectErr.Code().String(), connectErr.Message())
		return
	}
	_, _ = fmt.Fprintf(w, "error: %s\n", err)
}

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	temp, err := os.CreateTemp(dir, ".motherbase-*")
	if err != nil {
		return fmt.Errorf("create temporary file in %s: %w", dir, err)
	}
	tempName := temp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tempName)
		}
	}()
	if _, err := temp.Write(data); err != nil {
		_ = temp.Close()
		return fmt.Errorf("write %s: %w", path, err)
	}
	if err := temp.Close(); err != nil {
		return fmt.Errorf("close %s: %w", path, err)
	}
	if err := os.Chmod(tempName, perm); err != nil {
		return fmt.Errorf("chmod %s: %w", path, err)
	}
	if err := os.Rename(tempName, path); err != nil {
		return fmt.Errorf("rename to %s: %w", path, err)
	}
	cleanup = false
	return nil
}

func writeTable(w io.Writer, headers []string, rows [][]string) error {
	writer := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	if _, err := fmt.Fprintln(writer, strings.Join(headers, "\t")); err != nil {
		return err
	}
	for _, row := range rows {
		cells := make([]string, len(row))
		for i, cell := range row {
			cells[i] = sanitizeCell(cell)
		}
		if _, err := fmt.Fprintln(writer, strings.Join(cells, "\t")); err != nil {
			return err
		}
	}
	return writer.Flush()
}

func sanitizeCell(value string) string {
	value = strings.ReplaceAll(value, "\t", " ")
	value = strings.ReplaceAll(value, "\r", " ")
	return strings.ReplaceAll(value, "\n", " ")
}

func shortDigest(digest string) string {
	if digest == "" {
		return "-"
	}
	trimmed := strings.TrimPrefix(digest, "sha256:")
	if len(trimmed) > 12 {
		return trimmed[:12]
	}
	return trimmed
}

func formatChange(change *motherbasev1.ConfigChange) string {
	marker := "~"
	switch change.GetKind() {
	case "add", "added":
		marker = "+"
	case "remove", "removed":
		marker = "-"
	}
	summary := strings.TrimSpace(change.GetSummary())
	path := change.GetPath()
	if summary == "" {
		summary = path
		if change.GetBefore() != "" || change.GetAfter() != "" {
			summary = fmt.Sprintf("%s: %s -> %s", path, change.GetBefore(), change.GetAfter())
		}
	} else if path != "" && !strings.Contains(summary, path) {
		summary = path + ": " + summary
	}
	return marker + " " + summary
}

func printChangesAndDiff(w io.Writer, changes []*motherbasev1.ConfigChange, diff string) int {
	for _, change := range changes {
		_, _ = fmt.Fprintln(w, formatChange(change))
	}
	if strings.TrimSpace(diff) != "" {
		_, _ = fmt.Fprint(w, diff)
		if !strings.HasSuffix(diff, "\n") {
			_, _ = fmt.Fprintln(w)
		}
	}
	if len(changes) == 0 && strings.TrimSpace(diff) == "" {
		_, _ = fmt.Fprintln(w, "no changes")
	}
	return len(changes)
}
