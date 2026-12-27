package sqlitedb

import (
	"context"
	"errors"
	"fmt"

	"connectrpc.com/connect"

	"github.com/tai-kun/motherbase/internal/principal"
)

func (s *Service) authorize(ctx context.Context, resource, action string) error {
	p, _ := principal.FromContext(ctx)
	if err := principal.Authorize(p, s.authz, resource, action); err != nil {
		return mapAuthError(err, resource, action)
	}
	return nil
}

func mapAuthError(err error, resource, action string) error {
	if errors.Is(err, principal.ErrUnauthenticated) {
		return connect.NewError(connect.CodeUnauthenticated, principal.ErrUnauthenticated)
	}
	return connect.NewError(connect.CodePermissionDenied, fmt.Errorf("%w: %s on %s", principal.ErrForbidden, action, resource))
}

func requireHuman(ctx context.Context) error {
	p, _ := principal.FromContext(ctx)
	if !p.IsAuthenticated() {
		return connect.NewError(connect.CodeUnauthenticated, principal.ErrUnauthenticated)
	}
	if !p.IsHuman() {
		return connect.NewError(connect.CodePermissionDenied, fmt.Errorf("%w: human principal required", principal.ErrForbidden))
	}
	return nil
}

func requireAdminHuman(ctx context.Context) error {
	p, _ := principal.FromContext(ctx)
	if !p.IsAuthenticated() {
		return connect.NewError(connect.CodeUnauthenticated, principal.ErrUnauthenticated)
	}
	if !p.IsHuman() || !p.IsAdmin() {
		return connect.NewError(connect.CodePermissionDenied, fmt.Errorf("%w: admin human principal required", principal.ErrForbidden))
	}
	return nil
}

func closedError() error {
	return connect.NewError(connect.CodeFailedPrecondition, errors.New("sqlitedb: service is closed"))
}

func notFoundError(name string) error {
	return connect.NewError(connect.CodeNotFound, fmt.Errorf("sqlitedb: database %q not found", name))
}

func invalidArgumentError(err error) error {
	return connect.NewError(connect.CodeInvalidArgument, err)
}

func internalError(err error) error {
	return connect.NewError(connect.CodeInternal, fmt.Errorf("sqlitedb: %w", err))
}

func sqlError(err error) error {
	switch {
	case errors.Is(err, context.Canceled):
		return connect.NewError(connect.CodeCanceled, err)
	case errors.Is(err, context.DeadlineExceeded):
		return connect.NewError(connect.CodeDeadlineExceeded, err)
	default:
		return connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("sqlitedb: %w", err))
	}
}
