package platform

import "strings"

const identitySep = "|"

// IdentityBootPart returns the boot-id part of a ProcessIdentity value.
func IdentityBootPart(identity string) string {
	boot, _, _ := strings.Cut(identity, identitySep)
	return boot
}

func joinIdentity(boot, start string) string { return boot + identitySep + start }
