package perm

import (
	"strings"

	"github.com/gin-gonic/gin"
)

type GetClaimsFc = func(c *gin.Context) Claims

type User string

func (u User) String() string {
	return string(u)
}

type Group string
type Groups []Group

func (g Groups) AsStringSlice() []string {
	result := make([]string, len(g))
	for i, j := range g {
		result[i] = string(j)
	}
	return result
}
func (g Groups) String() string {
	return strings.Join(g.AsStringSlice(), ",")
}

func (g Group) String() string {
	return string(g)
}

type Claims interface {
	GetUser() User
	GetGroups() Groups
	GetPrimaryGroup() Group
}

type StandardClaims struct {
	User   string
	Groups string
}

func (c StandardClaims) GetUser() User {
	return User(c.User)
}

func (c StandardClaims) GetGroups() Groups {
	return mapGroups(strings.Split(c.Groups, ","))
}

func (c StandardClaims) GetPrimaryGroup() Group {
	groups := c.GetGroups()
	if len(groups) == 0 {
		return ""
	}
	return groups[0]
}

func mapGroups[T string](val []T) Groups {
	r := make(Groups, len(val))
	for i, j := range val {
		r[i] = Group(j)
	}
	return r
}

func GroupsAsString(gs []Group) string {
	result := make([]string, len(gs))
	for i, g := range gs {
		result[i] = string(g)
	}
	return strings.Join(result, ",")
}
