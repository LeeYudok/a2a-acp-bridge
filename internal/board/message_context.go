package board

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
)

type messageRequestKey struct{}

// WithMessageRequestKey binds board sends to a server-generated, session-scoped request key.
func WithMessageRequestKey(ctx context.Context, key string) context.Context {
	return context.WithValue(ctx, messageRequestKey{}, key)
}

func requestedMessageID(ctx context.Context) string {
	key, _ := ctx.Value(messageRequestKey{}).(string)
	if key == "" {
		return ""
	}
	hash := sha256.Sum256([]byte(key))
	return "msg-" + hex.EncodeToString(hash[:16])
}
