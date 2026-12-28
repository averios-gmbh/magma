package filemeta

import (
	"github.com/averios-gmbh/magma/internal/share"
)

// ActorClaims adapts the resolved acting user to the house claims interface
// the permission filters run on. The service authenticates through the
// bearer token or runs open — the user is the user_id of the request — and
// it carries no groups until group infrastructure exists, so a G entry never
// matches yet; the codes are stored and honoured by the filter the moment
// groups arrive. The tenant is the fixed one every record carries.
type ActorClaims struct {
	User   string
	Groups []string
}

var _ share.Claims = (*ActorClaims)(nil)

// NewActorClaims builds the claims of the acting user. The groups stay empty:
// the service has no group source — not a config, not a header — and a claim
// it cannot ground would grant access nobody earned.
func NewActorClaims(user string) *ActorClaims {
	return &ActorClaims{User: user}
}

// WithGroups sets the group ids of the actor, the G-tier matches run on.
func (c *ActorClaims) WithGroups(groups []string) *ActorClaims {
	c.Groups = groups
	return c
}

func (c *ActorClaims) GetUserId() string { return c.User }

func (c *ActorClaims) GetTenantIds() []string { return []string{TenantID} }

func (c *ActorClaims) GetTenantId() string { return TenantID }

// GetGroupIds never returns nil: the house filter feeds it into an $in, and
// an $in needs an array — the empty one matches no group, which is the truth
// of a service without groups.
func (c *ActorClaims) GetGroupIds() []string {
	out := make([]string, 0, len(c.Groups))
	return append(out, c.Groups...)
}

func (c *ActorClaims) GetGroup() string {
	if len(c.Groups) > 0 {
		return c.Groups[0]
	}
	return c.User
}
