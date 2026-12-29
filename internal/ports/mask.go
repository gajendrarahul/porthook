package ports

import (
	"regexp"
	"strings"
)

const (
	mask        = "***"
	secretNames = `(?:passw(?:or)?d|passphrase|secret|token|api[-_]?key|access[-_]?key|private[-_]?key|credential)`
)

var (
	secretName   = regexp.MustCompile(`(?i)` + secretNames)
	secretAssign = regexp.MustCompile(`(?i)^([\w.-]*` + secretNames + `[\w.-]*[=:]).+$`)
	secretInline = regexp.MustCompile(`(?i)([\w.-]*` + secretNames + `[\w.-]*[=:])\S+`)
	urlPassword  = regexp.MustCompile(`(://[^/\s:@]*:)[^/\s@]+@`)
)

// MaskArgs returns a copy of a command line with likely secrets hidden. It is
// a best effort: a secret with no recognisable name next to it stays visible.
func MaskArgs(args []string) []string {
	out := make([]string, len(args))
	maskNext := false
	for i, arg := range args {
		isFlag := strings.HasPrefix(arg, "-")
		if maskNext && !isFlag {
			out[i], maskNext = mask, false
			continue
		}
		maskNext = isFlag && !strings.ContainsAny(arg, "=: ") && secretName.MatchString(arg)

		if secretAssign.MatchString(arg) {
			// The whole value is one argument, so it may contain spaces.
			out[i] = secretAssign.ReplaceAllString(arg, "${1}"+mask)
			continue
		}
		arg = secretInline.ReplaceAllString(arg, "${1}"+mask)
		out[i] = urlPassword.ReplaceAllString(arg, "${1}"+mask+"@")
	}
	return out
}
