package memory

import (
	"testing"

	"gitlab.gutocarvalho.net/open/bolha/encaminha/backend/backendtest"
)

func TestContract(t *testing.T) {
	backendtest.Run(t, func(t *testing.T) backendtest.Setup {
		m := New("example.social")
		return backendtest.Setup{
			Backend: m, Domain: "example.social",
			Mailbox: func(_ *testing.T, a string) { m.Mailbox(a) },
			Alias:   func(_ *testing.T, a, target, ref string) { m.Alias(a, target, ref) },
		}
	})
}
