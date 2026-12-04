// Package version holds the released FIELDWORK version and the identifiers
// derived from it, so the CLI and every outbound HTTP client agree.
package version

const (
	// Version is the released FIELDWORK version (semantic versioning).
	Version = "0.5.0"
	// Repository is the project home, referenced in HTTP User-Agent strings.
	Repository = "https://github.com/meistro57/fieldwork"
	// UserAgent identifies FIELDWORK to arXiv and RSS services.
	UserAgent = "fieldwork/" + Version + " (" + Repository + ")"
)
