package perm

import (
	"go.mongodb.org/mongo-driver/v2/bson"
)

func PermFilter(user string, group string, userPerm, groupPerm, otherPerm Permissions) bson.M {
	filterPart1 := bson.M{"system.namespace": bson.M{"$in": GetNamespaces(user, group)}}
	if IsAdmin(user, group) {
		return filterPart1
	}
	return bson.M{"$and": []bson.M{
		{"$or": []bson.M{
			filterPart1,
		}},
		{"$or": []bson.M{
			{"system.owner": user, "system.perm": bson.M{"$bitsAllSet": userPerm}},
			{"system.group": group, "system.perm": bson.M{"$bitsAllSet": groupPerm}},
			{"system.perm": bson.M{"$bitsAllSet": otherPerm}},
		}},
	}}
}

func HasReadPermission(user string, group string) bson.M {
	return PermFilter(user, group, OwnerReadPerm, GroupReadPerm, OtherReadPerm)
}

func HasWritePermission(user string, group string) bson.M {
	return PermFilter(user, group, OwnerWritePerm, GroupWritePerm, OtherWritePerm)
}

func HasDeletePermission(user string, group string) bson.M {
	return PermFilter(user, group, OwnerDeletePerm, GroupDeletePerm, OtherDeletePerm)
}
