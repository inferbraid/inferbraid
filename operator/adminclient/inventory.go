package adminclient

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
)

// ReleaseInventory describes all drafts registered to the current writer.
// Preserve the server's wire representation when echoing the writer epoch.
type ReleaseInventory struct {
	WriterGeneration json.RawMessage             `json:"writerGeneration"`
	BaseRevision     string                      `json:"baseRevision"`
	Objects          []adminv1.ResourceSelection `json:"objects"`
}

type InventoryChange struct {
	WriterGeneration json.RawMessage             `json:"writerGeneration"`
	Removed          []adminv1.ResourceSelection `json:"removed"`
}

type InventoryReleaseRequest struct {
	adminv1.ReleaseRequest
	Inventory InventoryChange `json:"inventory"`
}

func (c *Client) GetReleaseInventory(ctx context.Context, group string) (ReleaseInventory, error) {
	var result struct {
		WriterGeneration json.RawMessage             `json:"writerGeneration"`
		BaseRevision     *string                     `json:"baseRevision"`
		Objects          []adminv1.ResourceSelection `json:"objects"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/admin/v1/release-inventory?releaseGroup="+url.QueryEscape(group), "", nil, &result); err != nil {
		return ReleaseInventory{}, err
	}
	var epoch json.Number
	if err := json.Unmarshal(result.WriterGeneration, &epoch); err != nil {
		return ReleaseInventory{}, fmt.Errorf("decode writer generation: %w", err)
	}
	generation, err := strconv.ParseUint(epoch.String(), 10, 64)
	if err != nil || generation == 0 || result.BaseRevision == nil || result.Objects == nil {
		return ReleaseInventory{}, fmt.Errorf("incomplete release inventory")
	}
	return ReleaseInventory{WriterGeneration: result.WriterGeneration, BaseRevision: *result.BaseRevision, Objects: result.Objects}, nil
}

func (c *Client) GetReleaseByRequest(ctx context.Context, group, id string) (adminv1.Release, error) {
	var result adminv1.Release
	query := url.Values{"releaseGroup": {group}, "requestId": {id}}
	err := c.doJSON(ctx, http.MethodGet, "/admin/v1/release-requests?"+query.Encode(), "", nil, &result)
	return result, err
}

func (c *Client) CreateInventoryRelease(ctx context.Context, in InventoryReleaseRequest) (adminv1.Release, error) {
	var result adminv1.Release
	err := c.doJSON(ctx, http.MethodPost, "/admin/v1/releases", "", in, &result)
	return result, err
}
