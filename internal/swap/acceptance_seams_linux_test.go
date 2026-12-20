//go:build linux && acceptance

package swap

// What the acceptance suite, an external test package, needs of the Swapper's
// test seams. Compiled into that suite only.

// SetExchangeForAcceptance replaces the atomic exchange of two names, so that a
// test can act in the last instant before it.
func (s *Swapper) SetExchangeForAcceptance(do func(a, b string) error) { s.exchangeNames = do }

// HeldOriginalPurgeForAcceptance lets Purge act on a held original, as a later
// release may, until the returned function is called.
func HeldOriginalPurgeForAcceptance() (restore func()) {
	old := heldOriginalUnlinkOn
	heldOriginalUnlinkOn = true
	return func() { heldOriginalUnlinkOn = old }
}
