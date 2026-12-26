package neorouter

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/net/idna"
)

// ProviderID names NeoRouter among an app's AI providers.
const ProviderID = "neorouter"

// Environment names of the connection an operator set up for the whole server.
const (
	EnvBaseURL = "NEOROUTER_BASE_URL"
	EnvAPIKey  = "NEOROUTER_API_KEY"
	EnvRoles   = "NEOROUTER_ROLES"

	// envNoRoles stands for no role at all: an unset variable means every one.
	envNoRoles = "none"
)

// Whose connection it is.
const (
	ScopeServer = "server"
	ScopeUser   = "user"
)

// Kinds of work as NeoRouter names them, in ?type= and as OAuth scopes.
const (
	KindChat          = "chat"
	KindTranscription = "transcription"
	KindSpeech        = "speech"
	KindLive          = "live"
	KindEmbedding     = "embedding"
	KindImage         = "image"
	KindSearch        = "search"
	KindSandbox       = "sandbox"
	// KindDecision are System One decision models. NeoRouter lists them among
	// the moderation models; the safety classifiers there do not count.
	KindDecision = "moderation"
)

// Role is a kind of work an app can send through a NeoRouter, under the app's
// own name for it.
type Role struct{ Name, Kind string }

// Roles are all of an app's roles, in the order it shows them.
type Roles []Role

// Names lists every role.
func (r Roles) Names() []string {
	names := make([]string, len(r))
	for i, role := range r {
		names[i] = role.Name
	}
	return names
}

// Pick keeps the known ones of names, in the app's order.
func (r Roles) Pick(names []string) []string {
	wanted := map[string]bool{}
	for _, name := range names {
		wanted[strings.TrimSpace(name)] = true
	}
	out := []string{}
	for _, role := range r {
		if wanted[role.Name] {
			out = append(out, role.Name)
		}
	}
	return out
}

func (r Roles) scopes() string {
	kinds := make([]string, len(r))
	for i, role := range r {
		kinds[i] = role.Kind
	}
	return strings.Join(kinds, " ")
}

// Connection is a NeoRouter an app works through.
type Connection struct {
	Scope string
	// APIBase is the address of the API, ending in /v1.
	APIBase string
	APIKey  string
	// Roles are the names of the roles that go through this router.
	Roles []string
}

// Connect is the connection to a stored address, or nil when the address or
// key is unusable.
func Connect(scope, address, apiKey string, roles []string) *Connection {
	apiBase, apiKey := APIBase(address), strings.TrimSpace(apiKey)
	if apiBase == "" || apiKey == "" {
		return nil
	}
	return &Connection{Scope: scope, APIBase: apiBase, APIKey: apiKey, Roles: roles}
}

// HasRole reports whether role goes through this connection; nil has none.
func (c *Connection) HasRole(role string) bool {
	return c != nil && slices.Contains(c.Roles, role)
}

// Origin is the address without the API path, as people know it.
func (c *Connection) Origin() string { return strings.TrimSuffix(c.APIBase, "/v1") }

// Account identifies the router and key without telling them.
func (c *Connection) Account() string {
	sum := sha256.Sum256([]byte(c.APIBase + "\n" + c.APIKey))
	return hex.EncodeToString(sum[:])
}

// hostNames also takes names with an underscore, as containers have.
var hostNames = idna.New(idna.MapForLookup(), idna.StrictDomainName(false))

// APIBase turns "router.local:3333" or "https://router.example.com/app/" into
// the /v1 API base, or "" when it is not a usable http(s) address.
func APIBase(address string) string {
	raw := strings.TrimSpace(address)
	if raw == "" {
		return ""
	}
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" && u.Scheme != "https" || u.User != nil {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	} else if host, err = hostNames.ToASCII(host); err != nil || host == "" {
		return ""
	}
	if port := u.Port(); port != "" {
		number, err := strconv.ParseUint(port, 10, 16)
		if err != nil {
			return ""
		}
		if standard := map[string]uint64{"http": 80, "https": 443}; number != standard[u.Scheme] {
			host += ":" + strconv.FormatUint(number, 10)
		}
	}
	return u.Scheme + "://" + host + "/v1"
}

// FromEnv is the connection the operator set up for the whole server, or nil.
func FromEnv(getenv func(string) string, roles Roles) *Connection {
	active := roles.Names()
	if stored := getenv(EnvRoles); stored != "" {
		active = roles.Pick(strings.Split(stored, ","))
	}
	return Connect(ScopeServer, getenv(EnvBaseURL), getenv(EnvAPIKey), active)
}

// Env is how conn is kept in the environment; nil clears it.
func Env(conn *Connection) map[string]string {
	if conn == nil {
		return map[string]string{EnvBaseURL: "", EnvAPIKey: "", EnvRoles: ""}
	}
	return map[string]string{EnvBaseURL: conn.APIBase, EnvAPIKey: conn.APIKey, EnvRoles: RolesEnv(conn.Roles)}
}

// RolesEnv is the EnvRoles value for a list of role names.
func RolesEnv(names []string) string {
	if len(names) == 0 {
		return envNoRoles
	}
	return strings.Join(names, ",")
}

// ServerMail is the server connection as servicemail takes it. It is read at
// send time, so connecting or disconnecting applies at once.
func ServerMail(getenv func(string) string) func(context.Context) (baseURL, key string) {
	return func(context.Context) (string, string) {
		conn := FromEnv(getenv, nil)
		if conn == nil {
			return "", ""
		}
		return conn.APIBase, conn.APIKey
	}
}
