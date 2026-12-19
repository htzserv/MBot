package version

// Current holds the application version in four-part format (major.minor.patch.build).
// Defined as a var so build pipelines can override it via -ldflags "-X github.com/htzserv/MBot/internal/version.Current=...".
var Current = "0.7.2.10"
