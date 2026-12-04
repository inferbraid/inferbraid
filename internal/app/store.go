package app

import (
	"context"
	"strings"

	"github.com/inferbraid/inferbraid/internal/control/store/mysql"
	"github.com/inferbraid/inferbraid/internal/control/store/postgres"
	"github.com/inferbraid/inferbraid/internal/control/store/sqlite"
	storeapi "github.com/inferbraid/inferbraid/sdk/go/store"
)

func openControlStore(ctx context.Context, dsn string) (storeapi.Store, error) {
	switch {
	case strings.HasPrefix(dsn, "postgres://"), strings.HasPrefix(dsn, "postgresql://"):
		return postgres.OpenWithOptions(ctx, dsn, postgres.Options{})
	case strings.HasPrefix(dsn, "mysql://"):
		return mysql.OpenWithOptions(ctx, strings.TrimPrefix(dsn, "mysql://"), mysql.Options{})
	default:
		path, err := sqlite.ParsePath(dsn)
		if err != nil {
			return nil, err
		}
		st, err := sqlite.Open(path)
		if err != nil {
			return nil, err
		}
		return st, nil
	}
}
