package main

import "fmt"

// capabilityMissingError marks a capture mode the current platform cannot
// provide safely. It is a temporary, safe refusal: no routes or adapters are
// touched before it is returned.
type capabilityMissingError struct{ Feature string }

func (e *capabilityMissingError) Error() string {
	return fmt.Sprintf("capability_missing: %s", e.Feature)
}
