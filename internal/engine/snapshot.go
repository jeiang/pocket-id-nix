package engine

import (
	"context"
	"fmt"
	"slices"

	"github.com/jeiang/pocket-id-nix/internal/pidapi"
)

// Managed kinds, in the order they are created.
const (
	Groups  = "groups"
	Clients = "clients"
)

// Kinds lists the managed kinds in creation order.
var Kinds = []string{Groups, Clients}

// clientScalars are the client fields compared and sent as given.
var clientScalars = []string{
	"name", "notes", "disabled", "backchannelLogoutURL", "isPublic", "pkceEnabled",
	"requiresReauthentication", "requiresPushedAuthorizationRequests", "skipConsent",
	"deviceCodeEnabled", "tokenSigningAlg", "claimMappingPolicyId",
	"launchURL", "isGroupRestricted", "accessTokenDurationMinutes", "refreshTokenDurationMinutes",
}

// clientLists are client string lists whose order does not matter.
var clientLists = []string{"callbackURLs", "logoutCallbackURLs", "allowedUserGroups"}

// LiveObj is one object read from the server.
type LiveObj struct {
	ID  string
	Key string // group name or client ID
	// View is the object in desired-state shape (groups referenced by name).
	View Doc
	// Hash covers View and the client's secret IDs, so server-maintained
	// fields (last used, user counts) do not stale a plan.
	Hash string
	// Protected objects are never deleted: LDAP groups while LDAP is on, and
	// clients registered through a metadata document.
	Protected bool
	Secrets   []string // client secret IDs
	// ActiveSecrets counts the client secrets that have not expired.
	ActiveSecrets int
}

// Snapshot is the live state of every managed kind.
type Snapshot struct {
	Objects map[string][]*LiveObj
}

// Fetch reads every managed kind from the server.
func Fetch(ctx context.Context, c *pidapi.Client) (*Snapshot, error) {
	s := &Snapshot{Objects: map[string][]*LiveObj{}}
	var config []Doc
	if err := c.Do(ctx, "GET", "/admin/application-configuration", nil, &config); err != nil {
		return nil, fmt.Errorf("read configuration: %w", err)
	}
	ldap := slices.ContainsFunc(config, func(v Doc) bool { return v["key"] == "ldapEnabled" && v["value"] == "true" })
	groups, err := c.List(ctx, "/admin/user-groups")
	if err != nil {
		return nil, fmt.Errorf("read groups: %w", err)
	}
	for _, g := range groups {
		s.Objects[Groups] = append(s.Objects[Groups], liveGroup(g, ldap))
	}
	clients, err := c.List(ctx, "/admin/clients")
	if err != nil {
		return nil, fmt.Errorf("read clients: %w", err)
	}
	for _, cl := range clients {
		s.Objects[Clients] = append(s.Objects[Clients], liveClient(cl))
	}
	return s, nil
}

// liveGroup reads a group. With LDAP on, Pocket ID refuses to change or
// delete groups synced from LDAP, so those are protected.
func liveGroup(raw Doc, ldap bool) *LiveObj {
	claims := Doc{}
	l, _ := raw["customClaims"].([]any)
	for _, e := range l {
		m, _ := e.(map[string]any)
		claims[str(m["key"])] = m["value"]
	}
	view := Doc{"name": raw["name"], "friendlyName": raw["friendlyName"], "customClaims": claims}
	return &LiveObj{
		ID: str(raw["id"]), Key: str(raw["name"]), View: view, Hash: hashOf(view),
		Protected: ldap && raw["ldapId"] != nil,
	}
}

func liveClient(raw Doc) *LiveObj {
	view := Doc{"id": raw["id"]}
	for _, f := range clientScalars {
		view[f] = raw[f]
	}
	view["callbackURLs"] = sortedList(raw["callbackURLs"])
	view["logoutCallbackURLs"] = sortedList(raw["logoutCallbackURLs"])
	var groups []string
	gl, _ := raw["allowedUserGroups"].([]any)
	for _, g := range gl {
		m, _ := g.(map[string]any)
		groups = append(groups, str(m["name"]))
	}
	slices.Sort(groups)
	view["allowedUserGroups"] = anyList(groups)
	creds, _ := raw["credentials"].(map[string]any)
	fed, _ := creds["federatedIdentities"].([]any)
	if fed == nil {
		fed = []any{}
	}
	view["credentials"] = Doc{"federatedIdentities": fed}
	var secrets []string
	active := 0
	sl, _ := creds["secrets"].([]any)
	for _, e := range sl {
		m, _ := e.(map[string]any)
		secrets = append(secrets, str(m["id"]))
		if boolOf(m["isActive"]) {
			active++
		}
	}
	return &LiveObj{
		ID: str(raw["id"]), Key: str(raw["id"]), View: view,
		Hash:          hashOf(Doc{"view": view, "secrets": secrets}),
		Protected:     str(raw["clientType"]) == "cimd",
		Secrets:       secrets,
		ActiveSecrets: active,
	}
}

// find returns the live objects of kind with key.
func (s *Snapshot) find(kind, key string) []*LiveObj {
	var out []*LiveObj
	for _, o := range s.Objects[kind] {
		if o.Key == key {
			out = append(out, o)
		}
	}
	return out
}

func (s *Snapshot) byID(kind, id string) *LiveObj {
	for _, o := range s.Objects[kind] {
		if o.ID == id {
			return o
		}
	}
	return nil
}
