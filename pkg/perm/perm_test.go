package perm

import (
	"strconv"
	"testing"
)

func TestUserPermissionRead(t *testing.T) {
	perm := Permissions(0x100)
	if perm&OwnerReadPerm != OwnerReadPerm {
		t.Fatal("expected user permission")
	}
	perm = 0x200
	if perm&OwnerReadPerm == OwnerReadPerm {
		t.Fatal("expected no user permission")
	}
	perm = 0x300
	if perm&OwnerReadPerm != OwnerReadPerm {
		t.Fatal("expected user permission")
	}
	perm = 0x400
	if perm&OwnerReadPerm == OwnerReadPerm {
		t.Fatal("expected no user permission")
	}
	perm = 0x500
	if perm&OwnerReadPerm != OwnerReadPerm {
		t.Fatal("expected user permission")
	}
	perm = 0x600
	if perm&OwnerReadPerm == OwnerReadPerm {
		t.Fatal("expected no user permission")
	}
	perm = 0x700
	if perm&OwnerReadPerm != OwnerReadPerm {
		t.Fatal("expected user permission")
	}
}

func TestGroupPermissionRead(t *testing.T) {
	perm := Permissions(0x110)
	if perm&GroupReadPerm != GroupReadPerm {
		t.Fatal("expected grouo permission")
	}
	perm = 0x020
	if perm&GroupReadPerm == GroupReadPerm {
		t.Fatal("expected no group permission")
	}
	perm = 0x030
	if perm&GroupReadPerm != GroupReadPerm {
		t.Fatal("expected grouo permission")
	}
	perm = 0x040
	if perm&GroupReadPerm == GroupReadPerm {
		t.Fatal("expected no group permission")
	}
	perm = 0x050
	if perm&GroupReadPerm != GroupReadPerm {
		t.Fatal("expected grouo permission")
	}
	perm = 0x060
	if perm&GroupReadPerm == GroupReadPerm {
		t.Fatal("expected no group permission")
	}
	perm = 0x070
	if perm&GroupReadPerm != GroupReadPerm {
		t.Fatal("expected grouo permission")
	}
}

func TestOtherPermissionRead(t *testing.T) {
	perm := Permissions(0x111)
	if perm&OtherReadPerm != OtherReadPerm {
		t.Fatal("expected other permission")
	}
	perm = 0x002
	if perm&OtherReadPerm == OtherReadPerm {
		t.Fatal("expected no other permission")
	}
	perm = 0x003
	if perm&OtherReadPerm != OtherReadPerm {
		t.Fatal("expected other permission")
	}
	perm = 0x004
	if perm&OtherReadPerm == OtherReadPerm {
		t.Fatal("expected no other permission")
	}
	perm = 0x005
	if perm&OtherReadPerm != OtherReadPerm {
		t.Fatal("expected other permission")
	}
	perm = 0x006
	if perm&OtherReadPerm == OtherReadPerm {
		t.Fatal("expected no other permission")
	}
	perm = 0x007
	if perm&OtherReadPerm != OtherReadPerm {
		t.Fatal("expected other permission")
	}
}

func TestReadPermission(t *testing.T) {
	if CanRead(Permissions(0x000)) {
		t.Fatal("expected no read permission")
	}
	if !CanRead(Permissions(0x100)) {
		t.Fatal("expected  read permission")
	}
	if CanRead(Permissions(0x200)) {
		t.Fatal("expected no read permission")
	}
	if !CanRead(Permissions(0x300)) {
		t.Fatal("expected read permission")
	}
	if CanRead(Permissions(0x400)) {
		t.Fatal("expected no read permission")
	}
	if !CanRead(Permissions(0x500)) {
		t.Fatal("expected read permission")
	}
	if CanRead(Permissions(0x600)) {
		t.Fatal("expected no read permission")
	}
	if !CanRead(Permissions(0x700)) {
		t.Fatal("expected read permission")
	}
}

func TestWritePermission(t *testing.T) {
	if CanWrite(Permissions(0x000)) {
		t.Fatal("expected no delete permission")
	}
	if CanWrite(Permissions(0x100)) {
		t.Fatal("expected no delete permission")
	}
	if !CanWrite(Permissions(0x200)) {
		t.Fatal("expected write permission")
	}
	if !CanWrite(Permissions(0x300)) {
		t.Fatal("expected write permission")
	}
	if CanWrite(Permissions(0x400)) {
		t.Fatal("expected no write permission")
	}
	if CanWrite(Permissions(0x500)) {
		t.Fatal("expected no write permission")
	}
	if !CanWrite(Permissions(0x600)) {
		t.Fatal("expected write permission")
	}
	if !CanWrite(Permissions(0x700)) {
		t.Fatal("expected write permission")
	}
}

func TestDeletePermission(t *testing.T) {
	if CanDelete(Permissions(0x000)) {
		t.Fatal("expected no delete permission")
	}
	if CanDelete(Permissions(0x100)) {
		t.Fatal("expected no delete permission")
	}
	if CanDelete(Permissions(0x200)) {
		t.Fatal("expected no delete permission")
	}
	if CanDelete(Permissions(0x300)) {
		t.Fatal("expected no delete permission")
	}
	if !CanDelete(Permissions(0x400)) {
		t.Fatal("expected delete permission")
	}
	if !CanDelete(Permissions(0x500)) {
		t.Fatal("expected delete permission")
	}
	if !CanDelete(Permissions(0x600)) {
		t.Fatal("expected delete permission")
	}
	if !CanDelete(Permissions(0x700)) {
		t.Fatal("expected delete permission")
	}
}

func TestPermAsInt(t *testing.T) {
	code, _ := strconv.ParseInt("710", 16, 0)
	if code != 1808 {
		t.Fatalf("expected code %d but found %d", 1808, code)
	}
}

func TestPermAsHex(t *testing.T) {
	// OwnerAllPerm carries the execute bit (0x800) on top of read, write and
	// delete, so the default is 0xF10 and the full owner-plus-group ladder
	// 0xF30.
	if got := Hex(DefaultPermissions); got != "f10" {
		t.Fatalf("expected code %s but found %s", "f10", got)
	}
	if got := Hex(OwnerAllPerm | GroupReadWritePerm); got != "f30" {
		t.Fatalf("expected code %s but found %s", "f30", got)
	}
}
