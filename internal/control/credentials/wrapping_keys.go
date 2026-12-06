package credentials

import (
	"context"
	"encoding/json"
	"fmt"

	storeapi "github.com/inferbraid/inferbraid/sdk/go/store"
)

// VerifyStoredWrappingKeys checks the immutable versions, including versions
// whose Admin metadata was deleted. A nil provider requires an empty store.
func VerifyStoredWrappingKeys(ctx context.Context, store storeapi.Lister, keys KeyProvider) error {
	objects, err := store.List(ctx, storeapi.ListFilter{
		Namespace: "_system", Kind: encryptedVersionObjectKind,
	})
	if err != nil {
		return fmt.Errorf("credentials: list stored versions: %w", err)
	}
	for _, obj := range objects {
		if err := ctx.Err(); err != nil {
			return err
		}
		if keys == nil {
			return ErrKeyUnavailable
		}
		var version storedVersion
		if err := json.Unmarshal(obj.Payload, &version); err != nil {
			return fmt.Errorf("credentials: decode encrypted version: %w", err)
		}
		// The AES-GCM envelope requires 12-byte nonces. Reject malformed
		// persisted envelopes before passing them to cipher.AEAD.Open.
		if len(version.Envelope.WrapNonce) != 12 || len(version.Envelope.DataNonce) != 12 {
			return ErrKeyUnavailable
		}
		material, err := open(ctx, keys, version.Scope, version.VersionID, version.Envelope)
		if err != nil {
			return err
		}
		clear(material)
	}
	return nil
}
