package identity

import (
	"errors"
	"os"
	"time"
)

const (
	// CredentialsFileEnv points to the private JSON credential registry.
	CredentialsFileEnv = "A2A_AGENT_CREDENTIALS_FILE"
	// AgentTokenEnv holds the per-process bearer token for strict MCP and CLI auth.
	AgentTokenEnv = "A2A_AGENT_TOKEN"
)

// FromEnvironment authenticates a process when strict credentials are
// configured. A configured but invalid registry or token fails closed.
func FromEnvironment() (Principal, bool, error) {
	principal, _, strict, err := FromEnvironmentWithRegistry()
	return principal, strict, err
}

// FromEnvironmentWithRegistry authenticates a process and returns the loaded registry snapshot.
func FromEnvironmentWithRegistry() (Principal, *Registry, bool, error) {
	path, strict := os.LookupEnv(CredentialsFileEnv)
	if !strict {
		return Principal{}, nil, false, nil
	}
	if path == "" {
		return Principal{}, nil, true, errors.New("strict credentials file path is empty")
	}
	token := os.Getenv(AgentTokenEnv)
	registry, err := LoadFile(path)
	if err != nil {
		return Principal{}, nil, true, errors.New("strict credentials registry is unavailable")
	}
	principal, ok := registry.Authenticate(token, time.Now())
	if !ok {
		return Principal{}, nil, true, errors.New("strict process credentials are invalid or expired")
	}
	return principal, registry, true, nil
}
