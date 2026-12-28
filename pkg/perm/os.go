package perm

import (
	"fmt"
	"os"
	"strconv"
)

func GetPermissions(info os.FileInfo) (permStr string, permInt int) {
	permStr = fmt.Sprintf("%s", info.Mode()) // e.g. -rw-r--r--
	permInt, _ = strconv.Atoi(fmt.Sprintf("%d", info.Mode().Perm()))
	return permStr, permInt
}

// BytesToSystemPerm BytesToMode packs [3]byte {user, group, other} into a uint32 octal mode
func BytesToSystemPerm(b [3]byte) uint32 {
	return (uint32(b[0]) << 8) | (uint32(b[1]) << 4) | uint32(b[2])
}

// PermBytesFull takes a FileMode and returns 3 bytes:
// each byte holds the full octal value (0–7) for user, group, other
func PermBytesFull(mode os.FileMode) [3]byte {
	perm := mode.Perm()
	return [3]byte{
		byte((perm >> 6) & 0x7), // user
		byte((perm >> 3) & 0x7), // group
		byte(perm & 0x7),        // other
	}
}
