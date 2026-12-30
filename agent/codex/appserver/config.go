package appserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// Codex's configuration Remote: the effective layered configuration, the two
// writers that change the user's own config.toml, and the admin requirements
// beside them.
//
// The client keeps no opinion about a configuration key. A caller reads the
// keys it owns (approval_policy, sandbox_mode, default_permissions) out of the
// raw document, and the requirements answer is handed back in Codex's own
// vocabulary: mapping a deployment's policy onto a neutral permission refusal
// belongs to the session layer.

// ConfigEdit is one path-addressed write in a config batch.
type ConfigEdit struct {
	// KeyPath is a dotted path into config.toml, e.g. "approval_policy" or
	// "apps.google_drive.default_tools_approval_mode".
	KeyPath string `json:"keyPath"`
	// Value is the value to write.
	Value any `json:"value"`
	// MergeStrategy is Codex's own: "replace" or "upsert".
	MergeStrategy string `json:"mergeStrategy,omitempty"`
}

// ConfigRead is the answer of config/read: the effective configuration after
// layering, kept raw.
type ConfigRead struct {
	Config map[string]json.RawMessage `json:"config"`
}

// ConfigRequirements is the answer of configRequirements/read: the admin
// constraints a managed requirements.toml or MDM puts on this home. A nil
// answer means no requirements are configured.
type ConfigRequirements struct {
	// AllowedApprovalPolicies is the allowed set for approval_policy; absent
	// means unconstrained.
	AllowedApprovalPolicies []string `json:"allowedApprovalPolicies,omitempty"`
	// AllowedSandboxModes is the allowed set for sandbox modes; absent means
	// unconstrained.
	AllowedSandboxModes []string `json:"allowedSandboxModes,omitempty"`
}

// ConfigRead fetches the effective configuration. includeLayers asks for the
// per-layer detail (which file set each value); a caller that only wants the
// effective values passes false.
func (c *Client) ConfigRead(ctx context.Context, includeLayers bool) (ConfigRead, error) {
	raw, err := c.request(ctx, "config/read", map[string]any{"includeLayers": includeLayers})
	if err != nil {
		return ConfigRead{}, err
	}
	var read ConfigRead
	if err := json.Unmarshal(raw, &read); err != nil {
		return ConfigRead{}, fmt.Errorf("codex config/read answer: %w", err)
	}
	if read.Config == nil {
		read.Config = map[string]json.RawMessage{}
	}
	return read, nil
}

// ConfigBatchWrite applies several configuration edits to the user's
// config.toml atomically. Codex refuses an edit a managed requirement forbids,
// and refuses a write that names an outdated document version.
func (c *Client) ConfigBatchWrite(ctx context.Context, edits []ConfigEdit) error {
	if len(edits) == 0 {
		return fmt.Errorf("codex config/batchWrite needs at least one edit")
	}
	_, err := c.request(ctx, "config/batchWrite", map[string]any{"edits": edits})
	return err
}

// ConfigValueWrite writes one configuration key to the user's config.toml.
func (c *Client) ConfigValueWrite(ctx context.Context, keyPath string, value any, mergeStrategy string) error {
	if strings.TrimSpace(keyPath) == "" {
		return fmt.Errorf("codex config/value/write needs a key path")
	}
	params := map[string]any{"keyPath": keyPath, "value": value}
	if strings.TrimSpace(mergeStrategy) != "" {
		params["mergeStrategy"] = mergeStrategy
	}
	_, err := c.request(ctx, "config/value/write", params)
	return err
}

// ConfigRequirementsRead fetches the admin requirements for this home. A nil
// result means the server answered that no requirements are configured.
func (c *Client) ConfigRequirementsRead(ctx context.Context) (*ConfigRequirements, error) {
	raw, err := c.request(ctx, "configRequirements/read", map[string]any{})
	if err != nil {
		return nil, err
	}
	var answer struct {
		Requirements *ConfigRequirements `json:"requirements"`
	}
	if err := json.Unmarshal(raw, &answer); err != nil {
		return nil, fmt.Errorf("codex configRequirements/read answer: %w", err)
	}
	return answer.Requirements, nil
}

// ConfigErrorCode reads the machine code Codex puts on a configuration
// refusal. Codex reports configuration refusals with that code both as the
// JSON-RPC error's structured data and inside the message; the structured
// place is preferred, and a refusal that carries no code answers "" so a
// caller classifies it as the neutral refusal rather than guessing.
func ConfigErrorCode(err error) string {
	if err == nil {
		return ""
	}
	var rpcErr *RPCError
	if !errors.As(err, &rpcErr) {
		return ""
	}
	if len(rpcErr.Data) > 0 {
		var data struct {
			Code   string `json:"code"`
			Reason string `json:"reason"`
		}
		if json.Unmarshal(rpcErr.Data, &data) == nil {
			if code := strings.TrimSpace(data.Code); code != "" {
				return code
			}
			if reason := strings.TrimSpace(data.Reason); reason != "" {
				return reason
			}
		}
		var plain string
		if json.Unmarshal(rpcErr.Data, &plain) == nil {
			plain = strings.TrimSpace(plain)
			if plain == "configVersionConflict" || plain == "configRequirementReadonly" {
				return plain
			}
		}
	}
	return ""
}

// ConfigConflictCode and ConfigReadonlyCode are the two configuration refusals
// a caller acts on: a version conflict is re-read and re-applied, a
// requirement-pinned key cannot be changed at all.
const (
	ConfigConflictCode = "configVersionConflict"
	ConfigReadonlyCode = "configRequirementReadonly"
)

// IsConfigConflict reports whether a write was refused because the document
// moved since it was read.
func IsConfigConflict(err error) bool {
	return ConfigErrorCode(err) == ConfigConflictCode
}

// IsConfigReadonly reports whether a write was refused because a managed
// requirement pins the key.
func IsConfigReadonly(err error) bool {
	return ConfigErrorCode(err) == ConfigReadonlyCode
}
