// Package share holds the access model of the workspace files: the access
// entry a grant stores, the claims of the acting user the permission filter
// runs on, and the filter itself.
//
// The model is the house one: every record carries a metadata.access array
// of {type, id} entries, the type one of the nine permission codes — OR/OW/OD
// for the user tier, GR/GW/GD for the group tier, XR/XW/XD for the other
// tier — and the id the user, the group, or "*" for public. The codes are
// the pkg/perm ones, and the filter matches them the way every house service
// matches a grant.
package share

import (
	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/averios-gmbh/magma/pkg/perm"
)

// Access is one grant entry of a record's access array: the permission code
// and the id it names — a user, a group, or "*" for public.
type Access struct {
	Type string `json:"type" bson:"type" mapstructure:"type"`
	Id   string `json:"id" bson:"id" mapstructure:"id"`
}

// Claims is the acting user the permission filter runs on: the user id, the
// tenant ids and the group ids the grants are matched against.
type Claims interface {
	GetUserId() string
	GetTenantIds() []string
	GetGroupIds() []string
	GetGroup() string
	GetTenantId() string
}

// MetadataPermissionFilter builds the mongo filter that matches the records
// the claims hold val on: an access entry on the record itself — the user
// tier by the user id, the group tier by one of the group ids, the other
// tier by the public id — within the claims' tenants.
func MetadataPermissionFilter(claims Claims, val perm.Permissions) bson.D {
	var result bson.A
	if claims.GetUserId() != "" {
		for _, i := range perm.EncodeOwnerPerm(val) {
			result = append(result, bson.M{"metadata.access": bson.M{"$elemMatch": bson.M{"id": claims.GetUserId(), "type": i}}})
		}
	}
	for _, i := range perm.EncodeGroupPerm(val) {
		result = append(result, bson.M{"metadata.access": bson.M{"$elemMatch": bson.M{"type": i, "id": bson.M{"$in": claims.GetGroupIds()}}}})
	}
	for _, i := range perm.EncodeOtherPerm(val) {
		result = append(result, bson.M{"metadata.access": bson.M{"$elemMatch": bson.M{"id": "*", "type": i}}})
	}
	return bson.D{{"metadata.tenant_id", bson.M{"$in": claims.GetTenantIds()}}, {"$or", result}}
}
