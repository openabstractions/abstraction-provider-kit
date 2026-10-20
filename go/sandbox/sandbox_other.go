//go:build !windows

package sandbox

import "context"

// No platform but Windows has AppContainers; every call is refused
// (KIT-S6). An engine on another platform runs with no OS-level network
// containment from this package.

func ProfileExists(string) bool                                     { return false }
func CheckLocalPlacement(string) error                              { return ErrUnsupported }
func DeleteProfile(string) error                                    { return ErrUnsupported }
func Profiles(string) ([]string, error)                             { return nil, ErrUnsupported }
func Holders(string, string) ([]string, error)                      { return nil, ErrUnsupported }
func Begin(string, string) (*Setup, error)                          { return nil, ErrUnsupported }
func Remove(string, bool) (*Removal, error)                         { return nil, ErrUnsupported }
func Prepare(string, []Grant) (*Launch, error)                      { return nil, ErrUnsupported }
func (*Setup) SID() string                                          { return "" }
func (*Setup) Grant(...Grant) error                                 { return ErrUnsupported }
func (*Setup) GrantBound(Grant, string) error                       { return ErrUnsupported }
func ProfileSID(string) (string, error)                             { return "", ErrUnsupported }
func Reaches(string, string, Access) (bool, error)                  { return false, ErrUnsupported }
func GrantLive(string, Grant, string) error                         { return ErrUnsupported }
func RevokeLive(string, string, string) (*Removal, error)           { return nil, ErrUnsupported }
func GrantLiveContext(context.Context, string, Grant, string) error { return ErrUnsupported }
func RevokeLiveContext(context.Context, string, string, string) (*Removal, error) {
	return nil, ErrUnsupported
}
func ProfileFolder(string) (string, error) { return "", ErrUnsupported }
func (*Setup) Commit() error               { return ErrUnsupported }
func (*Setup) GrantAncestorAttributes(...string) (*Ancestors, error) {
	return nil, ErrUnsupported
}
func AttributeRoots() ([]string, error)                           { return nil, ErrUnsupported }
func GrantRootAttributes([]string) ([]RootEntry, []string, error) { return nil, nil, ErrUnsupported }
func GrantRootAttributesKeeping([]string, []string) ([]RootEntry, []string, error) {
	return nil, nil, ErrUnsupported
}
func RevokeRootAttributes([]string) ([]RootEntry, []string, error) { return nil, nil, ErrUnsupported }
func RootAttributesPresent([]string) ([]RootEntry, error)          { return nil, ErrUnsupported }
func SweepAccounts() ([]Removal, []string, error)                  { return nil, nil, ErrUnsupported }
func SweepManifest(string) (*Removal, []string, error)             { return nil, nil, ErrUnsupported }
func RemoveMachineRecords() ([]string, error)                      { return nil, ErrUnsupported }
func (*Setup) Close()                                              {}
func (*Launch) Close()                                             {}

// A RootEntry is one capability's entry on one root folder; none exists
// here.
type RootEntry struct {
	Path, SID        string
	Changed, Present bool
}

// Setup is an install of a sandbox; none exists here.
type Setup struct{}

// A Launch is a checked sandbox; none exists here.
type Launch struct{ Profile, SID string }
