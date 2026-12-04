package openaichat

import "github.com/inferbraid/inferbraid/internal/plugins/builtin/protocol"

// Operations returns the openai-chat delivery checklist.
func (Factory) Operations() protocol.AdapterDecl {
	return protocol.AdapterDecl{
		Name:    "openai-chat",
		Version: "builtin",
		Operations: []protocol.OperationDecl{
			{
				ID:            "openai.chat",
				Version:       "1",
				Roles:         []string{protocol.RoleEntry, protocol.RoleUpstream},
				Method:        "POST",
				Path:          "/v1/chat/completions",
				ContentTypes:  []string{"application/json"},
				StreamModes:   []string{"json", "sse"},
				Family:        "chat.v1",
				FamilyVersion: "1",
				Directions: []string{
					protocol.DirectionSameProtocol,
					protocol.DirectionEntryToFamily,
					protocol.DirectionFamilyToUpstream,
				},
				RequiredFeatures: []string{"messages"},
				OptionalFeatures: []string{"tools", "tool_stream", "sse", "multi_output"},
				StateScope:       "none",
				UsageSource:      "upstream_tokens",
				UsageFields:      []string{"prompt_tokens", "completion_tokens", "total_tokens"},
				Termination:      []string{"finish_reason", "error", "[DONE]"},
			},
			{
				ID:            "openai.models",
				Version:       "1",
				Roles:         []string{protocol.RoleEntry},
				Method:        "GET",
				Path:          "/v1/models",
				ContentTypes:  []string{"application/json"},
				StreamModes:   []string{"json"},
				Family:        "models.v1",
				FamilyVersion: "1",
				Directions:    []string{protocol.DirectionSameProtocol},
				StateScope:    "none",
				UsageSource:   "not_applicable",
				UsageFields:   nil,
				Termination:   []string{"json_complete"},
			},
		},
	}
}

func (i *instance) Operations() protocol.AdapterDecl {
	return Factory{}.Operations()
}
