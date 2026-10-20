//go:build !windows

package box

// Boxes run on Windows alone in this release; the folders below are
// Windows' own.

func dataFolders() (roaming, local []string, err error) { return nil, nil, nil }
func programFolders() ([]string, error)                 { return nil, nil }
func recordedSearchPath() ([]string, error)             { return nil, nil }
func startMenuFolders() ([]string, error)               { return nil, nil }
func shellProfileFolders() ([]string, error)            { return nil, nil }
