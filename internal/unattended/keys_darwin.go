package unattended

// Absolute, so a PATH entry cannot stand in for it.
const securityBin = "/usr/bin/security"

// NewKeys keeps the keys of this data folder in the login Keychain.
func NewKeys(dataDir string) Keys {
	return newKeychainKeys(dataDir, securityAt(securityBin, securityTime))
}
