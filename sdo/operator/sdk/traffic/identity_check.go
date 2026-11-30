package traffic

// ChecksIdentity marks a read-only check of a real client identity: an
// account, API token or key that the application's own
// clients (an integration, a CI system, a sync job) use, named as the
// application map's client_identities list names it. Probes sign in as their
// own fresh accounts, so an expired or revoked credential, a deactivated
// account or a lost scope that only the real client's identity has is
// invisible to them; this read asserts that identity's state through what the
// application shows (the account is active, the credential is valid,
// unexpired and keeps the scopes it has now). The step may only read (GET,
// HEAD or Reads): Build refuses a write, so a probe never rotates, extends,
// creates or revokes anyone's credential. Check the content the healthy
// application returns (JSONEquals, Includes), not only the status.
func (e *HTTPEndpoint) ChecksIdentity(name string) *HTTPEndpoint {
	e.identity = name
	return e
}
