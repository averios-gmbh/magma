package perm

import (
	"fmt"

	"go.mongodb.org/mongo-driver/v2/bson"
)

type Permissions = uint32

const (
	OwnerReadPerm      = Permissions(0x100)
	OwnerWritePerm     = Permissions(0x200)
	OwnerDeletePerm    = Permissions(0x400)
	OwnerExecutePerm   = Permissions(0x800)
	OwnerReadWritePerm = OwnerReadPerm | OwnerWritePerm
	OwnerAllPerm       = OwnerReadWritePerm | OwnerDeletePerm | OwnerExecutePerm

	GroupReadPerm      = Permissions(0x010)
	GroupWritePerm     = Permissions(0x020)
	GroupDeletePerm    = Permissions(0x040)
	GroupExecutePerm   = Permissions(0x080)
	GroupReadWritePerm = GroupReadPerm | GroupWritePerm
	GroupAllPerm       = GroupReadWritePerm | GroupDeletePerm | OtherExecutePerm

	OtherReadPerm      = Permissions(0x001)
	OtherWritePerm     = Permissions(0x002)
	OtherDeletePerm    = Permissions(0x004)
	OtherExecutePerm   = Permissions(0x008)
	OtherReadWritePerm = OtherReadPerm | OtherWritePerm
	OtherAllPerm       = OtherReadWritePerm | OtherDeletePerm | OtherExecutePerm

	ReadPerm    = OwnerReadPerm | GroupReadPerm | OtherReadPerm
	WritePerm   = OwnerWritePerm | GroupWritePerm | OtherWritePerm
	DeletePerm  = OwnerDeletePerm | GroupDeletePerm | OtherDeletePerm
	ExecutePerm = OwnerExecutePerm | GroupExecutePerm | OtherExecutePerm
)

var (
	NoPermissions      = Permissions(0)
	DefaultPermissions = OwnerAllPerm | GroupReadPerm
	PublicPermissions  = OwnerAllPerm | GroupReadPerm | OtherReadPerm
)

func Hex(perm Permissions) string {
	return fmt.Sprintf("%x", perm)
}

func CanRead(perm Permissions) bool {
	return perm&ReadPerm > 0
}

func CanWrite(perm Permissions) bool {
	return perm&WritePerm > 0
}
func CanDelete(perm Permissions) bool {
	return perm&DeletePerm > 0
}

func GetNamespaces(user string, group string) bson.A {
	return bson.A{user, group, "dev"} // simple solution: namespace == user v group @TODO: change it!
}

func IsAdmin(user, group string) bool {
	return user == "admin" || group == "admin" // simple solution - @TODO: change it!
}
