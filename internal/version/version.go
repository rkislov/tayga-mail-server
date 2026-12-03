package version

import "fmt"

// Set via -ldflags "-X github.com/tayga/tms/internal/version.Version=…"
var (
	Version = "dev"
	Commit  = "none"
	Date    = "unknown"
)

// String returns a short version line for CLI output.
func String() string {
	return For("tayga-mail")
}

// For returns a short version line for the named program.
func For(program string) string {
	return fmt.Sprintf("%s %s (%s) built %s", program, Version, Commit, Date)
}
