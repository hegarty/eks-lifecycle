package orchestrator

import (
	"errors"
	"strings"
)

// transientMarkers is a narrow, deliberately short list of substrings that
// indicate a transient failure worth retrying (API throttling, momentary
// network blips) — not a catch-all. A real configuration error, a Terraform
// plan diff rejected by policy, or lock contention must never match here:
// retrying those would hide a real problem rather than ride out a blip.
var transientMarkers = []string{
	"ThrottlingException",
	"Throttling:",
	"RequestLimitExceeded",
	"Rate exceeded",
	"TooManyRequestsException",
	"429 Too Many Requests",
	"connection reset by peer",
	"i/o timeout",
	"TLS handshake timeout",
	"EOF",
	// AWS SDK could not reach an endpoint at all (no HTTP status). Seen
	// when ~8 concurrent Terraform processes each refreshed SSO role
	// credentials and two got "GetRoleCredentials, https response error
	// StatusCode: 0" (2026-11-28/29), and across a laptop sleep/wake.
	"send request failed",
	// AWS eventual consistency during teardown: e.g. releasing a NAT
	// gateway's EIP after the NAT (and its ENI) are gone fails with the ENI
	// "not found" until EC2 catches up. Retrying (which re-plans) succeeds.
	"InvalidNetworkInterfaceID.NotFound",
	"failed to refresh cached credentials",
	"StatusCode: 0,",
}

// outputCarrier is implemented by errors that carry a failed command's full
// output (runx.ExitError). err.Error() only includes the first stderr line -
// usually an unrelated warning - so the transient signature is searched for
// in the whole output too.
type outputCarrier interface {
	CombinedOutput() string
}

// IsTransient reports whether err's message matches a known transient-error
// signature.
func IsTransient(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	var oc outputCarrier
	if errors.As(err, &oc) {
		msg += "\n" + oc.CombinedOutput()
	}
	for _, m := range transientMarkers {
		if strings.Contains(msg, m) {
			return true
		}
	}
	return false
}
