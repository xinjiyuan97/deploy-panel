package agent

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"time"
)

// newID returns a sortable, collision-resistant identifier.
//
// Time prefix plus randomness rather than a UUID: conversation ids show up in
// URLs and log lines, and one that sorts by creation time makes both easier to
// read. 64 bits of randomness is ample for a single-tenant control panel.
func newID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		// crypto/rand failing means the OS is in a state where an id collision
		// is the least of anyone's problems; a time-only id keeps us running.
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return fmt.Sprintf("%x-%s", time.Now().Unix(), hex.EncodeToString(b[:]))
}
