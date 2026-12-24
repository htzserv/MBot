package version

import "strings"

// Current holds the application version in four-part format (major.minor.patch.build).
// Commit and BuildTime are injected by CI via -ldflags "-X github.com/htzserv/MBot/internal/version.Commit=...".
var (
	Current   = "0.7.2.26"
	Commit    = ""
	BuildTime = ""
)

func ShortCommit() string {
	c := strings.TrimSpace(Commit)
	if len(c) > 7 {
		return c[:7]
	}
	return c
}
