//go:build !windows

package gpufamily

// DisplayAdapters reports no adapters: every engine build that declares
// device targets is a Windows build.
func DisplayAdapters() ([]string, error) {
	return nil, nil
}
