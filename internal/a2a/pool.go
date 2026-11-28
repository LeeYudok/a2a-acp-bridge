package a2a

import (
	"crypto/subtle"
	"net/http"
	"os"
	"strings"
)

// poolActor maps the operator's configured bearer credential to the user role.
func poolActor(r *http.Request) string {
	return operatorActor(r, "A2A_POOL_WRITE_TOKEN")
}

func operatorActor(r *http.Request, envKey string) string {
	key := os.Getenv(envKey)
	value, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if ok && key != "" && subtle.ConstantTimeCompare([]byte(key), []byte(value)) == 1 {
		return "user"
	}
	return ""
}
