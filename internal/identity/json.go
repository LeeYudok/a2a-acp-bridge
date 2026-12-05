package identity

import (
	"bytes"
	"encoding/json"
	"fmt"
)

// decodeObject rejects unknown, repeated and null fields, including name aliases.
func decodeObject(decoder *json.Decoder, fields map[string]any) error {
	opening, err := decoder.Token()
	if err != nil {
		return err
	}
	if opening != json.Delim('{') {
		return fmt.Errorf("expected a JSON object")
	}
	seen := make(map[string]bool, len(fields))
	for decoder.More() {
		name, err := decoder.Token()
		if err != nil {
			return err
		}
		field, ok := name.(string)
		if !ok || fields[field] == nil {
			return fmt.Errorf("unknown credential registry field")
		}
		if seen[field] {
			return fmt.Errorf("duplicate credential registry field %q", field)
		}
		seen[field] = true
		if err := decodeField(decoder, fields[field]); err != nil {
			return fmt.Errorf("read %s: %w", field, err)
		}
	}
	_, err = decoder.Token()
	return err
}

func decodeField(decoder *json.Decoder, target any) error {
	var raw json.RawMessage
	if err := decoder.Decode(&raw); err != nil {
		return err
	}
	if bytes.Equal(raw, []byte("null")) {
		return fmt.Errorf("field must not be null")
	}
	return json.Unmarshal(raw, target)
}
