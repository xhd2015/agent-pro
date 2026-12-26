package web

import (
	"context"
	"fmt"
	"strings"
)

// PluginInventoryEntry is one current Cordis Loader entry the DSH web host
// exposes through pluginInventory/list.
type PluginInventoryEntry struct {
	EntryID    string `json:"entryId"`
	ModuleName string `json:"moduleName"`
	Enabled    bool   `json:"enabled"`
	FiberPhase string `json:"fiberPhase"`
	Diagnostic string `json:"diagnostic,omitempty"`
}

// PluginInventorySnapshot is the point-in-time plugin inventory the DSH web
// host serves to trusted clients.
type PluginInventorySnapshot struct {
	Entries []PluginInventoryEntry `json:"entries"`
}

// PluginInventory reads the host's current Loader entries. The DSH web profile
// ships pluginInventory/list in its web-app bundle; an older or different host
// can refuse the RPC, which callers treat as "cannot tell".
func (c Client) PluginInventory(ctx context.Context) (PluginInventorySnapshot, error) {
	var value PluginInventorySnapshot
	if err := c.rpc(ctx, "pluginInventory/list", map[string]any{}, &value); err != nil {
		return PluginInventorySnapshot{}, err
	}
	return value, nil
}

// ForkSideChat asks the DSH sidechat host service to fork a side conversation
// from sessionID. titlePrefix is optional; an empty value keeps the host's
// default title. The host selects the cut and returns the child session ID.
func (c Client) ForkSideChat(ctx context.Context, sessionID, titlePrefix string) (string, error) {
	source := strings.TrimSpace(sessionID)
	if source == "" {
		return "", fmt.Errorf("DSH sidechat fork requires a source session ID")
	}
	request := map[string]any{"sessionId": source}
	if prefix := strings.TrimSpace(titlePrefix); prefix != "" {
		request["titlePrefix"] = prefix
	}
	var value struct {
		SessionID string `json:"sessionId"`
	}
	if err := c.rpc(ctx, "sidechat/fork", map[string]any{"request": request}, &value); err != nil {
		return "", err
	}
	if strings.TrimSpace(value.SessionID) == "" {
		return "", fmt.Errorf("DSH sidechat/fork returned no session ID")
	}
	return value.SessionID, nil
}
