package perm

import (
	"reflect"

	"github.com/averios-gmbh/magma/internal/log"
	"go.mongodb.org/mongo-driver/v2/bson"
)

type PermissionsCodec struct {
}

func EncodeOwnerPerm(perm Permissions) []string {
	var vals []string
	if perm&OwnerReadPerm == OwnerReadPerm {
		vals = append(vals, "OR")
	}
	if perm&OwnerWritePerm == OwnerWritePerm {
		vals = append(vals, "OW")
	}
	if perm&OwnerDeletePerm == OwnerDeletePerm {
		vals = append(vals, "OD")
	}
	return vals
}

func EncodeGroupPerm(perm Permissions) []string {
	var vals []string
	if perm&GroupReadPerm == GroupReadPerm {
		vals = append(vals, "GR")
	}
	if perm&GroupWritePerm == GroupWritePerm {
		vals = append(vals, "GW")
	}
	if perm&GroupDeletePerm == GroupDeletePerm {
		vals = append(vals, "GD")
	}
	return vals
}

func EncodeOtherPerm(perm Permissions) []string {
	var vals []string
	if perm&OtherReadPerm == OtherReadPerm {
		vals = append(vals, "XR")
	}
	if perm&OtherWritePerm == OtherWritePerm {
		vals = append(vals, "XW")
	}
	if perm&OtherDeletePerm == OtherDeletePerm {
		vals = append(vals, "XD")
	}
	return vals
}

func WriteIntoArray(writer bson.ArrayWriter, vals ...string) {
	for _, v := range vals {
		vw, _ := writer.WriteArrayElement()
		err := vw.WriteString(v)
		if err != nil {
			log.Error(err, "error writing array element")
		}
	}
}

func (c PermissionsCodec) EncodeValue(_ bson.EncodeContext, vw bson.ValueWriter, val reflect.Value) error {
	if !val.IsValid() {
		return vw.WriteNull()
	}
	if val.Type() != reflect.TypeFor[Permissions]() {
		return bson.ValueEncoderError{Name: "PermissionsCodec", Types: []reflect.Type{reflect.TypeFor[Permissions]()}, Received: val}
	}
	cd := val.Interface().(Permissions)
	aw, err := vw.WriteArray()
	if err != nil {
		return err
	}
	WriteIntoArray(aw, EncodeOwnerPerm(cd)...)
	WriteIntoArray(aw, EncodeGroupPerm(cd)...)
	WriteIntoArray(aw, EncodeOtherPerm(cd)...)
	return aw.WriteArrayEnd()
}

func (c PermissionsCodec) DecodeValue(_ bson.DecodeContext, reader bson.ValueReader, value reflect.Value) error {
	dr, err := reader.ReadArray()
	if err != nil {
		return err
	}
	value.SetUint(uint64(readPerm(dr)))
	return err
}

func readPerm(reader bson.ArrayReader) Permissions {
	perm := Permissions(0)
	vr, err := reader.ReadValue()
	if err == nil {
		perm = perm | ToPermValue(vr.ReadString()) | readPerm(reader)
	}
	return perm

}

func ToPermValue(val string, _ error) Permissions {
	switch val {
	case "OR":
		return OwnerReadPerm
	case "OW":
		return OwnerWritePerm
	case "OD":
		return OwnerDeletePerm
	case "GR":
		return GroupReadPerm
	case "GW":
		return GroupWritePerm
	case "GD":
		return GroupDeletePerm
	case "XR":
		return OtherReadPerm
	case "XW":
		return OtherWritePerm
	case "XD":
		return OtherDeletePerm
	}
	return Permissions(0)
}
