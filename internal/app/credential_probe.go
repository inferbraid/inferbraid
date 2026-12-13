package app

import (
	"context"

	"github.com/inferbraid/inferbraid/internal/control/admin"
	"github.com/inferbraid/inferbraid/internal/control/credentials"
)

type credentialVersionOpener struct {
	store *credentials.Store
}

func (c credentialVersionOpener) OpenVersion(
	ctx context.Context,
	versionID string,
) (admin.OpenedCredential, error) {
	return c.store.OpenVersion(ctx, versionID)
}
