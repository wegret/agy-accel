package version

import "fmt"

var (
	Version   = "dev"
	Commit    = "none"
	BuildDate = "unknown"
)

func String() string {
	if Commit == "none" && BuildDate == "unknown" {
		return "agy-accel " + Version
	}
	return fmt.Sprintf("agy-accel %s (commit: %s, built: %s)", Version, Commit, BuildDate)
}
