package adminv1

import (
	"encoding/json"
	"fmt"
)

type callerKeyWriteFields CallerKeyWrite

// MarshalJSON retains explicit empty values used to clear fields.
func (input CallerKeyWrite) MarshalJSON() ([]byte, error) {
	wire := struct {
		callerKeyWriteFields
		Subject        *string            `json:"subject,omitempty"`
		Description    *string            `json:"description,omitempty"`
		ExpiresAt      *string            `json:"expiresAt,omitempty"`
		AllowedModels  **[]string         `json:"allowedModels,omitempty"`
		AllowedEntries *[]string          `json:"allowedEntries,omitempty"`
		Attrs          *map[string]string `json:"attrs,omitempty"`
	}{callerKeyWriteFields: callerKeyWriteFields(input)}
	if input.Subject != "" || input.SubjectSet {
		wire.Subject = &input.Subject
	}
	if input.Description != "" || input.DescriptionSet {
		wire.Description = &input.Description
	}
	if input.ExpiresAt != "" || input.ExpiresAtSet {
		wire.ExpiresAt = &input.ExpiresAt
	}
	if input.AllowedModels != nil || input.AllowedModelsSet {
		models := input.AllowedModels
		if models != nil && *models == nil {
			empty := []string{}
			models = &empty
		}
		wire.AllowedModels = &models
	}
	if input.AllowedEntries != nil {
		wire.AllowedEntries = &input.AllowedEntries
	}
	if input.Attrs != nil {
		wire.Attrs = &input.Attrs
	}
	return json.Marshal(wire)
}

// UnmarshalJSON distinguishes omission from explicit empty strings and from
// the explicit null that clears a model restriction.
func (input *CallerKeyWrite) UnmarshalJSON(data []byte) error {
	var decoded callerKeyWriteFields
	wire := struct {
		*callerKeyWriteFields
		Subject       *string         `json:"subject"`
		Description   *string         `json:"description"`
		ExpiresAt     *string         `json:"expiresAt"`
		AllowedModels json.RawMessage `json:"allowedModels"`
	}{callerKeyWriteFields: &decoded}
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	if wire.Subject != nil {
		decoded.Subject, decoded.SubjectSet = *wire.Subject, true
	}
	if wire.Description != nil {
		decoded.Description, decoded.DescriptionSet = *wire.Description, true
	}
	if wire.ExpiresAt != nil {
		decoded.ExpiresAt, decoded.ExpiresAtSet = *wire.ExpiresAt, true
	}
	if wire.AllowedModels != nil {
		if err := json.Unmarshal(wire.AllowedModels, &decoded.AllowedModels); err != nil {
			return fmt.Errorf("decode allowedModels: %w", err)
		}
		decoded.AllowedModelsSet = true
	}
	*input = CallerKeyWrite(decoded)
	return nil
}
