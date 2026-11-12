//go:build !linux

package sandbox

// MaybeRunChild is the child-side entry of the Linux Landlock backend's
// self-exec protocol. On every other platform confinement is expressed by an
// external wrapper or not at all, so there is no child to detect and this is
// a no-op. Keeping the symbol on all platforms lets main call it
// unconditionally.
func MaybeRunChild() {}
