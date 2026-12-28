# Provenance

`pkg/perm` is vendored from the averios internal platform library
(`common/utils`, package `perm`) at commit `dfb583ded33e` (2026-10-19).
The files are byte-identical to the source except for import paths, where
the library's private `common/log` import was rewritten to this module's
`internal/log`, and `TestPermAsHex`, which asserted the permission layout
from before the execute bit existed — updated here to the current
constants.

The package is the house permission model: the owner/group/other ×
read/write/delete permission bits, their nine access codes (OR OW OD GR GW
GD XR XW XD), the BSON codec that stores them as arrays of codes, and the
filters that match them. It is security-relevant, so it is copied rather
than reimplemented.