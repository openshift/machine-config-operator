package util

import (
	"github.com/openshift/machine-config-operator/test/extended-priv/util/logext"
)

// SanitizeGomegaValue is a gomega CustomFormatter that redacts credentials
// embedded in URL strings and PEM blocks (certificates, private keys).
// Register it with format.RegisterCustomFormatter()
// so that all gomega failure messages are sanitized automatically.
func SanitizeGomegaValue(value any) (string, bool) {
	s, ok := value.(string)
	if !ok {
		return "", false
	}
	sanitized := logext.Sanitize(s)
	if sanitized == s {
		return "", false
	}
	return sanitized, true
}

// Sanitize redacts credentials embedded in URL strings and PEM blocks
// (certificates, private keys).
// See logext.Sanitize for the full documentation.
func Sanitize(s string) string {
	return logext.Sanitize(s)
}
